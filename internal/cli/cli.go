package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"stiletto/internal/agent"
	buildspider "stiletto/internal/build"
	"stiletto/internal/csvreport"
	"stiletto/internal/document"
	"stiletto/internal/extract"
	"stiletto/internal/fetch"
	"stiletto/internal/politeness"
	"stiletto/internal/publish"
	"stiletto/internal/runner"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
	"stiletto/schema"
)

const usage = `Stiletto ` + runner.Version + ` — resumable public-data crawls

Offline analysis
  stiletto plan SPEC
  stiletto preview SPEC FIXTURE [--url URL] [--format FORMAT] [--depth N] [--robots RULES] [--offset N] [--limit N]
  stiletto verify SPEC SUITE.json
  stiletto compare SPEC CANDIDATE SUITE.json
  stiletto profile SPEC [--state PATH|DSN | --fixture FILE]
  stiletto query SPEC [--state PATH|DSN | --fixture FILE] [--where JSON] [--select FIELDS] [--sort FIELD] [--desc] [--offset N] [--limit N]

AI and automation
  stiletto schema
  stiletto tools [--compact | NAME [--example]]
  stiletto call NAME < arguments.json
  stiletto mcp [--catalog SPEC --state FILE.sqlite [--fields FIELDS]]

Spiders and checkpoints
  stiletto discover URL --contact CONTACT [--out DIR] [--fixture FILE]
  stiletto diagnose SPEC [--state PATH|DSN] [--fixture FILE] [--suggest FILE] [--ai]
  stiletto validate SPEC
  stiletto run SPEC [--state PATH|DSN] [--pages N] [--output FILE] [--fresh]
  stiletto build SPEC --output BINARY
  stiletto dry-run SPEC FIXTURE
  stiletto check SPEC FIXTURE EXPECTED
  stiletto new --name NAME --seed URL --contact CONTACT --describe TEXT --out DIR [--fixture FILE]
  stiletto export SPEC [--state PATH|DSN] [--format jsonl|parquet|csv] [--changes-only] [--output FILE.csv]
  stiletto view FILE.csv
  stiletto replay|diff|audit|scope|coverage|metrics SPEC [--state PATH|DSN]
  stiletto publish SPEC --to s3://bucket/key|gs://bucket/key [--format jsonl|parquet]
  stiletto notify SPEC --to https://hook|kafka://broker/topic
  stiletto raw|screenshot SPEC --url URL [--state PATH|DSN]
  stiletto doctor | version
`

func Main(ctx context.Context, args []string, input io.Reader, out, stderr io.Writer, sources fs.FS) (int, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, e := fmt.Fprint(out, usage)
		return 0, e
	}
	cmd := args[0]
	switch cmd {
	case "schema":
		if len(args) != 1 {
			return 1, fmt.Errorf("usage: stiletto schema")
		}
		_, e := io.WriteString(out, schema.Spider)
		return 0, e
	case "tools", "call", "mcp":
		return toolsCommand(ctx, args, input, out)
	case "version", "--version":
		_, e := fmt.Fprintln(out, runner.Version)
		return 0, e
	case "doctor":
		deps := map[string]any{"stiletto": runner.Version, "go": runtime.Version(), "state": dbType(runner.State())}
		for _, k := range []string{"go", "chromium", "google-chrome"} {
			path, _ := exec.LookPath(k)
			deps[k+"_path"] = path
		}
		return 0, json.NewEncoder(out).Encode(deps)
	case "view":
		if len(args) != 2 {
			return 1, fmt.Errorf("usage: stiletto view FILE.csv")
		}
		if err := csvreport.View(ctx, args[1], sources); err != nil {
			return 1, err
		}
		_, err := fmt.Fprintln(out, csvreport.HTMLPath(args[1]))
		return 0, err
	case "discover":
		return 0, discover(ctx, args[1:], out, stderr, sources)
	case "diagnose":
		return 0, diagnose(ctx, args[1:], out, stderr)
	case "new":
		return 0, author(ctx, args[1:], input, out, stderr)
	case "run", "validate", "build", "dry-run", "check", "export", "replay", "diff", "audit", "scope", "coverage", "metrics", "notify", "publish", "raw", "screenshot", "plan", "preview", "verify", "compare", "profile", "query":
	default:
		return 1, fmt.Errorf("unknown command %q\n%s", cmd, usage)
	}
	if len(args) < 2 {
		return 1, fmt.Errorf("%s needs a spider spec", cmd)
	}
	data, e := os.ReadFile(args[1])
	if e != nil {
		return 1, e
	}
	if cmd == "run" {
		return runner.Execute(ctx, data, args[2:], out, stderr, sources, args[1])
	}
	s, e := spec.Parse(data)
	if e != nil {
		return 1, e
	}
	x, e := extract.Compile(s)
	if e != nil {
		return 1, e
	}
	f := flag.NewFlagSet(cmd, flag.ContinueOnError)
	f.SetOutput(stderr)
	switch cmd {
	case "plan", "preview", "verify", "compare", "profile", "query":
		return analyze(ctx, cmd, s, x, args[2:], out, stderr)
	case "validate":
		if len(args) != 2 {
			return 1, fmt.Errorf("usage: stiletto validate SPEC")
		}
		return 0, json.NewEncoder(out).Encode(map[string]any{"valid": true, "name": s.Name, "hash": s.Hash()})
	case "dry-run", "check":
		if cmd == "dry-run" && len(args) != 3 || cmd == "check" && len(args) != 4 {
			return 1, fmt.Errorf("spec and fixture required; check also requires expected JSON")
		}
		b, e := os.ReadFile(args[2])
		if e != nil {
			return 1, e
		}
		u, e := s.SampleURL("")
		if e != nil {
			return 1, e
		}
		result, e := x.ExtractContext(ctx, u, b, fixtureMedia(s, u, args[2], b), "")
		if e != nil {
			return 1, e
		}
		if cmd == "check" {
			b, e = os.ReadFile(args[3])
			if e != nil {
				return 1, e
			}
			var expected []sdk.Record
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.UseNumber()
			if e = dec.Decode(&expected); e != nil {
				return 1, e
			}
			// Older fixtures predate field-level evidence.
			for i, r := range expected {
				if r.Provenance == nil && i < len(result.Records) {
					result.Records[i].Provenance = nil
				}
			}
			actual, _ := json.Marshal(result.Records)
			want, _ := json.Marshal(expected)
			if !bytes.Equal(actual, want) {
				return 1, fmt.Errorf("fixture records differ from %s", args[3])
			}
			_, e = fmt.Fprintln(out, "ok")
			return 0, e
		}
		for _, r := range result.Records {
			if e = json.NewEncoder(out).Encode(r); e != nil {
				return 1, e
			}
		}
		return 0, nil
	case "build":
		dest := f.String("output", "", "standalone binary path")
		if e = f.Parse(args[2:]); e != nil {
			return 1, e
		}
		if *dest == "" || f.NArg() > 0 {
			return 1, fmt.Errorf("build requires --output BINARY")
		}
		info, e := os.Stat(*dest)
		if e == nil {
			src, _ := os.Stat(args[1])
			if os.SameFile(info, src) {
				return 1, fmt.Errorf("output conflicts with spec")
			}
		}
		return 0, buildspider.Binary(ctx, sources, s, data, *dest)
	}
	var dest, format, pageURL, output string
	var changes bool
	if cmd == "screenshot" || cmd == "raw" {
		f.StringVar(&pageURL, "url", "", "archived page URL")
	}
	if cmd == "notify" || cmd == "publish" {
		f.StringVar(&dest, "to", "", "delivery destination")
	}
	if cmd == "export" {
		f.BoolVar(&changes, "changes-only", false, "export changed keys since the latest traversal, including tombstones")
		f.StringVar(&output, "output", "", "CSV file to write with its HTML viewer")
		f.StringVar(&format, "format", "", "jsonl, parquet, or csv")
	} else if cmd == "publish" {
		f.StringVar(&format, "format", "jsonl", "jsonl or parquet")
	}
	state := f.String("state", runner.State(), "SQLite path or PostgreSQL URL")
	if e = f.Parse(args[2:]); e != nil {
		return 1, e
	}
	if f.NArg() != 0 {
		return 1, fmt.Errorf("unexpected arguments")
	}
	if cmd == "export" {
		if format == "" {
			format = "jsonl"
			if csvreport.IsCSV(output) {
				format = "csv"
			}
		}
		if format == "csv" || output != "" {
			if format != "csv" || !csvreport.IsCSV(output) {
				return 1, fmt.Errorf("CSV and HTML export requires --output FILE.csv")
			}
			if e = runner.CheckPaths(s, output, *state, args[1]); e != nil {
				return 1, e
			}
		}
	}
	open := store.OpenReader
	if cmd == "notify" {
		open = store.Open
	}
	db, e := open(ctx, *state, s.Name)
	if e != nil {
		return 1, e
	}
	defer db.Close()
	switch cmd {
	case "export":
		db.ChangesOnly(changes)
		if format == "csv" {
			if e = runner.ExportCSV(ctx, s, db, output, sources); e == nil {
				_, e = fmt.Fprintln(out, output, csvreport.HTMLPath(output))
			}
		} else {
			e = publish.Snapshot(ctx, db, out, format)
		}
	case "raw", "screenshot":
		e = db.Artifact(ctx, pageURL, cmd, out)
	case "publish":
		e = publish.Object(ctx, db, dest, format)
	case "notify":
		e = publish.Changes(ctx, db, dest)
	case "replay":
		e = runner.Replay(ctx, s, db, out)
	case "diff":
		e = db.Events(ctx, []string{"change", "withdrawal"}, out)
	case "scope":
		e = db.Events(ctx, []string{"scope"}, out)
	case "coverage":
		e = db.Coverage(ctx, out)
	case "audit":
		e = db.Events(ctx, nil, out)
	case "metrics":
		e = db.Metrics(ctx, out)
	}
	return 0, e
}
func dbType(state string) string {
	if strings.HasPrefix(state, "postgres") {
		return "postgres"
	}
	return "sqlite"
}
func fixtureMedia(s spec.Spec, u, path string, b []byte) string {
	for _, source := range s.CDNSources {
		if source.URL == u && source.Format != "feed" {
			return document.Media(source.Format)
		}
	}
	return document.Fixture(path, b)
}
func author(ctx context.Context, args []string, input io.Reader, out, stderr io.Writer) error {
	f := flag.NewFlagSet("new", flag.ContinueOnError)
	f.SetOutput(stderr)
	var o agent.Options
	f.StringVar(&o.Name, "name", "", "spider name")
	f.StringVar(&o.Seed, "seed", "", "public entry URL")
	f.StringVar(&o.Contact, "contact", os.Getenv("STILETTO_CONTACT"), "operator contact")
	f.StringVar(&o.Description, "describe", "", "fields to extract")
	f.StringVar(&o.Directory, "out", "", "destination directory")
	fixture := f.String("fixture", "", "local HTML, JSON, JSON Lines or CSV sample")
	recording := f.String("recording", "", "replay recorded model responses with a local fixture")
	f.BoolVar(&o.Approve, "approve", false, "approve generated artifact non-interactively")
	if e := f.Parse(args); e != nil {
		return e
	}
	if f.NArg() > 0 || o.Directory == "" || o.Name == "" || o.Seed == "" || o.Description == "" {
		return fmt.Errorf("new requires --out, --name, --seed and --describe")
	}
	if e := spec.ValidateContact(o.Contact); e != nil {
		return e
	}
	var provider agent.Provider
	var e error
	if *recording != "" {
		if *fixture == "" {
			return fmt.Errorf("recording replay requires a local fixture")
		}
		provider, e = agent.LoadRecording(*recording)
		if e != nil {
			return e
		}
	} else {
		chat := agent.Chat{Endpoint: os.Getenv("STILETTO_MODEL_URL"), Token: os.Getenv("STILETTO_MODEL_KEY"), Model: os.Getenv("STILETTO_MODEL"), Anthropic: os.Getenv("STILETTO_MODEL_API") == "anthropic"}
		if chat.Endpoint == "" || chat.Model == "" {
			return fmt.Errorf("set STILETTO_MODEL_URL and STILETTO_MODEL for authoring")
		}
		provider = chat
	}
	if *fixture != "" {
		o.Fixture, e = os.ReadFile(*fixture)
		o.Media = document.Fixture(*fixture, o.Fixture)
	} else {
		o.Fixture, o.Media, e = sample(ctx, o)
	}
	if e != nil {
		return e
	}
	o.Input = input
	o.Preview = out
	return agent.Author(ctx, provider, o)
}
func sample(ctx context.Context, o agent.Options) ([]byte, string, error) {
	seedSpec := map[string]any{"version": 1, "name": o.Name, "seeds": []string{o.Seed}, "contact": o.Contact, "fields": map[string]any{"title": map[string]string{"css": "title"}}}
	raw, _ := json.Marshal(seedSpec)
	s, e := spec.Parse(raw)
	if e != nil {
		return nil, "", e
	}
	s.Limits.Retries = 0
	dir, e := os.MkdirTemp("", "stiletto-sample-*")
	if e != nil {
		return nil, "", e
	}
	defer os.RemoveAll(dir)
	db, e := store.Open(ctx, filepath.Join(dir, "sample.sqlite"), s.Name)
	if e != nil {
		return nil, "", e
	}
	defer db.Close()
	client, e := fetch.New(s.Contact, "", s.Limits.Timeout, s.Limits.Bytes)
	if e != nil {
		return nil, "", e
	}
	defer client.Close()
	g := politeness.New(s, client.Fetch, db, "direct")
	r := sdk.Request{Task: sdk.Task{URL: s.Seeds[0], Kind: "sample"}}
	res, e := g.Fetch(ctx, r)
	if e != nil {
		return nil, "", e
	}
	if _, e = politeness.ValidatePublic(r, res); e != nil {
		return nil, "", e
	}
	return res.Body, res.Header.Get("Content-Type"), nil
}
