package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"

	"stiletto/internal/document"
	"stiletto/internal/extract"
	"stiletto/internal/runner"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/internal/toolbox"
	"stiletto/internal/workbench"
	"stiletto/pkg/sdk"
	"stiletto/schema"
)

// Agent arguments are inline. Only the operator can bind a catalog at startup.
type spiderText string

const maxSpecBytes = 128 << 10

var sampleLimits = extract.SampleLimits{Rows: 20_000, Fields: 200_000, Bytes: 16 << 20}

func (s *spiderText) UnmarshalJSON(raw []byte) error {
	if len(raw) > 0 && raw[0] == '{' {
		*s = spiderText(raw)
		return nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return err
	}
	*s = spiderText(text)
	return nil
}

func (raw spiderText) compile() (spec.Spec, *extract.Extractor, error) {
	if len(raw) > maxSpecBytes {
		return spec.Spec{}, nil, errors.New("inline spec exceeds 128 KiB")
	}
	s, err := spec.Parse([]byte(raw))
	var x *extract.Extractor
	if err == nil {
		x, err = extract.Compile(s)
	}
	if err != nil {
		return s, nil, toolbox.Failure("invalid_spec", err, "Review spider_schema and run plan on the corrected spec.")
	}
	return s, x, nil
}

type specArgs struct {
	Spec spiderText `json:"spec" jsonschema:"Inline spider v1 as a JSON object or YAML, TOML or JSON text. Use spider_schema for the contract."`
}
type scopeArgs struct {
	specArgs
	Base     string            `json:"base,omitempty" jsonschema:"In-scope URL for resolving relative references. Defaults to the first seed."`
	URLs     []string          `json:"urls" jsonschema:"Up to 100 relative or absolute links to check."`
	Policies map[string]string `json:"policies,omitempty" jsonschema:"Optional robots.txt text keyed by exact origin. Missing policies stay unchecked."`
}
type scopeResult struct {
	Checks []workbench.URLCheck `json:"checks"`
}
type discoveryArgs struct {
	URL     string `json:"url" jsonschema:"Absolute public http or https URL. Used only to resolve links."`
	Body    string `json:"body" jsonschema:"Inline public document. Never a path."`
	Format  string `json:"format,omitempty" jsonschema:"html, json, jsonl, csv, feed or sitemap. Defaults to JSON detection then HTML."`
	Robots  string `json:"robots,omitempty" jsonschema:"Optional X-Robots-Tag directives."`
	Contact string `json:"contact,omitempty" jsonschema:"Operator email or HTTPS contact for the draft. Defaults to operator@example.invalid."`
}
type discoveryResult struct {
	Sources       []reference `json:"sources"`
	Spec          string      `json:"spec"`
	SampleRecords int         `json:"sample_records"`
}
type fixtureArgs struct {
	specArgs
	Fixture workbench.Fixture `json:"fixture"`
}
type previewArgs struct {
	fixtureArgs
	Limit  int `json:"limit,omitempty" jsonschema:"Page size, 1 to 100. Defaults to 10."`
	Offset int `json:"offset,omitempty" jsonschema:"Skip this many records."`
}
type suiteArgs struct {
	specArgs
	workbench.Suite
}
type compareArgs struct {
	suiteArgs
	Candidate spiderText `json:"candidate" jsonschema:"Inline replacement spec. Use the same identity fields to compare records."`
}
type recordArgs struct {
	Records []sdk.Record `json:"records" jsonschema:"Inline records from preview or export. Each needs a fields object. Other metadata is optional."`
}
type queryArgs struct {
	recordArgs
	workbench.Query
}

func (a recordArgs) walk(visit func(sdk.Record) error) error {
	for _, r := range a.Records {
		if err := visit(r); err != nil {
			return err
		}
	}
	return nil
}
func (a recordArgs) names() []string {
	names := map[string]bool{}
	for _, r := range a.Records {
		for k := range r.Fields {
			names[k] = true
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// The same limits shown to clients are checked by the schema validator.
func arguments(s *jsonschema.Schema) {
	if slices.Contains(s.Types, "array") {
		s.Types = nil
		s.Type = "array"
	}
	if s.Items != nil {
		arguments(s.Items)
	}
	for name, p := range s.Properties {
		arguments(p)
		switch name {
		case "spec", "candidate":
			p.Type = ""
			p.AnyOf = []*jsonschema.Schema{{Type: "object"}, {Type: "string", MinLength: jsonschema.Ptr(1)}}
		case "format":
			p.Enum = []any{"html", "json", "jsonl", "csv", "feed", "sitemap"}
		case "op":
			p.Enum = []any{"eq", "ne", "contains", "gt", "gte", "lt", "lte", "present", "missing"}
		case "value":
			p.Types = []string{"string", "number", "boolean"}
		case "depth", "offset", "previous", "expect_count":
			p.Minimum = jsonschema.Ptr(0.0)
		case "limit":
			p.Minimum = jsonschema.Ptr(1.0)
			p.Maximum = jsonschema.Ptr(float64(workbench.MaxLimit))
			p.Default = json.RawMessage("10")
		case "fixtures":
			p.MinItems = jsonschema.Ptr(1)
			p.MaxItems = jsonschema.Ptr(workbench.MaxFixtures)
		case "urls":
			p.MinItems = jsonschema.Ptr(1)
			p.MaxItems = jsonschema.Ptr(100)
		case "expect_links":
			p.MaxItems = jsonschema.Ptr(workbench.MaxLinks)
			p.Items.MinLength = jsonschema.Ptr(1)
		case "records":
			p.Items.Required = []string{"fields"}
			p.MaxItems = jsonschema.Ptr(10000)
		case "where":
			p.MaxItems = jsonschema.Ptr(32)
		}
	}
}

func inferFixture(ctx context.Context, a discoveryArgs) (discoveryResult, error) {
	var out discoveryResult
	if a.Contact == "" {
		a.Contact = "operator@example.invalid"
	}
	s, err := discoverySpec(a.URL, a.Contact)
	if err != nil {
		return out, err
	}
	body := []byte(a.Body)
	media := document.Media(a.Format)
	if media == "" {
		media = document.Fixture("", body)
	}
	refs, n, err := draft(sampleLimits.Apply(ctx), &s, body, media, a.Robots, nil)
	if err != nil {
		return out, err
	}
	if a.Format == "feed" && len(s.Feeds) == 0 || a.Format == "sitemap" && len(s.Sitemaps) == 0 {
		return out, errors.New("the XML document does not match the supplied feed or sitemap format")
	}
	raw, err := yaml.Marshal(s)
	if err != nil {
		return out, err
	}
	return discoveryResult{Sources: refs, Spec: string(raw), SampleRecords: n}, nil
}

func diagnoseFixture(ctx context.Context, a fixtureArgs) (diagnosis, error) {
	ctx = sampleLimits.Apply(ctx)
	s, _, err := a.Spec.compile()
	if err != nil {
		return diagnosis{}, err
	}
	f, err := a.Fixture.Resolve(s)
	if err != nil {
		return diagnosis{}, err
	}
	if f.Format == "feed" || f.Format == "sitemap" {
		return diagnosis{}, errors.New("use preview for feeds and sitemaps")
	}
	pages := []store.Page{{URL: f.URL, Body: []byte(f.Body), Robots: f.Robots, Media: document.Media(f.Format)}}
	d, err := measure(ctx, s, pages, 0)
	if err != nil {
		return d, err
	}
	if ctx.Err() != nil {
		return d, ctx.Err()
	}
	candidate, err := proposal(ctx, s, pages, &d, false)
	if err != nil || d.Proposed == nil {
		return d, err
	}
	b, err := yaml.Marshal(candidate)
	d.Candidate = string(b)
	return d, err
}

const exampleSpider = "version: 1\nname: books\ncontact: operator@example.invalid\nseeds: [https://example.invalid/books]\nitems: article\nfields:\n  title: {css: h2, required: true}\n  price: {css: .price, type: currency}\nkey: [title]\n"

var registry = sync.OnceValue(func() toolbox.Registry {
	base := specArgs{Spec: exampleSpider}
	f := workbench.Fixture{Body: `<article><h2>Atlas</h2><b class="price">$18.50</b></article>`}
	suite := suiteArgs{base, workbench.Suite{Fixtures: []workbench.Case{{Fixture: f, Expect: []map[string]any{{"title": "Atlas"}}}}}}
	rows := recordArgs{[]sdk.Record{{Fields: map[string]any{"title": "Atlas", "price": 18.5}}, {Fields: map[string]any{"title": "Notes", "price": 5}}}}
	return toolbox.Registry{
		toolbox.Define("spider_schema", "Read the spider v1 JSON Schema. Use plan to check selectors and cross-field rules.", struct{}{}, func(context.Context, struct{}) (map[string]any, error) {
			var s map[string]any
			err := json.Unmarshal([]byte(schema.Spider), &s)
			return s, err
		}, arguments),
		toolbox.Define("discover", "Infer a reviewable YAML spider and list published sources from an inline public sample. Pass spec to preview.", discoveryArgs{URL: "https://example.invalid/books", Body: f.Body}, inferFixture, arguments),
		toolbox.Define("plan", "Validate a spider and explain its scope, identity, effective limits, environment variable names and warnings. No network or state access.", base, func(_ context.Context, a specArgs) (workbench.Plan, error) {
			s, _, err := a.Spec.compile()
			if err != nil {
				return workbench.Plan{}, err
			}
			return workbench.Describe(s), nil
		}, arguments),
		toolbox.Define("check_scope", "Normalize proposed links, check paths and optionally test supplied robots.txt rules. A static check cannot authorize a request.", scopeArgs{specArgs: base, URLs: []string{"/books/2", "/private", "https://other.invalid/"}, Policies: map[string]string{"https://example.invalid": "User-agent: *\nDisallow: /private\n"}}, func(_ context.Context, a scopeArgs) (scopeResult, error) {
			s, _, err := a.Spec.compile()
			if err != nil {
				return scopeResult{}, err
			}
			checks, err := workbench.CheckURLs(s, a.Base, a.URLs, a.Policies)
			return scopeResult{checks}, err
		}, arguments),
		toolbox.Define("preview", "Extract a bounded page of records with field evidence, coverage and link decisions. Feeds and sitemaps return links.", previewArgs{fixtureArgs: fixtureArgs{base, f}}, func(ctx context.Context, a previewArgs) (workbench.Preview, error) {
			s, x, err := a.Spec.compile()
			if err != nil {
				return workbench.Preview{}, err
			}
			result, err := workbench.Inspect(sampleLimits.Apply(ctx), s, x, a.Fixture, a.Offset, a.Limit)
			if err != nil {
				return result, toolbox.Failure("invalid_fixture", err, "Check the URL, format and selectors. Try diagnose for missing fields.")
			}
			return result, nil
		}, arguments),
		toolbox.Define("diagnose", "Measure coverage and test local CSS fallbacks on a sample. Pass the suggested candidate to compare. No model is contacted.", fixtureArgs{base, workbench.Fixture{Body: `<article><h2>Atlas</h2><b class="price-current">$18.50</b></article>`}}, diagnoseFixture, arguments),
		toolbox.Define("verify", "Check several pages together, assert expected rows, resolve duplicate keys and apply quality thresholds. Inspect passed.", suite, func(ctx context.Context, a suiteArgs) (workbench.Report, error) {
			s, _, err := a.Spec.compile()
			if err != nil {
				return workbench.Report{}, err
			}
			return workbench.Verify(sampleLimits.Apply(ctx), s, a.Suite)
		}, arguments),
		toolbox.Define("compare", "Compare two spiders on identical samples. Review passed, comparable, changed fields, lost keys and coverage regressions.", compareArgs{suite, exampleSpider + "follow: a.next\n"}, func(ctx context.Context, a compareArgs) (workbench.Comparison, error) {
			s, _, err := a.Spec.compile()
			if err != nil {
				return workbench.Comparison{}, err
			}
			c, _, err := a.Candidate.compile()
			if err != nil {
				return workbench.Comparison{}, err
			}
			return workbench.Compare(sampleLimits.Apply(ctx), s, c, a.Suite)
		}, arguments),
		toolbox.Define("profile", "Measure field coverage, types, selector sources and numeric min, max and mean across supplied records.", rows, func(ctx context.Context, a recordArgs) (workbench.Profile, error) {
			return workbench.Summarize(ctx, nil, a.walk)
		}, arguments),
		toolbox.Define("query", "Filter, sort, project and paginate inline records. Preserves provenance for selected fields.", queryArgs{rows, workbench.Query{Where: []workbench.Filter{{Field: "price", Op: "gte", Value: 10}}, Sort: "price", Desc: true}}, func(ctx context.Context, a queryArgs) (workbench.Selection, error) {
			return a.Query.Run(ctx, a.names(), a.walk)
		}, arguments),
	}
})

func toolsCommand(ctx context.Context, args []string, in io.Reader, out io.Writer) (int, error) {
	enc := json.NewEncoder(out)
	tools := registry()
	switch args[0] {
	case "mcp":
		if len(args) > 1 {
			extra, err := catalogTools(ctx, args[1:])
			if err != nil {
				return 1, err
			}
			tools = slices.Concat(tools, extra)
		}
		return 0, tools.Serve(ctx, runner.Version, in, out)
	case "tools":
		if len(args) == 2 && args[1] == "--compact" {
			var list []map[string]any
			for _, t := range tools {
				list = append(list, map[string]any{"name": t.Name, "description": t.Description, "required": append([]string{}, t.InputSchema.Required...)})
			}
			return 0, enc.Encode(map[string]any{
				"contract_version": 1, "version": runner.Version, "instructions": toolbox.Instructions,
				"describe": "stiletto tools NAME", "invoke": "stiletto call NAME < arguments.json", "tools": list,
			})
		}
		if len(args) == 3 && args[2] == "--example" {
			if t := tools.Lookup(args[1]); t != nil {
				return 0, enc.Encode(t.Example)
			}
		}
		if len(args) == 1 {
			return 0, enc.Encode(map[string]any{
				"contract_version": 1, "version": runner.Version, "instructions": toolbox.Instructions,
				"max_input_bytes": toolbox.MaxInput, "max_output_bytes": toolbox.MaxOutput,
				"sample_limits": sampleLimits, "max_spec_bytes": maxSpecBytes,
				"invoke": "stiletto call NAME < arguments.json", "tools": tools,
			})
		}
		if len(args) == 2 {
			if t := tools.Lookup(args[1]); t != nil {
				return 0, enc.Encode(t)
			}
		}
		return 1, errors.New("usage: stiletto tools [--compact | NAME [--example]]")
	}
	fail := func(e *toolbox.Problem) (int, error) {
		return 1, enc.Encode(map[string]any{"error": e})
	}
	if len(args) != 2 || tools.Lookup(args[1]) == nil {
		return fail(toolbox.Failure("unknown_tool", errors.New("expected stiletto call NAME"), "List available names with stiletto tools."))
	}
	b, err := io.ReadAll(io.LimitReader(in, toolbox.MaxInput+1))
	if err != nil {
		return fail(toolbox.Failure("read_error", err, "Send a single JSON object on stdin."))
	}
	result, problem := tools.Lookup(args[1]).Call(ctx, b)
	if problem != nil {
		return fail(problem)
	}
	return 0, enc.Encode(result)
}
