package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/internal/workbench"
	"stiletto/pkg/sdk"
	"stiletto/schema"
)

func invoke(t *testing.T, name, body string, want int) string {
	t.Helper()
	var out, stderr bytes.Buffer
	code, err := Main(context.Background(), []string{"call", name}, strings.NewReader(body), &out, &stderr, nil)
	if err != nil || code != want || stderr.Len() != 0 || !json.Valid(out.Bytes()) {
		t.Fatalf("call %s got %d, %v, stderr=%s stdout=%.400s", name, code, err, stderr.String(), out.String())
	}
	return out.String()
}

func conforms(t *testing.T, raw string, contract *jsonschema.Schema) {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatal(err)
	}
	check, err := contract.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := check.Validate(value); err != nil {
		t.Fatal(err)
	}
}

func TestToolContractsAndExamples(t *testing.T) {
	t.Setenv("STILETTO_MODEL_URL", "http://127.0.0.1:1/disabled")
	t.Setenv("STILETTO_STATE", filepath.Join(t.TempDir(), "absent.sqlite"))
	full := command(t, 0, "tools")
	compact := command(t, 0, "tools", "--compact")
	if len(compact) > len(full)/4 || strings.Contains(compact, "outputSchema") {
		t.Fatal("compact index too large")
	}
	if command(t, 0, "schema") != schema.Spider {
		t.Fatal("schema diverged")
	}
	var index struct{ Tools []struct{ Name string } }
	if err := json.Unmarshal([]byte(full), &index); err != nil || len(index.Tools) != 10 {
		t.Fatal(err, len(index.Tools))
	}
	for _, tool := range index.Tools {
		t.Run(tool.Name, func(t *testing.T) {
			var def struct {
				Name         string
				Annotations  map[string]bool
				InputSchema  *jsonschema.Schema
				OutputSchema *jsonschema.Schema
				Example      json.RawMessage
			}
			if err := json.Unmarshal([]byte(command(t, 0, "tools", tool.Name)), &def); err != nil {
				t.Fatal(err)
			}
			if def.Name != tool.Name || !def.Annotations["readOnlyHint"] || def.Annotations["openWorldHint"] ||
				!strings.Contains(compact, `"name":"`+def.Name+`"`) {
				t.Fatal(def.Name)
			}
			raw := command(t, 0, "tools", tool.Name, "--example")
			if strings.TrimSpace(raw) != string(def.Example) {
				t.Fatal("example drift")
			}
			conforms(t, raw, def.InputSchema)
			result := invoke(t, tool.Name, raw, 0)
			conforms(t, result, def.OutputSchema)
			if result != invoke(t, tool.Name, raw, 0) {
				t.Fatal("nondeterministic result")
			}
		})
	}
	if _, err := os.Stat(os.Getenv("STILETTO_STATE")); !os.IsNotExist(err) {
		t.Fatal("opened a checkpoint")
	}
}

func TestToolChainAndNoImplicitAccess(t *testing.T) {
	for _, tc := range []struct{ name, input, code string }{
		{"run", "{}", "unknown_tool"},
		{"plan", `{"spec":"README.md"}`, "invalid_spec"},
		{"plan", `{"Spec":"bad"}`, "invalid_arguments"},
		{"preview", `{"fixture":{"file":"README.md"},"spec":"bad"}`, "invalid_arguments"},
		{"preview", `{"fixture":{"body":"x"},"spec":"bad","limit":101}`, "invalid_arguments"},
		{"diagnose", `{"fixture":{"body":"x"},"spec":"bad","ai":true}`, "invalid_arguments"},
		{"verify", `{"spec":"x","fixtures":[]}`, "invalid_arguments"},
		{"profile", `{"records":[{}]}`, "invalid_arguments"},
		{"query", `{"records":[],"where":[{"op":"eval","field":"a"}]}`, "invalid_arguments"},
		{"discover", `{"url":"https://example.invalid","body":"x","robots":"noindex"}`, "invalid_arguments"},
		{"discover", `{"url":"https://example.invalid","body":"","format":"feed"}`, "invalid_arguments"},
		{"discover", `{"url":"https://example.invalid","body":"<feed/><feed/>","format":"feed"}`, "invalid_arguments"},
		{"discover", `{"url":"https://example.invalid","body":"<urlset/>","format":"feed"}`, "invalid_arguments"},
		{"catalog_query", `{}`, "unknown_tool"},
		{"spider_schema", "{} {}", "invalid_json"},
	} {
		out := invoke(t, tc.name, tc.input, 1)
		if !strings.Contains(out, `"code":"`+tc.code+`"`) || !strings.Contains(out, `"hint"`) {
			t.Fatal(tc, out)
		}
	}
	const data = `{"name":"Alpha","price":13}
{"name":"Beta","qty":1}
`
	args, _ := json.Marshal(discoveryArgs{URL: "https://example.invalid/products", Format: "jsonl", Body: data})
	var draft discoveryResult
	if err := json.Unmarshal([]byte(invoke(t, "discover", string(args), 0)), &draft); err != nil || draft.SampleRecords != 2 || !strings.Contains(draft.Spec, "qty") {
		t.Fatal(err, draft)
	}
	input, _ := json.Marshal(map[string]any{"spec": draft.Spec, "fixture": workbench.Fixture{Body: data, Format: "jsonl"}})
	var p workbench.Preview
	if err := json.Unmarshal([]byte(invoke(t, "preview", string(input), 0)), &p); err != nil || p.RecordCount != 2 || p.Coverage["qty"] != 50 {
		t.Fatal(p, err)
	}
	obj := `{"spec":{"version":1,"name":"test","contact":"owner@example.invalid","seeds":["https://example.invalid"],"fields":{"title":{"css":"h1"}}}}`
	if got := invoke(t, "plan", obj, 0); !strings.Contains(got, `"pages":100`) {
		t.Fatal(got)
	}
}

func TestNativeAnalysisCommands(t *testing.T) {
	const example = "../../examples/"
	const site = "../../testdata/site/"
	want := map[string][]string{
		`"passed":true`:              {"verify", example + "verified.yaml", site + "books.suite.json"},
		`"unchanged":2`:              {"compare", example + "catalog.yaml", example + "verified.yaml", site + "books.suite.json"},
		`"records":3`:                {"verify", example + "paged-api.yaml", site + "weather/weather.suite.json"},
		`"json_next":"$.links.next"`: {"plan", example + "paged-api.yaml"},
		`"kind":"page"`:              {"preview", example + "feed.yaml", site + "news.xml"},
		`"title":"River Atlas"`:      {"query", example + "jsonl.yaml", "--fixture", site + "publisher/books.jsonl", "--where", `[{"field":"price","op":"gte","value":15}]`, "--select", "title", "--sort", "price", "--desc"},
		`"mean":15.25`:               {"profile", example + "jsonl.yaml", "--fixture", site + "publisher/books.jsonl"},
	}
	for fragment, cmd := range want {
		if result := command(t, 0, cmd...); !strings.Contains(result, fragment) {
			t.Fatal(cmd, result)
		}
	}
	dir := t.TempDir()
	bad := file(t, filepath.Join(dir, "bad.json"), `{"fixtures":[{"body":"<h1>empty</h1>","expect_count":1}]}`)
	for _, cmd := range [][]string{{"verify", example + "catalog.yaml", bad}, {"compare", example + "catalog.yaml", example + "verified.yaml", bad}} {
		if out := command(t, 2, cmd...); !strings.Contains(out, `"passed":false`) {
			t.Fatal(out)
		}
	}
	escaped := file(t, filepath.Join(dir, "escape.json"), `{"fixtures":[{"file":"../outside.html"}]}`)
	for _, cmd := range [][]string{
		{"verify", example + "catalog.yaml", escaped},
		{"query", example + "catalog.yaml", "--state", "unknown", "--fixture", site + "catalog.html"},
		{"query", example + "catalog.yaml", "--fixture", site + "catalog.html", "--where", `{"op":"lt"}`},
		{"preview", example + "catalog.yaml", site + "catalog.html", "--url", "https://else.invalid"},
		{"preview", example + "catalog.yaml", site + "catalog.html", "--limit", "0"},
	} {
		if code, err := Main(context.Background(), cmd, nil, io.Discard, io.Discard, nil); err == nil || code != 1 {
			t.Fatal("accepted invalid command", cmd)
		}
	}
}

func TestDiagnosisCandidateWorksWithNewAndOldMarkup(t *testing.T) {
	ctx := context.Background()
	current := workbench.Fixture{URL: "/books/new", Body: `<article><h2>Atlas</h2><b class="price-current">$18.50</b></article>`}
	previous := workbench.Fixture{URL: "/books/old", Body: `<article><h2>Notes</h2><b class="price">$5</b></article>`}
	args := fixtureArgs{specArgs{exampleSpider}, current}
	input, _ := json.Marshal(args)
	var d diagnosis
	out := invoke(t, "diagnose", string(input), 0)
	if err := json.Unmarshal([]byte(out), &d); err != nil || d.Candidate == "" || d.ProposedStatus != "healthy" {
		t.Fatal(out, err)
	}
	suite := suiteArgs{args.specArgs, workbench.Suite{Fixtures: []workbench.Case{
		{Fixture: current, Expect: []map[string]any{{"price": 18.5}}},
		{Fixture: previous, Expect: []map[string]any{{"price": 5}}},
	}}}
	input, _ = json.Marshal(compareArgs{suite, spiderText(d.Candidate)})
	var c workbench.Comparison
	out = invoke(t, "compare", string(input), 0)
	if err := json.Unmarshal([]byte(out), &c); err != nil || !c.Passed || c.Baseline.Passed || c.Updated != 1 || c.Unchanged != 1 || c.Candidate.Quality.Coverage["price"] != 100 {
		t.Fatal(out, err)
	}
	args.Fixture.Robots = "noindex"
	private, err := diagnoseFixture(ctx, args)
	if err != nil || private.Candidate != "" || len(private.Suggestions) != 0 || private.Status != "review" {
		t.Fatal(private, err)
	}
}

func TestInlineSampleLimitRejectsIncompleteVerification(t *testing.T) {
	spider := spiderText("version: 1\nname: rows\ncontact: test@example.invalid\nseeds: [https://example.invalid]\nfields: {id: {jsonpath: $.id}}")
	body := "id\n" + strings.Repeat("x\n", int(sampleLimits.Rows)+1)
	arguments, _ := json.Marshal(suiteArgs{specArgs{spider}, workbench.Suite{Fixtures: []workbench.Case{{
		Fixture: workbench.Fixture{Body: body, Format: "csv"},
	}}}})
	out := invoke(t, "verify", string(arguments), 1)
	if !strings.Contains(out, "sample work limit") || strings.Contains(out, "passed") {
		t.Fatal(out)
	}
}

func TestBoundCatalogIsProjectedBeforeQueries(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := file(t, filepath.Join(dir, "books.yaml"), exampleSpider)
	s, err := spec.Parse([]byte(exampleSpider))
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "catalog.sqlite")
	db, err := store.Open(ctx, state, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Configure(s)
	if err := db.Start(ctx, s.Hash(), s.EntryPoints(), false); err != nil {
		t.Fatal(err)
	}
	var rows []sdk.Record
	for i, status := range []string{"verified", "unverified", "stale", "verified"} {
		row := sdk.Record{Key: fmt.Sprint(i), URL: s.Seeds[0], Spider: s.Name, Status: status, Scope: "Public", Fields: map[string]any{"title": fmt.Sprintf("Book%d", i), "price": 45}, Provenance: map[string]sdk.Evidence{"price": {Source: "css", Selector: ".price"}, "title": {Source: "css", Selector: "h2"}}}
		if i == 3 {
			row.Scope = "OperatorEntitled"
		}
		row.NoImages = true
		rows = append(rows, row)
	}
	if _, err := db.Commit(ctx, store.Outcome{Task: s.EntryPoints()[0], Status: "done", Records: rows, Listing: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Finalize(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := command(t, 0, "profile", path, "--state", state); !strings.Contains(got, `"records":4`) {
		t.Fatal(got)
	}
	if got := command(t, 0, "query", path, "--state", state, "--sort", "title", "--limit", "1"); !strings.Contains(got, `"has_more":true`) {
		t.Fatal(got)
	}
	for _, args := range [][]string{
		{"--catalog", path}, {"--state", state}, {"--catalog", path, "--state", "postgres://localhost/x"},
		{"--catalog", path, "--state", state, "--fields", "typo"},
		{"--catalog", path, "--state", state, "--fields", ""},
		{"--catalog", path, "--state", state, "--fields", "title,title"},
		{"--catalog", path, "--state", state, "--fields", "title", "--fields", "price"},
	} {
		if _, err := catalogTools(ctx, args); err == nil {
			t.Fatal(args)
		}
	}
	extra, err := catalogTools(ctx, []string{"--catalog", path, "--state", state, "--fields", "title"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"catalog_profile", "catalog_query"} {
		tool := extra.Lookup(name)
		raw, problem := tool.Call(ctx, []byte("{}"))
		if problem != nil || bytes.Contains(raw, []byte("price")) || bytes.Contains(raw, []byte("example.invalid")) {
			t.Fatal(name, string(raw), problem)
		}
		conforms(t, string(raw), tool.OutputSchema)
		if name == "catalog_query" {
			if !bytes.Contains(raw, []byte(`"total":1`)) || !bytes.Contains(raw, []byte("Book0")) || !bytes.Contains(raw, []byte(`"no_images":true`)) {
				t.Fatal(string(raw))
			}
			schema, _ := json.Marshal(tool.OutputSchema)
			for _, metadata := range []string{`"url"`, `"egress"`, `"spider"`, `"body_hash"`} {
				if bytes.Contains(raw, []byte(metadata)) || bytes.Contains(schema, []byte(metadata)) {
					t.Fatal("unexpected metadata", metadata)
				}
			}
		}
	}
	q := extra.Lookup("catalog_query")
	for _, args := range []string{`{"sort":"price"}`, `{"select":["price"]}`, `{"where":[{"field":"price","op":"eq","value":45}]}`, `{"state":"another.sqlite"}`} {
		if _, p := q.Call(ctx, []byte(args)); p == nil {
			t.Fatal("accepted", args)
		}
	}
	if _, err := db.Commit(ctx, store.Outcome{Task: s.EntryPoints()[0], Status: "withdrawn", Withdraw: true}); err != nil {
		t.Fatal(err)
	}
	if raw, p := q.Call(ctx, []byte("{}")); p != nil || !bytes.Contains(raw, []byte(`"total":0`)) {
		t.Fatal("withdrawn rows exposed", string(raw), p)
	}
	if err := db.Start(ctx, "different", s.EntryPoints(), true); err != nil {
		t.Fatal(err)
	}
	if _, p := q.Call(ctx, []byte("{}")); p == nil || p.Code != "catalog_unavailable" {
		t.Fatal("accepted changed spec", p)
	}
}
