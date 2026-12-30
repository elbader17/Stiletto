package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"stiletto/pkg/sdk"
)

const brainSite = "https://store.example.org/"
const sampleHTML = `<html><body><h1>Home</h1><main>
<div class="tile"><b class="name">Blue armchair</b><span class="amount">$450</span><img src="/assets/img.jpg"></div>
<div class="tile"><b class="name">Table</b><span class="amount">$600</span><img src="/table.jpg"></div>
</main><script>fetch('private')</script></body></html>`

func brainRun(t *testing.T, b *brain, j job, r sdk.Response) runLog {
	t.Helper()
	j.URL = brainSite + "list?key=hidden"
	j.Pages = 1
	j.SameOriginOnly = true
	return simulateWithBrain(t, j, map[string]sdk.Response{
		brainSite + "robots.txt": plainRules("User-agent: *\nAllow: /"),
		j.URL:                    r,
	}, b)
}

func TestBrainHTMLRepairAndMemory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "memory")
	calls := 0
	b := &brain{memory: loadPlans(file)}
	b.codex = func(_ context.Context, input []byte, limit int) (modelReply, error) {
		calls++
		for _, v := range []string{"Table", "Armchair", "$450", "/assets/", "store.example", "private", "hidden", "<html>"} {
			if bytes.Contains(input, []byte(v)) {
				t.Fatalf("unexpected page content %q in %s", v, input)
			}
		}
		var in struct {
			Groups     []columnGroup
			Correction any
		}
		if json.Unmarshal(input, &in) != nil || len(in.Groups) != 1 || limit != 1024 {
			t.Fatalf("bad schema %s", input)
		}
		if calls == 1 {
			return modelReply{Plan: extractionPlan{Group: 12}}, nil
		}
		if in.Correction == nil {
			t.Fatal("no correction")
		}
		cols := in.Groups[0].Columns
		if in.Groups[0].Types[slices.Index(cols, "span.amount")] != "currency" {
			t.Fatal(in.Groups[0].Types)
		}
		return modelReply{Plan: extractionPlan{Where: -1, Fields: []columnRule{
			{slices.Index(cols, "b.name"), "title", true}, {slices.Index(cols, "span.amount"), "price", true}, {slices.Index(cols, "img @src"), "image_url", true},
		}}}, nil
	}
	j := job{Mode: "auto", Brain: "codex"}
	r := brainRun(t, b, j, response("text/html", sampleHTML))
	if r.err != nil || calls != 2 || len(r.rows) != 2 || r.rows[0]["title"] != "Blue armchair" || r.rows[0]["image_url"] != brainSite+"assets/img.jpg" {
		t.Fatalf("calls=%d %+v", calls, r)
	}
	data, err := os.ReadFile(file)
	if err != nil || bytes.Contains(data, []byte("Armchair")) || bytes.Contains(data, []byte("example.org")) {
		t.Fatalf("memory: %v %s", err, data)
	}
	b.memory = loadPlans(file)
	r = brainRun(t, b, j, response("text/html", strings.Replace(sampleHTML, "$450", "$980", 1)))
	if calls != 2 || len(r.rows) != 2 || r.rows[0]["price"] != "$980" || r.plan["label"] != "Byte’s memory" {
		t.Fatalf("not fresh: %+v", r)
	}
}

func TestBrainFilter(t *testing.T) {
	if !matchesWords("Café", "cafes") || matchesWords("Cafeteria", "cafes") {
		t.Fatal("expected a case- and accent-insensitive match on whole words")
	}
	b := &brain{}
	calls := 0
	b.codex = func(_ context.Context, data []byte, _ int) (modelReply, error) {
		calls++
		if bytes.Contains(data, []byte("api_token")) {
			t.Fatal("token field in prompt")
		}
		return modelReply{Plan: extractionPlan{Where: 1, Contains: "armchairs", Fields: []columnRule{{1, "title", true}, {0, "price", true}}}}, nil
	}
	j := job{Mode: "auto", Brain: "codex", Goal: "only armchairs with a price"}
	for _, ct := range []string{"text/csv", "application/json"} {
		body := "amount,product,api_token\n20,Armchair,hidden\n20,Armchair,hidden\n50,Table,hidden\n"
		if ct == "application/json" {
			body = `[{"amount":20,"product":"Armchair"},{"amount":20,"product":"Armchair"},{"amount":50,"product":"Table"}]`
		}
		r := brainRun(t, b, j, response(ct, body))
		if r.err != nil || len(r.rows) != 1 || r.rows[0]["title"] != "Armchair" || len(r.rows[0]) != 2 {
			t.Fatalf("%+v", r)
		}
		r = brainRun(t, b, j, response(ct, strings.ReplaceAll(body, "Armchair", "Bed")))
		if r.err != nil || len(r.rows) != 0 || len(r.requests) != 2 {
			t.Fatalf("empty filter broadened: %+v", r)
		}
	}
	if len(b.memory.plans) != 0 || calls != 4 {
		t.Fatalf("filter retained: %v, calls %d", b.memory.plans, calls)
	}
}

func TestBrainLimitsAndLocalFallback(t *testing.T) {
	j := job{Mode: "auto", Brain: "codex", Goal: "name only", Calls: 1}
	b := &brain{api: func(context.Context, []byte, int) (modelReply, error) {
		t.Fatal("unexpected paid API request")
		return modelReply{}, nil
	}}
	calls := 0
	b.codex = func(context.Context, []byte, int) (modelReply, error) { calls++; return modelReply{}, errPlan }
	doc := response("application/json", `[{"title":"Table","price":150}]`)
	if r := brainRun(t, b, j, doc); calls != 1 || len(r.rows) != 1 || r.rows[0]["price"] == nil {
		t.Fatal(calls, r)
	}
	b.codex = func(context.Context, []byte, int) (modelReply, error) { calls++; return modelReply{}, errQuota }
	j.Calls = 2
	if r := brainRun(t, b, j, doc); calls != 2 || len(r.rows) != 1 {
		t.Fatal(calls, r)
	}
	b.codex = func(context.Context, []byte, int) (modelReply, error) {
		t.Fatal("unexpected model call")
		return modelReply{}, nil
	}
	brainRun(t, b, j, sdk.Response{Status: 403, Body: []byte(sampleHTML)})
	brainRun(t, b, j, response("text/html", `<meta name="robots" content="noindex">`+sampleHTML))
	j.Brain = "off"
	brainRun(t, b, j, doc)
	j.Brain, j.Mode, j.Selector = "codex", "css", ".name"
	brainRun(t, b, j, response("text/html", sampleHTML))
	j.Mode, j.Goal = "auto", ""
	brainRun(t, b, j, response("text/html", `<article><h2>Lamp</h2><span class="price">$5</span></article><article><h2>Shovel</h2><span class="price">$7</span></article>`))
	brainRun(t, b, j, doc)
}

func TestBrainRejectsUnknownValues(t *testing.T) {
	row := record()
	row.URL = brainSite
	field(row, "name", "Table", "css", ".name")
	g := existingGroup([]sdk.Record{row})
	for _, rule := range []columnRule{{-1, "name", false}, {1, "name", true}, {0, "image_url", true}, {0, "<script>", true}, {0, "cookie", true}} {
		p := extractionPlan{Where: -1, Fields: []columnRule{rule}}
		if _, why := p.apply(g, ""); why == "" {
			t.Fatal(rule)
		}
	}
	p := extractionPlan{Where: 0, Contains: "table", Fields: []columnRule{{0, "title", true}}}
	if _, why := p.apply(g, "chairs only"); why == "" {
		t.Fatal("invented filter")
	}
	if rows, why := p.apply(g, "table only"); why != "" || len(rows) != 1 || rows[0].Provenance["title"].Selector != ".name" {
		t.Fatal(rows, why)
	}
	for _, s := range []string{`{}`, `{"group":0,"where":-1,"contains":"","fields":[{}]}`, `{"group":0,"where":-1,"fields":[],"contains":"","url":"http://x"}`} {
		if _, err := parseReply(s, 0); !errors.Is(err, errPlan) {
			t.Fatal(s, err)
		}
	}
}

type brainTransport func(*http.Request) (*http.Response, error)

func (f brainTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
func TestBrainResponsesAPI(t *testing.T) {
	for _, status := range []int{200, 401, 429} {
		client := &http.Client{Transport: brainTransport(func(req *http.Request) (*http.Response, error) {
			var body struct {
				Model, Input string
				Store        *bool
				Max          int `json:"max_output_tokens"`
				Text         struct {
					Format struct {
						Strict bool
						Type   string
					}
				}
			}
			if req.URL.String() != "https://api.openai.com/v1/responses" || req.Header.Get("Authorization") != "Bearer mock" || json.NewDecoder(req.Body).Decode(&body) != nil || body.Model != "gpt-5-mini" || body.Input != "example" || body.Store == nil || *body.Store || body.Max != 512 || !body.Text.Format.Strict || body.Text.Format.Type != "json_schema" {
				t.Fatal("bad API request", body)
			}
			reply := `{"status":"completed","usage":{"total_tokens":174},"output":[{"content":[{"type":"output_text","text":"{\"group\":0,\"fields\":[{\"column\":0,\"name\":\"price\",\"required\":true}],\"where\":-1,\"contains\":\"\"}"}]}]}`
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(reply))}, nil
		})}
		r, err := apiProvider("mock", "gpt-5-mini", client)(context.Background(), []byte("example"), 512)
		if status == 200 && (err != nil || r.Tokens != 174 || len(r.Plan.Fields) != 1) || status == 401 && err == nil || status == 429 && !errors.Is(err, errQuota) {
			t.Fatal(status, r, err)
		}
	}
}
