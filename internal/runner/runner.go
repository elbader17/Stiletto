package runner

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"stiletto/internal/core"
	"stiletto/internal/extract"
	"stiletto/internal/spec"
	"stiletto/internal/store"
)

const Version = "0.1.0"

func State() string {
	if v := os.Getenv("STILETTO_STATE"); v != "" {
		return v
	}
	return filepath.Join(".stiletto", "state.sqlite")
}
func Execute(ctx context.Context, data []byte, args []string, out, stderr io.Writer, protected ...string) (int, error) {
	f := flag.NewFlagSet("run", flag.ContinueOnError)
	f.SetOutput(stderr)
	state := f.String("state", State(), "SQLite path or PostgreSQL URL")
	worker := f.Bool("worker", false, "join a PostgreSQL crawl as a shared worker")
	fresh := f.Bool("fresh", false, "restart traversal and explicitly accept spec drift")
	pages := f.Int("pages", 0, "lower the per-run page budget")
	output := f.String("output", "", "write JSONL snapshot")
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
		paths := append([]string{*state, *state + "-shm", *state + "-wal", *state + ".lock"}, protected...)
		for _, p := range paths {
			if sameFile(*output, p) {
				return 1, fmt.Errorf("record output conflicts with an input or state file")
			}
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
		return 0, Replay(ctx, s, db, out)
	}
	summary, e := core.Run(ctx, s, db, core.Options{Contact: *contact, Fresh: *fresh, PageLimit: *pages, Proxy: os.Getenv("STILETTO_PROXY")})
	if e != nil {
		return 1, e
	}
	if *output != "" {
		if e = Snapshot(ctx, db, *output); e != nil {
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
	x, e := extract.Compile(s)
	if e != nil {
		return e
	}
	urls, e := db.ArchiveURLs(ctx)
	if e != nil {
		return e
	}
	for _, u := range urls {
		if !s.Allowed().Allows(u) {
			continue
		}
		p, e := db.Cached(ctx, u)
		if e != nil {
			return e
		}
		res, e := x.Extract(u, p.Body, p.Media, p.Robots)
		if e != nil {
			return fmt.Errorf("%s: %w", u, e)
		}
		for _, r := range res.Records {
			r.BodyHash = p.Hash
			r.Egress = p.Egress
			if e = json.NewEncoder(w).Encode(r); e != nil {
				return e
			}
		}
	}
	return nil
}
