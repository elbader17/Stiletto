// Package store commits records, discovered URLs, audit events and checkpoints together.
package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
	"stiletto/internal/frontier"
	"stiletto/internal/guard"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

var ErrState = errors.New("crawl state unavailable")

func stateError(e error) error {
	if e == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrState, e)
}

type DB struct {
	read          *sql.Tx
	db            *sql.DB
	lease         *sql.Conn
	lock          *os.File
	job           string
	pg            bool
	shared        bool
	config        spec.Spec
	priority      map[string]int
	otherPriority int
	compressor    atomic.Pointer[gzip.Writer]
	changesOnly   bool
}

func Open(ctx context.Context, location, job string) (*DB, error) {
	return open(ctx, location, job, false)
}

func OpenWorker(ctx context.Context, location, job string) (*DB, error) {
	return open(ctx, location, job, true)
}

func open(ctx context.Context, location, job string, shared bool) (*DB, error) {
	s := &DB{job: job, shared: shared}
	driver := "sqlite"
	if strings.HasPrefix(location, "postgres://") || strings.HasPrefix(location, "postgresql://") {
		driver = "pgx"
		s.pg = true
	} else {
		if shared {
			return nil, fmt.Errorf("shared workers require PostgreSQL")
		}
		if err := os.MkdirAll(filepath.Dir(location), 0700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(location, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		f.Close()
		s.lock, err = os.OpenFile(location+".lock", os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			s.lock.Close()
			return nil, fmt.Errorf("state already in use: %w", err)
		}
	}
	var e error
	s.db, e = sql.Open(driver, location)
	if e != nil {
		s.Close()
		return nil, e
	}
	if s.pg {
		s.lease, e = s.db.Conn(ctx)
		if e == nil {
			var ok bool
			acquire := "SELECT pg_try_advisory_lock(hashtext($1))"
			if shared {
				acquire = "SELECT pg_try_advisory_lock_shared(hashtext($1))"
			}
			e = s.lease.QueryRowContext(ctx, acquire, "stiletto:"+job).Scan(&ok)
			if e == nil && !ok {
				e = fmt.Errorf("job already running")
			}
		}
	} else {
		s.db.SetMaxOpenConns(1)
		_, e = s.db.ExecContext(ctx, "PRAGMA journal_mode=WAL")
	}
	if e != nil {
		s.Close()
		return nil, e
	}
	schemaTx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		s.Close()
		return nil, e
	}
	if s.pg {
		if _, e = schemaTx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(171572844,1)"); e != nil {
			schemaTx.Rollback()
			s.Close()
			return nil, e
		}
	}
	seq := "INTEGER PRIMARY KEY"
	if s.pg {
		seq = "BIGSERIAL PRIMARY KEY"
	}
	for _, ddl := range []string{
		"CREATE TABLE IF NOT EXISTS jobs(job TEXT PRIMARY KEY, hash TEXT NOT NULL)",
		"CREATE TABLE IF NOT EXISTS tasks(job TEXT, url TEXT, origin TEXT NOT NULL, depth INTEGER, parent TEXT, kind TEXT, hops INTEGER, status TEXT, PRIMARY KEY(job,url))",
		"CREATE TABLE IF NOT EXISTS hosts(job TEXT, origin TEXT, stop TEXT, budget TEXT, PRIMARY KEY(job,origin))",
		"CREATE TABLE IF NOT EXISTS blobs(hash TEXT PRIMARY KEY, body BYTEA NOT NULL)",
		"CREATE TABLE IF NOT EXISTS pages(job TEXT,url TEXT,hash TEXT,raw_hash TEXT,screenshot_hash TEXT,media TEXT,robots TEXT,etag TEXT,modified TEXT,egress TEXT,PRIMARY KEY(job,url))",
		"CREATE TABLE IF NOT EXISTS records(job TEXT,id TEXT,url TEXT,payload TEXT,fingerprint TEXT,PRIMARY KEY(job,id))",
		"CREATE TABLE IF NOT EXISTS photos(job TEXT,url TEXT,digest TEXT,format TEXT,ts BIGINT,PRIMARY KEY(job,url))",
		"CREATE TABLE IF NOT EXISTS photo_data(digest TEXT PRIMARY KEY,body BYTEA NOT NULL)",
		"CREATE TABLE IF NOT EXISTS candidates(job TEXT,url TEXT,id TEXT,payload TEXT,fingerprint TEXT,priority INTEGER,PRIMARY KEY(job,url,id))",
		"CREATE TABLE IF NOT EXISTS schedule(job TEXT,url TEXT,due BIGINT,PRIMARY KEY(job,url))",
		"CREATE TABLE IF NOT EXISTS events(seq " + seq + ",job TEXT,at TEXT,kind TEXT,url TEXT,details TEXT)",
		"CREATE TABLE IF NOT EXISTS deliveries(job TEXT,destination TEXT,cursor BIGINT,PRIMARY KEY(job,destination))",
	} {
		if _, e = schemaTx.ExecContext(ctx, ddl); e != nil {
			schemaTx.Rollback()
			s.Close()
			return nil, e
		}
	}
	if e = ensureIndexes(ctx, schemaTx, s.pg); e != nil {
		schemaTx.Rollback()
		s.Close()
		return nil, e
	}
	if e = schemaTx.Commit(); e != nil {
		s.Close()
		return nil, e
	}
	return s, nil
}

// PostgreSQL takes a SHARE lock on the table even for CREATE INDEX IF NOT
// EXISTS. Taking several of those locks during startup can deadlock with a
// running job. Check the catalog under the schema advisory lock first.
func ensureIndexes(ctx context.Context, tx *sql.Tx, pg bool) error {
	for _, idx := range []struct{ name, table, columns string }{
		{"tasks_pending", "tasks", "job,status,depth,url"},
		{"records_url", "records", "job,url"},
		{"candidates_keys", "candidates", "job,id,priority,url"},
		{"events_kind", "events", "job,kind,seq"},
		{"events_job", "events", "job,at"},
	} {
		if pg {
			var exists bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_catalog.pg_index i
				JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
				WHERE i.indrelid = pg_catalog.to_regclass($1) AND c.relname = $2
			)`, idx.table, idx.name).Scan(&exists)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
		}
		ddl := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s(%s)", idx.name, idx.table, idx.columns)
		if _, err := tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	return nil
}

func (s *DB) Close() {
	if s.read != nil {
		s.read.Rollback()
	}
	if s.lease != nil {
		s.lease.Close()
	}
	if s.db != nil {
		s.db.Close()
	}
	if s.lock != nil {
		s.lock.Close()
	}
}

type Event struct {
	At      string          `json:"at"`
	Kind    string          `json:"kind"`
	URL     string          `json:"url"`
	Details json.RawMessage `json:"details"`
}
type executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *DB) log(ctx context.Context, q executor, kind, url string, details any) error {
	b, e := json.Marshal(details)
	if e != nil {
		return e
	}
	_, e = q.ExecContext(ctx, "INSERT INTO events(job,at,kind,url,details) VALUES($1,$2,$3,$4,$5)", s.job, time.Now().UTC().Format(time.RFC3339Nano), kind, url, string(b))
	return e
}
func (s *DB) Audit(ctx context.Context, kind, url string, details any) error {
	return stateError(s.log(ctx, s.db, kind, url, details))
}
func (s *DB) add(ctx context.Context, tx *sql.Tx, tasks []sdk.Task) error {
	batch := insertBatch{
		width:  8,
		prefix: "INSERT INTO tasks(job,url,depth,parent,kind,hops,origin,status) VALUES ",
		suffix: " ON CONFLICT(job,url) DO NOTHING",
	}
	for _, t := range tasks {
		batch.args = append(batch.args, s.job, t.URL, t.Depth, t.Parent, t.Kind, t.Hops, frontier.Origin(t.URL), "pending")
		if len(batch.args) == batchRows*batch.width {
			if err := batch.flush(ctx, tx, s.pg); err != nil {
				return err
			}
		}
	}
	return batch.flush(ctx, tx, s.pg)
}
func (s *DB) Start(ctx context.Context, hash string, seeds []sdk.Task, fresh bool) error {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if s.shared && fresh {
		return fmt.Errorf("fresh traversal requires an exclusive runner")
	}
	if s.pg {
		if _, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1),0)", s.job); e != nil {
			return e
		}
	}
	var prior string
	e = tx.QueryRowContext(ctx, "SELECT hash FROM jobs WHERE job=$1", s.job).Scan(&prior)
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return e
	}
	if prior != "" && prior != hash && !fresh {
		return fmt.Errorf("spec changed: start a new checkpoint or explicitly use --fresh")
	}
	if fresh {
		// An explicit refresh can revisit a rate limit after the saved wait.
		// Access denials and challenges are terminal for this checkpoint.
		if _, e = tx.ExecContext(ctx, "UPDATE hosts SET stop='' WHERE job=$1 AND stop='rate-limit'", s.job); e != nil {
			return e
		}
		tables := []string{"tasks"}
		if prior != hash {
			tables = append(tables, "records", "pages", "schedule", "candidates", "photos")
		}
		for _, table := range tables {
			if _, e = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE job=$1", s.job); e != nil {
				return e
			}
		}
	}
	if fresh || prior == "" {
		if _, e = tx.ExecContext(ctx, "DELETE FROM candidates WHERE job=$1", s.job); e != nil {
			return e
		}
	}
	due := false
	if !fresh && !s.shared && len(s.config.Freshness) > 0 {
		res, err := tx.ExecContext(ctx, "UPDATE tasks SET status='pending' WHERE job=$1 AND status='done' AND NOT EXISTS (SELECT 1 FROM tasks WHERE job=$1 AND status='pending') AND url IN (SELECT url FROM schedule WHERE job=$1 AND due<=$2)", s.job, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		due = n > 0
	}
	if fresh || prior == "" || due {
		if err := s.log(ctx, tx, "traversal", "", map[string]any{"hash": hash, "fresh": fresh, "due": due}); err != nil {
			return err
		}
	}
	if _, e = tx.ExecContext(ctx, "INSERT INTO jobs(job,hash) VALUES($1,$2) ON CONFLICT(job) DO UPDATE SET hash=excluded.hash", s.job, hash); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE tasks SET status='pending' WHERE job=$1 AND status IN ('retry','quarantined')", s.job); e != nil {
		return e
	}
	if e = s.add(ctx, tx, seeds); e != nil {
		return e
	}
	return tx.Commit()
}

// Next excludes origins already assigned to a worker. A task stays pending until
// its result commits, so a process crash releases all outstanding work.
func (s *DB) Next(ctx context.Context, busy map[string]bool) (sdk.Task, error) {
	var t sdk.Task
	args := []any{s.job}
	query := "SELECT url,depth,parent,kind,hops FROM tasks WHERE job=$1 AND status='pending'"
	if len(busy) > 0 {
		var params []string
		for origin := range busy {
			args = append(args, origin)
			params = append(params, fmt.Sprintf("$%d", len(args)))
		}
		query += " AND origin NOT IN (" + strings.Join(params, ",") + ")"
	}
	query += " ORDER BY depth,url LIMIT 1"
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&t.URL, &t.Depth, &t.Parent, &t.Kind, &t.Hops)
	return t, err
}

type Page struct {
	URL, Media, Robots, Etag, Modified, Egress, Hash, RawHash string
	Body, Raw, Screenshot                                     []byte
	Revalidated                                               bool
}

// Validators avoids reading and decompressing the archive before a refresh.
// The actual body is needed only if the server returns 304.
func (s *DB) Validators(ctx context.Context, url string) (etag, modified string, err error) {
	err = s.reader().QueryRowContext(ctx, "SELECT etag,modified FROM pages WHERE job=$1 AND url=$2", s.job, url).Scan(&etag, &modified)
	return
}

func (s *DB) Cached(ctx context.Context, url string) (Page, error) {
	p := Page{URL: url}
	var blob []byte
	e := s.reader().QueryRowContext(ctx, "SELECT p.hash,media,robots,etag,modified,egress,p.raw_hash,body FROM pages p JOIN blobs b ON b.hash=p.hash WHERE job=$1 AND url=$2", s.job, url).Scan(&p.Hash, &p.Media, &p.Robots, &p.Etag, &p.Modified, &p.Egress, &p.RawHash, &blob)
	if e != nil {
		return p, e
	}
	p.Body, e = decompress(blob)
	return p, e
}

type archiveReader struct {
	source bytes.Reader
	z      gzip.Reader
}

var readers = sync.Pool{New: func() any { return new(archiveReader) }}

func decompress(blob []byte) ([]byte, error) {
	r := readers.Get().(*archiveReader)
	r.source.Reset(blob)
	defer func() {
		// Drop the SQL buffer before the cursor advances.
		r.source.Reset(nil)
		readers.Put(r)
	}()
	if err := r.z.Reset(&r.source); err != nil {
		return nil, err
	}
	defer r.z.Close()
	return io.ReadAll(&r.z)
}

// EachArchivedPage streams the snapshot in URL order with a single query.
// The callback may retain the page after the cursor advances.
func (s *DB) EachArchivedPage(ctx context.Context, scope frontier.Scope, visit func(Page) error) error {
	rows, err := s.reader().QueryContext(ctx, "SELECT p.url,p.hash,p.media,p.robots,p.egress,b.body FROM pages p LEFT JOIN blobs b ON b.hash=p.hash WHERE p.job=$1 ORDER BY p.url", s.job)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p Page
		var blob sql.RawBytes
		if err = rows.Scan(&p.URL, &p.Hash, &p.Media, &p.Robots, &p.Egress, &blob); err != nil {
			return err
		}
		if !scope.Allows(p.URL) {
			continue
		}
		p.Body, err = decompress(blob)
		if err != nil {
			return fmt.Errorf("%s: %w", p.URL, err)
		}
		if err = visit(p); err != nil {
			return err
		}
	}
	return rows.Err()
}

type Outcome struct {
	Policy   *sdk.RobotsIssue
	EmptyOK  bool
	Withdraw bool
	Listing  bool

	Task    sdk.Task
	Status  string
	Detail  any
	Links   []sdk.Task
	Records []sdk.Record
	Page    *Page
	Egress  string
}

func Hash(b []byte) string {
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

// Checkpoints normally have a single writer. Keep at most one idle
// compressor per database and detach its output buffer before reuse.
func (s *DB) saveBlob(ctx context.Context, tx *sql.Tx, data []byte, hash string) (string, error) {
	var buf bytes.Buffer
	w := s.compressor.Swap(nil)
	if w == nil {
		w = gzip.NewWriter(&buf)
	} else {
		w.Reset(&buf)
	}
	defer func() {
		buf = bytes.Buffer{}
		s.compressor.Store(w)
	}()
	if _, e := w.Write(data); e != nil {
		return "", e
	}
	if e := w.Close(); e != nil {
		return "", e
	}
	if hash == "" {
		hash = Hash(data)
	}
	_, e := tx.ExecContext(ctx, "INSERT INTO blobs(hash,body) VALUES($1,$2) ON CONFLICT(hash) DO NOTHING", hash, buf.Bytes())
	return hash, e
}

func (s *DB) Artifact(ctx context.Context, url, kind string, w io.Writer) error {
	column := "raw_hash"
	if kind == "screenshot" {
		column = "screenshot_hash"
	}
	var data []byte
	e := s.reader().QueryRowContext(ctx, "SELECT b.body FROM pages p JOIN blobs b ON p."+column+"=b.hash WHERE p.job=$1 AND p.url=$2", s.job, url).Scan(&data)
	if e != nil {
		return e
	}
	reader, e := gzip.NewReader(bytes.NewReader(data))
	if e != nil {
		return e
	}
	defer reader.Close()
	_, e = io.Copy(w, reader)
	return e
}

func (s *DB) Commit(ctx context.Context, o Outcome) (int, error) { return s.Checkpoint(ctx, &o) }

func (s *DB) Checkpoint(ctx context.Context, o *Outcome) (int, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	if s.pg && s.shared {
		if _, e = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1),0)", s.job); e != nil {
			return 0, e
		}
	}
	if err := s.checkPage(ctx, tx, o); err != nil {
		return 0, err
	}
	if _, e = tx.ExecContext(ctx, "UPDATE tasks SET status=$1 WHERE job=$2 AND url=$3", o.Status, s.job, o.Task.URL); e != nil {
		return 0, e
	}
	if e = s.add(ctx, tx, o.Links); e != nil {
		return 0, e
	}
	if o.Page != nil {
		p := o.Page
		bodyHash := p.Hash
		if !p.Revalidated || bodyHash == "" {
			bodyHash, e = s.saveBlob(ctx, tx, p.Body, bodyHash)
			if e != nil {
				return 0, e
			}
		}
		rawHash := bodyHash
		if p.RawHash != "" {
			rawHash = p.RawHash
		} else if p.Raw != nil && !bytes.Equal(p.Raw, p.Body) {
			rawHash, e = s.saveBlob(ctx, tx, p.Raw, "")
			if e != nil {
				return 0, e
			}
		}
		screenHash := ""
		if len(p.Screenshot) > 0 {
			screenHash, e = s.saveBlob(ctx, tx, p.Screenshot, "")
			if e != nil {
				return 0, e
			}
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO pages(job,url,hash,media,robots,etag,modified,egress,raw_hash,screenshot_hash) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(job,url) DO UPDATE SET hash=excluded.hash,media=excluded.media,robots=excluded.robots,etag=excluded.etag,modified=excluded.modified,egress=excluded.egress,raw_hash=excluded.raw_hash,screenshot_hash=excluded.screenshot_hash", s.job, p.URL, bodyHash, p.Media, p.Robots, p.Etag, p.Modified, p.Egress, rawHash, screenHash); e != nil {
			return 0, e
		}
	} else if o.Withdraw || o.Status == "done" || o.Status == "redirect" || o.Status == "invalid" {
		if _, e = tx.ExecContext(ctx, "DELETE FROM pages WHERE job=$1 AND url=$2", s.job, o.Task.URL); e != nil {
			return 0, e
		}
	}
	changes, e := s.saveCandidates(ctx, tx, o)
	if e != nil {
		return 0, e
	}
	details := map[string]any{"status": o.Status, "details": o.Detail, "records": len(o.Records), "depth": o.Task.Depth, "parent": o.Task.Parent, "egress": o.Egress}
	if o.Policy != nil {
		details["issue"] = o.Policy
	}
	if e = s.log(ctx, tx, "checkpoint", o.Task.URL, details); e != nil {
		return 0, e
	}
	return changes, tx.Commit()
}
func (s *DB) Host(ctx context.Context, origin string) (string, guard.Budget, error) {
	var stop, raw string
	var b guard.Budget
	e := s.db.QueryRowContext(ctx, "SELECT stop,budget FROM hosts WHERE job=$1 AND origin=$2", s.job, origin).Scan(&stop, &raw)
	if errors.Is(e, sql.ErrNoRows) {
		return "", b, nil
	}
	if e == nil {
		e = json.Unmarshal([]byte(raw), &b)
	}
	return stop, b, stateError(e)
}

// RobotsDenial returns the measured time of an explicit policy denial.
// Match the host budget to the request that produced it. A later page stop,
// a missing audit entry or a challenge must never be treated as a policy 403.
func (s *DB) RobotsDenial(ctx context.Context, origin string, next time.Time) (time.Time, error) {
	var at, raw, target string
	prefix := origin + "/"
	err := s.db.QueryRowContext(ctx, `SELECT at,url,details FROM events
		WHERE job=$1 AND kind IN ('request','render_guard') AND substr(url,1,length(CAST($2 AS TEXT)))=$2
		ORDER BY seq DESC LIMIT 1`, s.job, prefix).Scan(&at, &target, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, stateError(err)
	}
	if target != prefix+"robots.txt" {
		return time.Time{}, nil
	}
	var event struct {
		Kind   string
		Status int
		Signal guard.Signal
		Next   time.Time
		Review bool
	}
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		return time.Time{}, stateError(err)
	}
	if event.Kind != "robots" || event.Next.IsZero() || !event.Next.Equal(next) {
		return time.Time{}, nil
	}
	denied := event.Status == 403 && event.Signal.Kind == "deny"
	// If a later review failed to obtain valid public rules, the original
	// denial is still in force. Authentication and challenges stay terminal.
	if !denied && !(event.Review && event.Status != 401 && (event.Signal.Tier > 2 || event.Signal.Kind == "rate-limit" || event.Signal.Kind == "soft-block")) {
		return time.Time{}, nil
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	return when, stateError(err)
}

func (s *DB) SetHost(ctx context.Context, origin, stop string, b guard.Budget) error {
	v, e := json.Marshal(b)
	if e != nil {
		return stateError(e)
	}
	_, e = s.db.ExecContext(ctx, "INSERT INTO hosts(job,origin,stop,budget) VALUES($1,$2,$3,$4) ON CONFLICT(job,origin) DO UPDATE SET stop=excluded.stop,budget=excluded.budget", s.job, origin, stop, string(v))
	return stateError(e)
}
func (s *DB) Records(ctx context.Context, w io.Writer) error {
	if s.changesOnly {
		enc := json.NewEncoder(w)
		return s.EachRecord(ctx, func(r sdk.Record) error { return enc.Encode(r) })
	}
	rows, e := s.reader().QueryContext(ctx, "SELECT payload FROM records WHERE job=$1 ORDER BY id", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var b string
		if e = rows.Scan(&b); e != nil {
			return e
		}
		if _, e = fmt.Fprintln(w, b); e != nil {
			return e
		}
	}
	return rows.Err()
}
func (s *DB) Events(ctx context.Context, kinds []string, w io.Writer) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT at,kind,url,details FROM events WHERE job=$1 ORDER BY seq", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	enc := json.NewEncoder(w)
	for rows.Next() {
		var ev Event
		var b string
		if e = rows.Scan(&ev.At, &ev.Kind, &ev.URL, &b); e != nil {
			return e
		}
		ev.Details = json.RawMessage(b)
		ok := len(kinds) == 0
		for _, k := range kinds {
			if ev.Kind == k {
				ok = true
			}
		}
		if ok {
			if e = enc.Encode(ev); e != nil {
				return e
			}
		}
	}
	return rows.Err()
}
func (s *DB) ArchiveURLs(ctx context.Context) ([]string, error) {
	rows, e := s.reader().QueryContext(ctx, "SELECT url FROM pages WHERE job=$1 ORDER BY url", s.job)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var urls []string
	for rows.Next() {
		var u string
		if e = rows.Scan(&u); e != nil {
			return nil, e
		}
		urls = append(urls, u)
	}
	return urls, rows.Err()
}
func (s *DB) Counts(ctx context.Context) (map[string]int, error) {
	m := map[string]int{}
	rows, e := s.db.QueryContext(ctx, "SELECT status,COUNT(*) FROM tasks WHERE job=$1 GROUP BY status", s.job)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if e = rows.Scan(&k, &n); e != nil {
			return nil, e
		}
		m[k] = n
	}
	return m, rows.Err()
}

// Metrics renders counters from the durable audit log in Prometheus text format.
func (s *DB) Metrics(ctx context.Context, w io.Writer) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT kind,details FROM events WHERE job=$1 AND kind IN ('request','checkpoint')", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	var requests, bandwidth, records, latency int64
	detections := map[string]int64{}
	for rows.Next() {
		var k, b string
		if e = rows.Scan(&k, &b); e != nil {
			return e
		}
		if k == "checkpoint" {
			var d struct{ Records int64 }
			if e = json.Unmarshal([]byte(b), &d); e != nil {
				return e
			}
			records += d.Records
			continue
		}
		var d struct {
			Bytes    int64
			Duration int64 `json:"duration_ms"`
			Signal   guard.Signal
		}
		if e = json.Unmarshal([]byte(b), &d); e != nil {
			return e
		}
		requests++
		bandwidth += d.Bytes
		latency += d.Duration
		if d.Signal.Tier <= 2 {
			label := fmt.Sprintf("{tier=\"%d\",vendor=%q}", d.Signal.Tier, d.Signal.Vendor)
			detections[label]++
		}
	}
	if e = rows.Err(); e != nil {
		return e
	}
	if _, e = fmt.Fprintf(w, "stiletto_requests_total %d\nstiletto_response_bytes_total %d\nstiletto_request_duration_seconds_sum %f\nstiletto_request_duration_seconds_count %d\nstiletto_records_written_total %d\n", requests, bandwidth, float64(latency)/1000, requests, records); e != nil {
		return e
	}
	for k, v := range detections {
		if _, e = fmt.Fprintf(w, "stiletto_guard_detections_total%s %d\n", k, v); e != nil {
			return e
		}
	}
	return nil
}

func (s *DB) EachRecord(ctx context.Context, visit func(sdk.Record) error) error {
	if s.changesOnly {
		return s.deltas(ctx, visit)
	}
	return s.each(ctx, visit)
}
func (s *DB) each(ctx context.Context, visit func(sdk.Record) error) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT payload FROM records WHERE job=$1 ORDER BY id", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var r sdk.Record
		if e = rows.Scan(&raw); e != nil {
			return e
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		if e = decoder.Decode(&r); e != nil {
			return e
		}
		if e = visit(r); e != nil {
			return e
		}
	}
	return rows.Err()
}

func (s *DB) Deliver(ctx context.Context, dest string, send func(context.Context, string, []byte) error) error {
	for {
		var ev Event
		var details string
		var seq int64
		e := s.db.QueryRowContext(ctx, "SELECT seq,at,url,details FROM events WHERE job=$1 AND kind='change' AND seq>COALESCE((SELECT cursor FROM deliveries WHERE job=$1 AND destination=$2),0) ORDER BY seq LIMIT 1", s.job, dest).Scan(&seq, &ev.At, &ev.URL, &details)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		ev.Kind = "change"
		ev.Details = json.RawMessage(details)
		b, e := json.Marshal(ev)
		if e != nil {
			return e
		}
		if e = send(ctx, Hash(append([]byte(s.job), b...)), b); e != nil {
			return e
		}
		if _, e = s.db.ExecContext(ctx, "INSERT INTO deliveries(job,destination,cursor) VALUES($1,$2,$3) ON CONFLICT(job,destination) DO UPDATE SET cursor=excluded.cursor", s.job, dest, seq); e != nil {
			return e
		}
	}
}
