package runner

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"stiletto/internal/core"
	"stiletto/internal/csvreport"
	"stiletto/internal/extract"
	"stiletto/internal/photo"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

const Version = "1.0.0"

func State() string {
	if v := os.Getenv("STILETTO_STATE"); v != "" {
		return v
	}
	return filepath.Join(".stiletto", "state.sqlite")
}
func Execute(ctx context.Context, data []byte, args []string, out, stderr io.Writer, assets fs.FS, protected ...string) (int, error) {
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	f.SetOutput(stderr)
	state := f.String("state", State(), "SQLite path or PostgreSQL URL")
	worker := f.Bool("worker", false, "join a PostgreSQL crawl as a shared worker")
	fresh := f.Bool("fresh", false, "restart traversal and explicitly accept spec drift")
	pages := f.Int("pages", 0, "lower the per-run page budget")
	output := f.String("output", "", "write JSONL, or a .csv snapshot with an HTML viewer")
	info := f.Bool("version", false, "print build information")
	archive := f.Bool("from-archive", false, "print records re-extracted offline")
	contact := f.String("contact", os.Getenv("STILETTO_CONTACT"), "operator contact override")
	if e := f.Parse(args); e != nil {
		if errors.Is(e, flag.ErrHelp) {
			return 0, nil
		}
		return 1, e
	}
	if f.NArg() != 0 || *pages < 0 {
		return 1, fmt.Errorf("unexpected arguments or invalid page limit")
	}
	s, e := spec.Parse(data)
	if e != nil {
		return 1, e
	}
	if *info {
		return 0, json.NewEncoder(out).Encode(map[string]string{"version": Version, "spec_hash": s.Hash(), "spider": s.Name})
	}
	if *contact != "" {
		if e = spec.ValidateContact(*contact); e != nil {
			return 1, e
		}
	}
	if _, e = extract.Compile(s); e != nil {
		return 1, e
	}
	if *output != "" {
		if e = CheckPaths(s, *output, *state, protected...); e != nil {
			return 1, e
		}
	}
	open := store.Open
	if *worker {
		open = store.OpenWorker
		if *fresh {
			return 1, fmt.Errorf("--fresh requires an exclusive runner")
		}
		if *output != "" {
			return 1, fmt.Errorf("export the shared snapshot after workers finish")
		}
	}
	if *archive {
		open = store.OpenReader
	}
	db, e := open(ctx, *state, s.Name)
	if e != nil {
		return 1, e
	}
	defer db.Close()
	if *archive {
		if csvreport.IsCSV(*output) {
			if err := csvreport.Export(ctx, *output, s.Names(), func(visit func(sdk.Record) error) error {
				return replayRecords(ctx, s, db, visit)
			}, assets); err != nil {
				return 1, err
			}
			return 0, nil
		}
		return 0, Replay(ctx, s, db, out)
	}
	summary, e := core.Run(ctx, s, db, core.Options{Contact: *contact, Fresh: *fresh, PageLimit: *pages, Proxy: os.Getenv("STILETTO_PROXY")})
	if e != nil {
		return 1, e
	}
	if *output != "" && summary.Status == "success" {
		if csvreport.IsCSV(*output) {
			e = ExportCSV(ctx, s, db, *output, assets)
		} else {
			e = Snapshot(ctx, db, *output)
		}
		if e != nil {
			return 1, e
		}
	}
	if e = json.NewEncoder(out).Encode(summary); e != nil {
		return 1, e
	}
	switch summary.Status {
	case "blocked":
		return 3, nil
	case "partial":
		return 2, nil
	}
	return 0, nil
}

type report struct {
	Changes  []store.Change            `json:"changes"`
	Sources  []store.Observation       `json:"sources"`
	Quality  *store.QualityReport      `json:"quality"`
	Offline  bool                      `json:"offline"`
	Bundle   photo.Bundle              `json:"bundle"`
	Keys     []string                  `json:"keys"`
	Status   []string                  `json:"status"`
	NoImages []bool                    `json:"noImages"`
	Evidence []map[string]sdk.Evidence `json:"evidence"`
}

func ExportCSV(ctx context.Context, s spec.Spec, db *store.DB, path string, assets fs.FS) error {
	info := report{Offline: photo.Enabled(s)}
	var err error
	if info.Offline {
		info.Bundle.Images = []photo.Entry{}
		info.Bundle.Collection, err = db.LastImages(ctx)
		if err != nil {
			return err
		}
	}
	info.Changes, err = db.Changes(ctx)
	if err != nil {
		return err
	}
	info.Quality, err = db.LastQuality(ctx)
	if err != nil {
		return err
	}
	if err = db.Observations(ctx, func(o store.Observation) error { info.Sources = append(info.Sources, o); return nil }); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	extra := csvreport.Sidecars{}
	local := []sdk.Record{}
	visit := func(yield func(sdk.Record) error) error {
		consume := func(r sdk.Record) error {
			info.Keys = append(info.Keys, r.Key)
			info.Status = append(info.Status, r.Status)
			info.Evidence = append(info.Evidence, r.Provenance)
			info.NoImages = append(info.NoImages, r.NoImages)
			if r.Change != "" {
				if r.Fields == nil {
					r.Fields = map[string]any{}
				}
				for k, v := range map[string]string{"_change": r.Change, "_key": r.Key} {
					for {
						if _, ok := s.Fields[k]; !ok {
							break
						}
						k = "_" + k
					}
					r.Fields[k] = v
				}
			}
			return yield(r)
		}
		if !info.Offline {
			return db.EachRecord(ctx, consume)
		}
		if err := db.EachRecord(ctx, func(r sdk.Record) error { local = append(local, r); return nil }); err != nil {
			return err
		}
		for i := range local {
			if err := info.Bundle.Localize(ctx, s, db, dir, &local[i]); err != nil {
				return err
			}
			if err := consume(local[i]); err != nil {
				return err
			}
		}
		return nil
	}
	if info.Offline {
		stem := strings.TrimSuffix(path, filepath.Ext(path))
		extra[stem+".manifest.json"] = func(w io.Writer) error { return json.NewEncoder(w).Encode(info.Bundle) }
		extra[stem+".json"] = func(w io.Writer) error { return json.NewEncoder(w).Encode(local) }
	}
	return csvreport.ExportReport(ctx, path, s.Names(), visit, assets, &info, extra)
}

func CheckPaths(s spec.Spec, path, state string, inputs ...string) error {
	if photo.Enabled(s) && csvreport.IsCSV(path) {
		stem := strings.TrimSuffix(path, filepath.Ext(path))
		for _, extra := range []string{stem + ".json", stem + ".manifest.json"} {
			if err := CheckOutput(extra, state, inputs...); err != nil {
				return err
			}
		}
	}
	return CheckOutput(path, state, inputs...)
}
func CheckOutput(path, state string, inputs ...string) error {
	protected := append([]string{state, state + "-shm", state + "-wal", state + ".lock"}, inputs...)
	outputs := []string{path}
	if csvreport.IsCSV(path) {
		outputs = append(outputs, csvreport.HTMLPath(path))
	}
	for _, dest := range outputs {
		for _, input := range protected {
			if sameFile(dest, input) {
				return fmt.Errorf("record output conflicts with an input or state file")
			}
		}
	}
	return nil
}
func sameFile(a, b string) bool {
	x, _ := filepath.Abs(a)
	y, _ := filepath.Abs(b)
	if x == y {
		return true
	}
	sa, ea := os.Stat(a)
	sb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(sa, sb)
}
func Snapshot(ctx context.Context, db *store.DB, path string) error {
	if e := os.MkdirAll(filepath.Dir(path), 0755); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".stiletto-records-*")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if e = db.Records(ctx, f); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(f.Name(), path)
}
func Replay(ctx context.Context, s spec.Spec, db *store.DB, w io.Writer) error {
	encoder := json.NewEncoder(w)
	return replayRecords(ctx, s, db, func(r sdk.Record) error { return encoder.Encode(r) })
}
func replayRecords(ctx context.Context, s spec.Spec, db *store.DB, visit func(sdk.Record) error) error {
	x, e := extract.Compile(s)
	if e != nil {
		return e
	}
	// Read the snapshot on one connection. Limit the number of pages waiting
	// for the ordered writer and share extraction slots with row workers.
	parallel := max(1, min(s.Limits.Workers, runtime.GOMAXPROCS(0), int((8<<20)/max(1, s.Limits.Bytes))))
	type pageResult struct {
		records []sdk.Record
		err     error
	}
	process := func(ctx context.Context, p store.Page) pageResult {
		r, err := x.ExtractContext(ctx, p.URL, p.Body, p.Media, p.Robots)
		if err != nil {
			return pageResult{err: fmt.Errorf("%s: %w", p.URL, err)}
		}
		for i := range r.Records {
			r.Records[i].BodyHash = p.Hash
			r.Records[i].Egress = p.Egress
		}
		return pageResult{records: r.Records}
	}
	emit := func(r pageResult) error {
		for _, record := range r.records {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(record); err != nil {
				return err
			}
		}
		return r.err
	}
	if parallel == 1 {
		return db.EachArchivedPage(ctx, s.Allowed(), func(p store.Page) error {
			return emit(process(ctx, p))
		})
	}
	workCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	window := make([]chan pageResult, parallel)
	for i := range window {
		window[i] = make(chan pageResult, 1)
	}
	started, written := 0, 0
	drain := func() error {
		next := window[written%parallel]
		written++
		return emit(<-next)
	}
	err := db.EachArchivedPage(ctx, s.Allowed(), func(p store.Page) error {
		out := window[started%parallel]
		started++
		wg.Add(1)
		go func() {
			defer wg.Done()
			out <- process(workCtx, p)
		}()
		if started-written == parallel {
			return drain()
		}
		return nil
	})
	if err != nil {
		return err
	}
	for written < started {
		if err := drain(); err != nil {
			return err
		}
	}
	return ctx.Err()
}
