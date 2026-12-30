package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"stiletto/internal/document"
	"stiletto/internal/spec"
)

func TestDiscoverStructuredData(t *testing.T) {
	for _, tc := range []struct{ format, body, key, price string }{
		{"jsonl", contents(t, "../../testdata/site/publisher/books.jsonl"), "isbn", "number"},
		{"csv", contents(t, "../../testdata/site/publisher/catalog.csv"), "sku", ""},
		{"json", `{"items":[{"id":9007199254740993,"price":18,"new":false},{"id":9007199254740992,"price":9.5,"other":2}]}`, "id", "number"},
		{"json", `[{"id":"001","price":0},{"id":"001","price":"unknown"}]`, "", ""},
		{"json", `[{"ID":"001","price":0},{"price":1}]`, "", "number"},
		{"json", `[{"id":"001"}]`, "", ""},
		{"jsonl", strings.Repeat("\n", 102) + "{\"id\":1,\"price\":10}\n{\"id\":2,\"price\":20}\n", "id", "number"},
	} {
		t.Run(tc.format+tc.key, func(t *testing.T) {
			result, err := inferFixture(context.Background(), discoveryArgs{
				URL: "https://example.invalid/books", Format: tc.format, Body: tc.body,
			})
			if err != nil {
				t.Fatal(err)
			}
			s, x, err := spiderText(result.Spec).compile()
			if err != nil || strings.Join(s.Key, ",") != tc.key || s.Fields["price"].Type != tc.price {
				t.Fatal(result, err)
			}
			rows, err := x.Extract(s.Seeds[0], []byte(tc.body), document.Media(tc.format), "")
			if err != nil || len(rows.Records) != result.SampleRecords {
				t.Fatal(rows, err)
			}
			if tc.format == "json" && tc.key == "id" && (s.Fields["new"].Type != "bool" || s.Fields["other"].Type != "number" ||
				rows.Records[0].Fields["id"] != "9007199254740993" || rows.Records[0].Key == rows.Records[1].Key) {
				t.Fatal(result, rows)
			}
		})
	}
}

func TestDiscoverPublishedLinks(t *testing.T) {
	const seed = "https://example.invalid/data/first.json"
	for _, tc := range []struct{ link, robots, path string }{
		{`"links":{"next":"second.json"}`, "", "$.links.next"},
		{`"next":{"href":"?page=2"}`, "", "$.next.href"},
		{`"next":"/data/second"`, "", "$.next"},
		{`"next":"/data/second"`, "nofollow", ""},
		{`"next":"https://other.invalid/data"`, "", ""},
		{`"next":"/unrelated"`, "", ""},
		{`"next":"opaque-cursor"`, "", ""},
		{`"next":2`, "", ""},
		{`"next":null`, "", ""},
	} {
		s, err := discoverySpec(seed, "operator@example.invalid")
		if err != nil {
			t.Fatal(err)
		}
		s.Scope = map[string][]string{"https://example.invalid": {"/data"}}
		body := `{"books":[{"id":1},{"id":2}],` + tc.link + `}`
		refs, n, err := draft(context.Background(), &s, []byte(body), "application/json", tc.robots, nil)
		if err != nil || n != 2 || s.JSONNext != tc.path || !slices.Equal(s.Key, []string{"id"}) || (len(refs) == 2) != (tc.path != "") {
			t.Fatal(tc, n, refs, s, err)
		}
	}
	for _, base := range []string{"https://other.invalid/", "/elsewhere/"} {
		s := spec.Spec{Seeds: []string{seed}, Scope: map[string][]string{"https://example.invalid": {"/data"}}}
		doc := `<base href="` + base + `"><h1>Books</h1><a rel="next" href="more">More</a>`
		if err := Infer(&s, []byte(doc), "text/html", ""); err != nil || s.Follow != "" {
			t.Fatal(base, s.Follow, err)
		}
	}
}
