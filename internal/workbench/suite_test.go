package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

const spider = `version: 1
name: catalog
contact: operator@example.invalid
seeds: [https://example.invalid/shop/z]
scope: {"https://example.invalid": ["/shop"]}
items: article
follow: 'a[href]'
fields:
  sku: {css: h2, attr: id, required: true}
  title: {css: h2, required: true}
  price: {css: b, type: number}
key: [sku]
limits: {delay: 100ms, depth: 1}
`
const book = `<article><h2 id="1">Atlas</h2><b>12.50</b></article>`
const note = `<article><h2 id="2">Notes</h2><b>9</b></article>`

func config(t *testing.T, extra string) spec.Spec {
	t.Helper()
	s, err := spec.Parse([]byte(spider + extra))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPlanAndScope(t *testing.T) {
	const origin = "https://example.invalid"
	t.Setenv("PRIVATE_TOKEN", "very-secret")
	s := config(t, `hosts:
  https://example.invalid: {delay: 2s, path_delays: {/shop/books: 20s}}
egress:
  https://example.invalid: {id: local, provider: example, proxy_env: PROXY, requests: 12}
api_access:
  https://example.invalid/shop/z: {bearer_env: PRIVATE_TOKEN, entitlement: reviewed}
`)
	p := Describe(s)
	raw, _ := json.Marshal(p)
	if strings.Contains(string(raw), "very-secret") || strings.Contains(string(raw), "operator@example") || p.ParallelOrigins != 1 || len(p.Origins) != 1 ||
		p.Origins[0].MinDelay != "2s" || p.Origins[0].PathDelays["/shop/books"] != "20s" || p.Origins[0].RequestBudget != 12 ||
		!slices.Equal(p.RequiredEnv, []string{"PRIVATE_TOKEN", "PROXY"}) || !slices.Equal(p.RequiredFields, []string{"sku", "title"}) {
		t.Fatal(string(raw))
	}
	refs := []string{"book?z=1&a=2#frag", "../shopper", "private", "//else.invalid/shop", "mailto:foo@example.invalid", "/shop/%2F"}
	got, err := CheckURLs(s, "", refs, map[string]string{origin: "User-agent: *\nDisallow: /shop/private\n"})
	if err != nil || got[0].Robots != "allowed" || got[0].URL != origin+"/shop/book?a=2&z=1" || got[1].InScope ||
		!got[2].InScope || got[2].Robots != "disallowed" || got[3].Reason != "outside_scope" || got[4].Reason != "invalid_url" || got[5].Reason != "invalid_url" {
		t.Fatal(got, err)
	}
	got, err = CheckURLs(s, "", refs, nil)
	if err != nil || got[0].Robots != "unchecked" {
		t.Fatal(got, err)
	}
	if _, err := CheckURLs(s, "", refs, map[string]string{"https://other.invalid": "User-agent: *"}); err == nil {
		t.Fatal("policy for unrelated origin")
	}
}

func TestPreviewEvidenceAndBoundaries(t *testing.T) {
	s := config(t, "")
	x, err := extract.Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	f := Fixture{Body: book + note + `<a href="next"></a><a href="next#same"></a><a href="/outside"></a><a rel="nofollow" href="never"></a>`}
	p, err := Inspect(ctx, s, x, f, 0, 1)
	if err != nil || !p.HasMore || p.RecordCount != 2 || len(p.Records) != 1 || p.EligibleLinks != 1 || len(p.Links) != 3 || p.Links[1].Decision != "duplicate" ||
		p.Links[2].Decision != "outside_scope" || p.Coverage["price"] != 100 || p.Records[0].Provenance["sku"].Attr != "id" {
		t.Fatal(p, err)
	}
	f.Depth = 1
	p, err = Inspect(ctx, s, x, f, 1, 1)
	if err != nil || p.HasMore || p.Records[0].Fields["sku"] != "2" || p.EligibleLinks != 0 || p.Links[0].Decision != "depth_limit" {
		t.Fatal(p, err)
	}
	f.Robots = "none"
	p, err = Inspect(ctx, s, x, f, 0, 0)
	if err != nil || !p.NoArchive || !p.Withdrawn || len(p.Records)+len(p.Links) > 0 {
		t.Fatal(p, err)
	}
	f = Fixture{Format: "feed", Body: `<feed><entry><link href="entry"/></entry><link rel="next" href="page2"/></feed>`}
	p, err = Inspect(ctx, s, x, f, 0, 0)
	if err != nil || p.EligibleLinks != 2 || p.Links[1].Kind != "feed" || p.RecordCount != 0 {
		t.Fatal(p, err)
	}
	f = Fixture{Format: "sitemap", Body: `<urlset><url><loc>https://example.invalid/shop/books</loc></url></urlset>`}
	p, err = Inspect(ctx, s, x, f, 0, 0)
	if err != nil || p.EligibleLinks != 1 {
		t.Fatal(p, err)
	}
	for _, bad := range []Fixture{{URL: "/other"}, {Depth: 2}, {Format: "unknown"}, {Body: strings.Repeat("x", int(s.Limits.Bytes)+1)}} {
		if _, err := Inspect(ctx, s, x, bad, 0, 0); err == nil {
			t.Fatal("invalid sample accepted")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Inspect(cancelled, s, x, f, 0, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestSyntheticAPIFixtureUsesEndpointRestrictions(t *testing.T) {
	s, err := spec.Parse([]byte(`version: 1
name: synthetic
contact: test@example.invalid
seeds: [https://example.invalid/data]
api_access:
  https://example.invalid/data: {bearer_env: NEVER_USED, entitlement: synthetic}
json_next: $.next
fields: {name: {jsonpath: $.name}}
`))
	if err != nil {
		t.Fatal(err)
	}
	x, err := extract.Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	checks, err := CheckURLs(s, "", []string{"/data", "/data?page=2"}, nil)
	if err != nil || !checks[0].RequiresEntitlement || checks[1].RequiresEntitlement {
		t.Fatal(checks, err)
	}
	f := Fixture{Body: `{"name":"synthetic","next":"/data?page=2"}`}
	p, err := Inspect(context.Background(), s, x, f, 0, 1)
	if err != nil || !p.ExtractionOK || p.LinkCount != 0 || !p.NoArchive || !p.NoImages || len(p.Records) != 1 || p.Records[0].Scope != "OperatorEntitled" {
		t.Fatal(p, err)
	}
	f.Format = "jsonl"
	if _, err := Inspect(context.Background(), s, x, f, 0, 1); err == nil {
		t.Fatal("accepted a JSON Lines fixture for a JSON-only API")
	}
}

func TestVerifyReconcilesInSourceOrder(t *testing.T) {
	s := config(t, "quality: {min_records: 2, required_coverage: {price: 100}, max_drop_percent: 50}")
	suite := Suite{Previous: 4, Fixtures: []Case{
		{Fixture: Fixture{URL: "a", Body: `<article><h2 id="1">Other</h2></article>` + note}},
		{Fixture: Fixture{URL: "b", Body: book}},
		{Fixture: Fixture{Body: book}, Expect: []map[string]any{{"price": json.Number("12.50")}}},
	}}
	ctx := context.Background()
	r, rows, err := evaluate(ctx, s, suite)
	if err != nil || !r.Passed || r.Quality.Records != 2 || r.Quality.Duplicates != 1 || r.Quality.Conflicts != 1 || r.Quality.Coverage["price"] != 100 || !strings.HasSuffix(r.Pages[0].URL, "/a") {
		t.Fatal(r, err)
	}
	for _, row := range rows {
		if row.Fields["sku"] == "1" && row.URL != s.Seeds[0] {
			t.Fatal("wrong winner", row)
		}
	}
	s.Quality.UniqueKeys = true
	suite.Previous = 5
	r, err = Verify(ctx, s, suite)
	if err != nil || r.Passed || !r.Quality.Quarantined || len(r.Quality.Issues) != 2 {
		t.Fatal(r, err)
	}
}

func TestVerifyFailsClosed(t *testing.T) {
	s := config(t, "")
	ctx := context.Background()
	for _, c := range []Case{
		{Fixture: Fixture{Body: book + book}},
		{Fixture: Fixture{Body: book + `<article><h2>Missing identity</h2></article>`}},
		{Fixture: Fixture{Body: book, Robots: "noindex"}},
		{Fixture: Fixture{Body: "<p>Empty</p>"}},
	} {
		r, err := Verify(ctx, s, Suite{Fixtures: []Case{c}})
		if err != nil || r.Passed || len(r.Pages[0].Issues) == 0 || r.Quality.Records != 0 {
			t.Fatal(c, r, err)
		}
	}
	c := Case{Fixture: Fixture{Body: book}, Expect: []map[string]any{{"sku": "2"}}}
	r, err := Verify(ctx, s, Suite{Fixtures: []Case{c}})
	if err != nil || r.Passed || !strings.Contains(r.Pages[0].Issues[0], "row 1 field sku") {
		t.Fatal(r, err)
	}
	c.Expect = nil
	if _, err := Verify(ctx, s, Suite{Fixtures: []Case{c, c}}); err == nil {
		t.Fatal("duplicate source accepted")
	}
}

func TestCompareUsesIdentitiesAndIgnoresProvenance(t *testing.T) {
	s := config(t, "")
	ctx := context.Background()
	candidate := s
	candidate.Fields = maps.Clone(s.Fields)
	candidate.Fields["price"] = spec.Field{XPath: ".//b", Type: "number"}
	suite := Suite{Fixtures: []Case{{Fixture: Fixture{Body: book + note}}}}
	r, err := Compare(ctx, s, candidate, suite)
	if err != nil || !r.Passed || !r.Comparable || r.Unchanged != 2 || len(r.Examples) > 0 {
		t.Fatal(r, err)
	}
	candidate.Fields["price"] = spec.Field{CSS: ".not-found"}
	r, err = Compare(ctx, s, candidate, suite)
	if err != nil || r.Passed || !r.Comparable || r.Updated != 2 || len(r.Regressions) != 1 || !slices.Equal(r.Examples[0].Fields, []string{"price"}) {
		t.Fatal(r, err)
	}
	candidate.Fields["price"] = s.Fields["price"]
	candidate.Items = `article:first-child`
	r, err = Compare(ctx, s, candidate, suite)
	if err != nil || r.Passed || !r.Comparable || r.Removed != 1 || r.Unchanged != 1 {
		t.Fatal(r, err)
	}
	for _, change := range []func(*spec.Spec){
		func(c *spec.Spec) { c.Items = "aside" },
		func(c *spec.Spec) { c.Key = []string{"title"} },
		func(c *spec.Spec) { c.Fields["title"] = spec.Field{CSS: "aside", Required: true} },
	} {
		candidate = s
		candidate.Fields = maps.Clone(s.Fields)
		change(&candidate)
		r, err = Compare(ctx, s, candidate, suite)
		if err != nil || r.Comparable || r.Removed != 0 || r.Passed {
			t.Fatal(r, err)
		}
	}
}

func TestCompareExplainsFailedAssertionsAndRepairs(t *testing.T) {
	s := config(t, "")
	candidate := s
	candidate.Fields = maps.Clone(s.Fields)
	candidate.Fields["price"] = spec.Field{CSS: "b"}
	suite := Suite{Fixtures: []Case{{
		Fixture: Fixture{Body: book},
		Expect:  []map[string]any{{"price": json.Number("12.50")}},
	}}}
	ctx := context.Background()
	r, err := Compare(ctx, s, candidate, suite)
	if err != nil || r.Passed || !r.Comparable || !r.Baseline.Passed || r.Candidate.Passed ||
		!r.Candidate.Pages[0].ExtractionOK || r.Updated != 1 || len(r.Examples) != 1 || !slices.Equal(r.Examples[0].Fields, []string{"price"}) {
		t.Fatal(r, err)
	}
	r, err = Compare(ctx, candidate, s, suite)
	if err != nil || !r.Passed || !r.Comparable || r.Baseline.Passed || !r.Candidate.Passed || r.Updated != 1 {
		t.Fatal(r, err)
	}
}

func TestVerifyPaginationBeyondPreview(t *testing.T) {
	s := config(t, "")
	body := book + strings.Repeat(`<a href="/outside">Ignore</a>`, MaxLinks) +
		`<a href="next?b=2&amp;a=1">Next</a><a href="next?a=1&amp;b=2#same">Duplicate</a>`
	c := Case{Fixture: Fixture{Body: body}, ExpectLinks: []string{"next?a=1&b=2"}}
	suite := Suite{Fixtures: []Case{c}}
	ctx := context.Background()
	candidate := s
	candidate.Follow = ""
	report, err := Compare(ctx, s, candidate, suite)
	if err != nil || !report.Baseline.Passed || !report.Comparable || report.Unchanged != 1 || report.Passed ||
		report.Candidate.Passed || !strings.Contains(report.Candidate.Pages[0].Issues[0], "eligible links") {
		t.Fatal(report, err)
	}
	if c.ExpectLinks[0] != "next?a=1&b=2" {
		t.Fatal("mutated caller expectations")
	}
	candidate = s
	candidate.Items = "aside"
	report, err = Compare(ctx, s, candidate, suite)
	if err != nil || report.Comparable || report.Passed || report.Removed != 0 || report.Candidate.Pages[0].EligibleLinks != 1 {
		t.Fatal("a next link cannot confirm a deletion", report, err)
	}
	for _, want := range [][]string{{}, {"wrong"}} {
		c.ExpectLinks = want
		if r, err := Verify(ctx, s, Suite{Fixtures: []Case{c}}); err != nil || r.Passed {
			t.Fatal(want, r, err)
		}
	}
	for _, bad := range [][]string{{""}, {"file:///path"}, {"next", "/shop/next#fragment"}, make([]string, MaxLinks+1)} {
		c.ExpectLinks = bad
		if _, err := Verify(ctx, s, Suite{Fixtures: []Case{c}}); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}
