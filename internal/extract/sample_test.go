package extract

import (
	"context"
	"errors"
	"strings"
	"testing"

	"stiletto/internal/spec"
)

func TestSampleLimitsTravelWithRequest(t *testing.T) {
	const url = "https://example.invalid/books"
	s := spec.Spec{
		Items: "article", Follow: "a",
		Fields: map[string]spec.Field{"id": {JSONPath: "$.id"}, "title": {CSS: "h1"}},
		Limits: spec.Limits{Workers: 4},
	}
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	limits := SampleLimits{Rows: 3, Fields: 12, Bytes: 1000}
	request := limits.Apply(ctx)
	jsonl := []byte("{\"id\":1}\n{\"id\":2}\n")
	if _, err := x.ExtractContext(request, url, jsonl, "application/jsonl", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := x.ExtractContext(request, url, jsonl, "application/jsonl", ""); !errors.Is(err, ErrSampleLimit) {
		t.Fatal("limits reset between calls", err)
	}
	csv := []byte("id\n1\n2\n")
	onlyThree := limits
	onlyThree.Fields = 3
	if _, err := x.ExtractContext(onlyThree.Apply(ctx), url, csv, "text/csv", ""); !errors.Is(err, ErrSampleLimit) {
		t.Fatal("field budget ignored", err)
	}

	for _, body := range []string{
		"<article><h1>" + strings.Repeat("e", 1000) + "</h1></article>",
		strings.Repeat(`<a href="long-link">more</a>`, 50),
		strings.Repeat(`<article><h1>Atlas</h1></article>`, 260),
	} {
		if _, err := x.ExtractContext(limits.Apply(ctx), url, []byte(body), "text/html", ""); !errors.Is(err, ErrSampleLimit) {
			t.Fatal("work limit ignored", err)
		}
		if _, err := x.ExtractContext(ctx, url, []byte(body), "text/html", ""); err != nil {
			t.Fatal("ordinary extraction inherited limit", err)
		}
	}
	feed := []byte("<feed>" + strings.Repeat(`<entry><link href="long-link"/></entry>`, 50) + "</feed>")
	if _, err := SourcesContext(limits.Apply(ctx), "feed", url, feed); !errors.Is(err, ErrSampleLimit) {
		t.Fatal("feed ignored limit", err)
	}
	if links, err := Sources("feed", url, feed); err != nil || len(links) != 50 {
		t.Fatal("ordinary feed inherited limit", err)
	}
}
