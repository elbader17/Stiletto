package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/go-json-experiment/json/jsontext"

	"stiletto/internal/document"
	"stiletto/internal/extract"
	"stiletto/internal/runner"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/internal/workbench"
	"stiletto/pkg/sdk"
)

func analyze(ctx context.Context, cmd string, s spec.Spec, x *extract.Extractor, args []string, out, stderr io.Writer) (int, error) {
	enc := json.NewEncoder(out)
	switch cmd {
	case "plan":
		if len(args) != 0 {
			return 1, fmt.Errorf("usage: stiletto plan SPEC")
		}
		return 0, enc.Encode(workbench.Describe(s))
	case "verify", "compare":
		compare := cmd == "compare"
		if compare && len(args) != 2 || !compare && len(args) != 1 {
			return 1, fmt.Errorf("expected verify SPEC SUITE.json or compare SPEC CANDIDATE SUITE.json")
		}
		suite, err := readSuite(s, args[len(args)-1])
		if err != nil {
			return 1, err
		}
		var result any
		var passed bool
		if compare {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return 1, err
			}
			candidate, err := spec.Parse(raw)
			if err != nil {
				return 1, err
			}
			report, err := workbench.Compare(ctx, s, candidate, suite)
			if err != nil {
				return 1, err
			}
			passed, result = report.Passed, report
		} else {
			report, err := workbench.Verify(ctx, s, suite)
			if err != nil {
				return 1, err
			}
			passed, result = report.Passed, report
		}
		if err := enc.Encode(result); err != nil {
			return 1, err
		}
		if !passed {
			return 2, nil
		}
		return 0, nil
	}
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(stderr)
	var fixture workbench.Fixture
	var path, state string
	var q workbench.Query
	var filter, fields string
	if cmd == "preview" {
		if len(args) == 0 {
			return 1, fmt.Errorf("usage: stiletto preview SPEC FIXTURE [flags]")
		}
		path, args = args[0], args[1:]
		flags.IntVar(&fixture.Depth, "depth", 0, "depth of the sample")
		flags.StringVar(&fixture.Robots, "robots", "", "X-Robots-Tag directives")
	} else {
		flags.StringVar(&path, "fixture", "", "extract a local sample instead of opening the checkpoint")
		flags.StringVar(&state, "state", "", "SQLite path or PostgreSQL URL")
	}
	flags.StringVar(&fixture.URL, "url", "", "base URL for a local sample")
	flags.StringVar(&fixture.Format, "format", "", "html, json, jsonl, csv, feed or sitemap")
	if cmd != "profile" {
		flags.IntVar(&q.Offset, "offset", 0, "skip this many rows")
		flags.IntVar(&q.Limit, "limit", 10, "rows to show (1 to 100)")
	}
	if cmd == "query" {
		flags.StringVar(&filter, "where", "", "JSON array of field, op and value conditions")
		flags.StringVar(&fields, "select", "", "comma-separated field names")
		flags.StringVar(&q.Sort, "sort", "", "sort by a scalar field")
		flags.BoolVar(&q.Desc, "desc", false, "sort descending")
	}
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if flags.NArg() != 0 || path != "" && state != "" || path == "" && (cmd == "preview" || fixture.URL != "" || fixture.Format != "") {
		return 1, fmt.Errorf("choose one source, either a fixture with optional --url and --format, or a checkpoint")
	}
	if cmd != "profile" && q.Limit <= 0 {
		return 1, fmt.Errorf("limit must be positive")
	}
	var walk workbench.Walk
	if path != "" {
		if err := loadSample(s, path, &fixture, s.Limits.Bytes); err != nil {
			return 1, err
		}
		if cmd == "preview" {
			result, err := workbench.Inspect(ctx, s, x, fixture, q.Offset, q.Limit)
			if err != nil {
				return 1, err
			}
			return 0, enc.Encode(result)
		}
		f, err := fixture.Resolve(s)
		if err != nil {
			return 1, err
		}
		if f.Format == "feed" || f.Format == "sitemap" {
			return 1, fmt.Errorf("use preview for feed or sitemap links")
		}
		page, err := x.ExtractContext(ctx, f.URL, []byte(f.Body), document.Media(f.Format), f.Robots)
		if err != nil {
			return 1, err
		}
		for i := range page.Records {
			page.Records[i].NoImages = page.NoImages
		}
		walk = recordArgs{page.Records}.walk
	} else {
		if state == "" {
			state = runner.State()
		}
		db, err := store.OpenSnapshot(ctx, state, s)
		if err != nil {
			return 1, err
		}
		defer db.Close()
		walk = func(visit func(sdk.Record) error) error { return db.EachRecord(ctx, visit) }
	}
	if cmd == "profile" {
		p, err := workbench.Summarize(ctx, s.Names(), walk)
		if err != nil {
			return 1, err
		}
		return 0, enc.Encode(p)
	}
	if fields != "" {
		for _, name := range strings.Split(fields, ",") {
			q.Select = append(q.Select, strings.TrimSpace(name))
		}
	}
	if filter != "" {
		if err := decodeObject([]byte(filter), &q.Where); err != nil || q.Where == nil {
			return 1, fmt.Errorf("--where needs a JSON array of conditions with field, op and optional value")
		}
	}
	result, err := q.Run(ctx, s.Names(), walk)
	if err != nil {
		return 1, err
	}
	return 0, enc.Encode(result)
}

func decodeObject(b []byte, v any) error {
	if !jsontext.Value(b).IsValid() {
		return fmt.Errorf("expected one UTF-8 JSON value with unique keys")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func readLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds byte limit (%d)", path, limit)
	}
	if !utf8.Valid(b) {
		return nil, fmt.Errorf("%s must be UTF-8", path)
	}
	return b, nil
}

func loadSample(s spec.Spec, path string, f *workbench.Fixture, limit int64) error {
	raw, err := readLimited(path, limit)
	if err != nil {
		return err
	}
	f.Body = string(raw)
	f.FormatFromPath(s, path)
	return nil
}

func readSuite(s spec.Spec, path string) (workbench.Suite, error) {
	var manifest struct {
		Previous int `json:"previous,omitempty"`
		Fixtures []struct {
			workbench.Case
			File string `json:"file,omitempty"`
		} `json:"fixtures"`
	}
	var suite workbench.Suite
	raw, err := readLimited(path, 4<<20)
	if err != nil {
		return suite, err
	}
	if err = decodeObject(raw, &manifest); err != nil {
		return suite, fmt.Errorf("invalid suite: %w", err)
	}
	if len(manifest.Fixtures) == 0 || len(manifest.Fixtures) > workbench.MaxFixtures {
		return suite, fmt.Errorf("expected 1 to %d fixtures", workbench.MaxFixtures)
	}
	suite.Previous = manifest.Previous
	budget := int64(128 << 20)
	for i, c := range manifest.Fixtures {
		if c.File != "" {
			if c.Body != "" || !filepath.IsLocal(c.File) {
				return suite, fmt.Errorf("fixtures[%d]: use a relative file or an inline body", i)
			}
			if err := loadSample(s, filepath.Join(filepath.Dir(path), c.File), &c.Fixture, min(s.Limits.Bytes, budget)); err != nil {
				return suite, err
			}
		} else if c.Body == "" {
			return suite, fmt.Errorf("fixtures[%d]: missing file or body", i)
		}
		budget -= int64(len(c.Body))
		if budget < 0 {
			return suite, fmt.Errorf("suite exceeds 128 MiB")
		}
		suite.Fixtures = append(suite.Fixtures, c.Case)
	}
	return suite, nil
}
