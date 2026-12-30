package extract

import (
	"strings"
	"testing"

	"stiletto/internal/spec"
)

func TestJSONLines(t *testing.T) {
	const base = "https://example.invalid/pub/books"
	s := spec.Spec{Fields: map[string]spec.Field{
		"id": {JSONPath: "$.id", Required: true}, "photo": {JSONPath: "$.photo", Type: "url"},
	}}
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	input := []byte("\n{\"id\":9007199254740993,\"photo\":\"a.png\"}\r\n \t\n{\"id\":\"" + strings.Repeat("b", 90_000) + "\"}")
	for _, media := range []string{"application/jsonl", "application/x-ndjson; charset=utf-8", "application/ndjson"} {
		r, err := x.Extract(base, input, media, "noarchive,noimageindex")
		if err != nil || !r.NoArchive || !r.NoImages || len(r.Records) != 2 || r.Records[0].Fields["id"] != "9007199254740993" || r.Records[0].Fields["photo"] != "https://example.invalid/pub/a.png" {
			t.Fatal(media, err, len(r.Records))
		}
	}
	for _, bad := range []string{"null", "[]", "{}", "true", "{\"id\":1}{}", "{", "{\"id\":\"\xff\"}", `{"id":1,"id":2}`} {
		got, err := x.Extract(base, []byte("{\"id\":1}\n\n"+bad), "application/jsonl", "")
		if err == nil || !strings.Contains(err.Error(), "line 3") || len(got.Records) != 1 {
			t.Fatalf("%q, error %v, records %d", bad, err, len(got.Records))
		}
	}
	if r, err := x.Extract(base, input, "application/jsonl", "noindex"); err != nil || len(r.Records) != 0 || !r.Withdrawn || !r.NoArchive {
		t.Fatal("withdrawal", err)
	}
}

func TestJSONNext(t *testing.T) {
	const base = "https://example.invalid/api?page=1"
	s := spec.Spec{JSONNext: "$.links.next", JSONItems: "$.books[*]", Fields: map[string]spec.Field{"name": {JSONPath: "$.name"}}}
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"books":[{"name":"Atlas"}],"links":{"next":"?page=2#fragment"}}`)
	r, err := x.Extract(base, data, "application/vnd.api+json", "")
	if err != nil || len(r.Records) != 1 || len(r.Links) != 1 || r.Links[0] != "https://example.invalid/api?page=2" {
		t.Fatal(r, err)
	}
	for _, rule := range []string{"nofollow", "none"} {
		if r, err := x.Extract(base, data, "application/json", rule); err != nil || len(r.Links) != 0 {
			t.Fatal(rule, r, err)
		}
	}
	if r, err := x.Extract(base, data, "application/json", "noindex"); err != nil || !r.Withdrawn || !r.NoArchive || len(r.Records) != 0 || len(r.Links) != 1 {
		t.Fatal("noindex permits following a public link", r, err)
	}
	for _, body := range []string{`{"links":{"next":false}}`, `{`} {
		if r, err := x.Extract(base, []byte(body), "application/json", "noindex"); err != nil || !r.Withdrawn || !r.NoArchive || len(r.Records)+len(r.Links) != 0 {
			t.Fatal("bad page must honor withdrawal", r, err)
		}
	}
	for _, value := range []string{"null", `""`, `"   "`, `"#self"`} {
		if r, err := x.Extract(base, []byte(`{"links":{"next":`+value+"}}"), "application/json", ""); err != nil || len(r.Links) != 0 {
			t.Fatal(value, r, err)
		}
	}
	for _, value := range []string{"1", "false", `"/%2f"`, `"file:///tmp"`, `["a","b"]`} {
		if _, err := x.Extract(base, []byte(`{"links":{"next":`+value+"}}"), "application/json", ""); err == nil {
			t.Fatal("accepted", value)
		}
	}
	s.JSONNext = "$.next[*]"
	x, err = Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.Extract(base, []byte(`{"next":["a","b"]}`), "application/json", ""); err == nil {
		t.Fatal("accepted ambiguous pagination")
	}
	s.JSONNext = "$["
	if _, err := Compile(s); err == nil {
		t.Fatal("accepted bad selector")
	}
}
