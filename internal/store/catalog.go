package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"stiletto/internal/spec"
)

// A keyed spider can observe one entity in multiple sources. Resolve these
// observations once, after the frontier drains, independent of worker order.
func (s *DB) Configure(cfg spec.Spec) {
	s.config = cfg
	entries := cfg.EntryPoints()
	s.otherPriority = len(entries)
	s.priority = make(map[string]int, len(entries))
	for i, entry := range entries {
		if _, ok := s.priority[entry.URL]; !ok {
			s.priority[entry.URL] = i
		}
	}
}
func (s *DB) staged() bool { return s.config.Quality != nil || len(s.config.Key) > 0 }

type QualityReport struct {
	Quarantined bool               `json:"quarantined"`
	Previous    int                `json:"previous"`
	Records     int                `json:"records"`
	Duplicates  int                `json:"duplicate_keys"`
	Conflicts   int                `json:"conflicting_keys"`
	Coverage    map[string]float64 `json:"coverage"`
	Issues      []string           `json:"issues,omitempty"`
}

func (s *DB) checkPage(ctx context.Context, tx *sql.Tx, o *Outcome) error {
	if o.Status != "done" || o.Withdraw || !o.Listing {
		return nil
	}
	q := s.config.Quality
	if len(o.Records) == 0 && !o.EmptyOK && (q == nil || !q.AllowEmpty) {
		var previous int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM records WHERE job=$1 AND url=$2", s.job, o.Task.URL).Scan(&previous); err != nil {
			return err
		}
		if previous > 0 || len(o.Links) == 0 {
			o.Status = "invalid"
			o.Detail = "no records matched; check selectors or declare an empty result"
		}
	}
	seen := make(map[string]bool, len(o.Records))
	for _, r := range o.Records {
		if seen[r.Key] {
			o.Status = "invalid"
			o.Detail = "duplicate key in one document: " + r.Key
			o.Records = nil
			break
		}
		seen[r.Key] = true
	}
	return nil
}

type candidate struct{ key, url, payload, hash string }

func (s *DB) saveCandidates(ctx context.Context, tx *sql.Tx, o *Outcome) (int, error) {
	u := o.Task.URL
	if _, err := tx.ExecContext(ctx, "DELETE FROM candidates WHERE job=$1 AND url=$2", s.job, u); err != nil {
		return 0, err
	}
	if o.Withdraw {
		// An access decision is not evidence of a catalog deletion. Remove the
		// inaccessible representation and audit the withdrawal separately.
		ids, err := s.previous(ctx, tx, u)
		if err != nil {
			return 0, err
		}
		for k := range ids {
			if err = s.log(ctx, tx, "withdrawal", u, map[string]string{"key": k, "action": "withdrawn"}); err != nil {
				return 0, err
			}
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM records WHERE job=$1 AND url=$2", s.job, u)
		return 0, err
	}
	if o.Status != "done" {
		return 0, s.mark(ctx, tx, u, "unverified")
	}
	priority := s.otherPriority
	if rank, ok := s.priority[u]; ok {
		priority = rank
	}
	ttl := s.config.TTL("catalog")
	var records []candidate
	staged := s.staged()
	batch := insertBatch{width: 6, prefix: "INSERT INTO candidates(job,url,id,payload,fingerprint,priority) VALUES "}
	if !staged {
		records = make([]candidate, 0, len(o.Records))
	}
	for _, r := range o.Records {
		b, err := json.Marshal(r)
		if err != nil {
			return 0, err
		}
		fields, err := json.Marshal(r.Fields)
		if err != nil {
			return 0, err
		}
		c := candidate{r.Key, r.URL, string(b), Hash(fields)}
		if len(s.config.Freshness) > 0 {
			for name := range r.Fields {
				for _, key := range []string{name, name + "s"} {
					if key == "images" {
						continue
					}
					if d := s.config.TTL(key); d > 0 && (ttl == 0 || d < ttl) {
						ttl = d
					}
				}
			}
		}
		if staged {
			batch.args = append(batch.args, s.job, u, c.key, c.payload, c.hash, priority)
			if len(batch.args) == batchRows*batch.width {
				if err = batch.flush(ctx, tx, s.pg); err != nil {
					return 0, err
				}
			}
		} else {
			records = append(records, c)
		}
	}
	if err := batch.flush(ctx, tx, s.pg); err != nil {
		return 0, err
	}
	if ttl > 0 {
		if _, err := tx.ExecContext(ctx, "INSERT INTO schedule(job,url,due) VALUES($1,$2,$3) ON CONFLICT(job,url) DO UPDATE SET due=excluded.due", s.job, u, time.Now().Add(ttl).UnixMilli()); err != nil {
			return 0, err
		}
	}
	if s.staged() {
		return 0, nil
	}
	return s.apply(ctx, tx, u, records)
}

// mark changes verification metadata only. It must never generate a price
// change, deletion or notification.
func (s *DB) mark(ctx context.Context, tx *sql.Tx, u, status string) error {
	rows, err := tx.QueryContext(ctx, "SELECT id,payload FROM records WHERE job=$1 AND url=$2", s.job, u)
	if err != nil {
		return err
	}
	defer rows.Close()
	updates := map[string]string{}
	for rows.Next() {
		var id, raw string
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		var obj map[string]json.RawMessage
		if err = json.Unmarshal([]byte(raw), &obj); err != nil {
			return err
		}
		obj["status"], _ = json.Marshal(status)
		b, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		updates[id] = string(b)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for id, payload := range updates {
		if _, err = tx.ExecContext(ctx, "UPDATE records SET payload=$1 WHERE job=$2 AND id=$3", payload, s.job, id); err != nil {
			return err
		}
	}
	return nil
}

type prior struct{ url, hash string }

func (s *DB) previous(ctx context.Context, tx *sql.Tx, url string) (map[string]prior, error) {
	query := "SELECT id,url,fingerprint FROM records WHERE job=$1"
	args := []any{s.job}
	if url != "" {
		query += " AND url=$2"
		args = append(args, url)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	m := map[string]prior{}
	for rows.Next() {
		var k string
		var p prior
		if err = rows.Scan(&k, &p.url, &p.hash); err != nil {
			return nil, err
		}
		m[k] = p
	}
	return m, rows.Err()
}

func (s *DB) apply(ctx context.Context, tx *sql.Tx, url string, records []candidate) (int, error) {
	previous, err := s.previous(ctx, tx, url)
	if err != nil {
		return 0, err
	}
	changes := 0
	rows := insertBatch{
		width:  5,
		prefix: "INSERT INTO records(job,id,url,payload,fingerprint) VALUES ",
		suffix: " ON CONFLICT(job,id) DO UPDATE SET url=excluded.url,payload=excluded.payload,fingerprint=excluded.fingerprint",
	}
	events := insertBatch{width: 5, prefix: "INSERT INTO events(job,at,kind,url,details) VALUES "}
	for i, r := range records {
		old := previous[r.key]
		delete(previous, r.key)
		if old.hash != r.hash {
			action := "updated"
			if old.hash == "" {
				action = "added"
			}
			details, err := json.Marshal(map[string]string{"key": r.key, "action": action, "before": old.hash, "after": r.hash})
			if err != nil {
				return 0, err
			}
			events.args = append(events.args, s.job, time.Now().UTC().Format(time.RFC3339Nano), "change", r.url, string(details))
			changes++
		}
		rows.args = append(rows.args, s.job, r.key, r.url, r.payload, r.hash)
		if (i+1)%batchRows == 0 || i+1 == len(records) {
			if err = events.flush(ctx, tx, s.pg); err != nil {
				return 0, err
			}
			if err = rows.flush(ctx, tx, s.pg); err != nil {
				return 0, err
			}
		}
	}
	for k, p := range previous {
		// A missing URL (pagination drift) or an unreadable page proves nothing.
		if url == "" {
			var done int
			if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM tasks WHERE job=$1 AND url=$2 AND status='done'", s.job, p.url).Scan(&done); err != nil {
				return 0, err
			}
			if done == 0 {
				continue
			}
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM records WHERE job=$1 AND id=$2", s.job, k); err != nil {
			return 0, err
		}
		if err = s.log(ctx, tx, "change", p.url, map[string]string{"key": k, "action": "deleted", "before": p.hash}); err != nil {
			return 0, err
		}
		changes++
	}
	return changes, nil
}

func (s *DB) candidates(ctx context.Context, tx *sql.Tx, report *QualityReport) ([]candidate, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id,url,payload,fingerprint FROM candidates WHERE job=$1 ORDER BY id,priority,url", s.job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []candidate
	counts := map[string]int{}
	duplicate, conflict := false, false
	for rows.Next() {
		var c candidate
		if err = rows.Scan(&c.key, &c.url, &c.payload, &c.hash); err != nil {
			return nil, err
		}
		if len(records) > 0 {
			last := records[len(records)-1]
			if last.key == c.key {
				if !duplicate {
					report.Duplicates++
					duplicate = true
				}
				if !conflict && c.hash != last.hash {
					report.Conflicts++
					conflict = true
				}
				continue
			}
		}
		duplicate, conflict = false, false
		records = append(records, c)
		var r struct {
			Fields map[string]any `json:"fields"`
		}
		if err = json.Unmarshal([]byte(c.payload), &r); err != nil {
			return nil, err
		}
		for k, v := range r.Fields {
			if v != nil && strings.TrimSpace(fmt.Sprint(v)) != "" {
				counts[k]++
			}
		}
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	report.Records = len(records)
	report.Coverage = map[string]float64{}
	for name := range s.config.Fields {
		report.Coverage[name] = 100 * float64(counts[name]) / float64(max(1, len(records)))
	}
	return records, nil
}

func (r *QualityReport) Evaluate(q *spec.Quality) {
	if q == nil {
		return
	}
	if r.Records < q.MinRecords {
		r.Issues = append(r.Issues, fmt.Sprintf("expected at least %d records", q.MinRecords))
	}
	if q.MaxDropPercent != nil && r.Previous > 0 && float64(r.Previous-r.Records)*100 > float64(r.Previous)*(*q.MaxDropPercent) {
		r.Issues = append(r.Issues, fmt.Sprintf("record drop exceeds %g%%", *q.MaxDropPercent))
	}
	if q.UniqueKeys && r.Duplicates > 0 {
		r.Issues = append(r.Issues, "duplicate keys across sources")
	}
	for k, v := range q.RequiredCoverage {
		if r.Coverage[k] < v {
			r.Issues = append(r.Issues, fmt.Sprintf("%s coverage below %g%%", k, v))
		}
	}
	sort.Strings(r.Issues)
}

func (s *DB) Finalize(ctx context.Context, complete bool) (int, *QualityReport, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback()
	if s.pg && s.shared {
		if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1),0)", s.job); err != nil {
			return 0, nil, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT DISTINCT url FROM records WHERE job=$1 AND url NOT IN (SELECT url FROM tasks WHERE job=$1)", s.job)
	if err != nil {
		return 0, nil, err
	}
	var stale []string
	for rows.Next() {
		var u string
		if err = rows.Scan(&u); err != nil {
			rows.Close()
			return 0, nil, err
		}
		stale = append(stale, u)
	}
	if err = rows.Err(); err != nil {
		return 0, nil, err
	}
	for _, u := range stale {
		if err = s.mark(ctx, tx, u, "stale"); err != nil {
			return 0, nil, err
		}
	}
	if !s.staged() {
		return 0, nil, tx.Commit()
	}
	// A pre-upgrade checkpoint does not have staged rows. A plain resume
	// must never interpret this as an authoritative empty catalog.
	var started int
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM events WHERE job=$1 AND kind='traversal'", s.job).Scan(&started); err != nil {
		return 0, nil, err
	}
	if started == 0 {
		return 0, nil, tx.Commit()
	}
	var saved string
	// Reopening a finished checkpoint should not rewrite every row or
	// shift the comparison baseline. A crash before publication leaves a
	// newer checkpoint event, so a resume will still perform reconciliation.
	err = tx.QueryRowContext(ctx, "SELECT details FROM events WHERE job=$1 AND kind='quality' AND seq>COALESCE((SELECT MAX(seq) FROM events WHERE job=$1 AND kind IN ('traversal','checkpoint')),0) ORDER BY seq DESC LIMIT 1", s.job).Scan(&saved)
	if err == nil {
		var report QualityReport
		if err = json.Unmarshal([]byte(saved), &report); err != nil {
			return 0, nil, err
		}
		return 0, &report, tx.Commit()
	}
	if err != sql.ErrNoRows {
		return 0, nil, err
	}
	r := &QualityReport{}
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM records WHERE job=$1", s.job).Scan(&r.Previous); err != nil {
		return 0, nil, err
	}
	records, err := s.candidates(ctx, tx, r)
	if err != nil {
		return 0, nil, err
	}
	r.Evaluate(s.config.Quality)
	if !complete && (s.config.Quality != nil || r.Previous > 0) {
		r.Issues = append(r.Issues, "incomplete traversal")
	}
	changes := 0
	if len(r.Issues) == 0 {
		changes, err = s.apply(ctx, tx, "", records)
		if err != nil {
			return 0, nil, err
		}
	} else {
		r.Quarantined = true
		// Keep every candidate for inspection. Never advance the published baseline.
		if _, err = tx.ExecContext(ctx, "DELETE FROM schedule WHERE job=$1", s.job); err != nil {
			return 0, nil, err
		}
	}
	if err = s.log(ctx, tx, "quality", "", r); err != nil {
		return 0, nil, err
	}
	return changes, r, tx.Commit()
}
