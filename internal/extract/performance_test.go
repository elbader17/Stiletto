package extract

import (
	"fmt"
	"strings"
	"testing"

	"stiletto/internal/spec"
)

func catalogFixture(kind string, count int) (spec.Spec, []byte, string) {
	s := spec.Spec{Name: "catalog", Limits: spec.Limits{Workers: 4}, Key: []string{"id"}, Fields: map[string]spec.Field{
		"id":    {JSONPath: "$.id", Type: "int", Required: true},
		"name":  {JSONPath: "$.name", Required: true},
		"price": {JSONPath: "$.price", Type: "number"},
	}}
	var data strings.Builder
	switch kind {
	case "jsonl":
		for i := 0; i < count; i++ {
			fmt.Fprintf(&data, "{\"id\":%d,\"name\":\"Harbor Atlas\",\"price\":12.5}\n", i)
		}
		return s, []byte(data.String()), "application/x-ndjson"
	case "json":
		s.JSONItems = "$[*]"
		data.WriteByte('[')
		for i := 0; i < count; i++ {
			if i > 0 {
				data.WriteByte(',')
			}
			fmt.Fprintf(&data, `{"id":%d,"name":"Harbor Atlas","price":12.5}`, i)
		}
		data.WriteByte(']')
		return s, []byte(data.String()), "application/json"
	case "csv":
		data.WriteString("id,name,price\n")
		for i := 0; i < count; i++ {
			fmt.Fprintf(&data, "%d,Harbor Atlas,12.5\n", i)
		}
		return s, []byte(data.String()), "text/csv"
	default:
		s.Items = "article"
		s.Fields = map[string]spec.Field{
			"id":    {CSS: "article", Attr: "id", Type: "int", Required: true},
			"name":  {CSS: "b", Required: true},
			"price": {CSS: "span", Type: "number"},
		}
		if kind == "regex" {
			s.Fields["price"] = spec.Field{Regex: `([0-9.]+)`, Type: "number"}
		}
		for i := 0; i < count; i++ {
			fmt.Fprintf(&data, `<article id="%d"><b>Harbor Atlas</b><span>12.5</span></article>`, i)
		}
		return s, []byte(data.String()), "text/html"
	}
}

func BenchmarkCatalog(b *testing.B) {
	for _, kind := range []string{"html", "regex", "json", "jsonl", "csv"} {
		s, body, media := catalogFixture(kind, 1024)
		for _, workers := range []int{1, 4} {
			b.Run(fmt.Sprintf("%s/workers=%d", kind, workers), func(b *testing.B) {
				s.Limits.Workers = workers
				x, err := Compile(s)
				if err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					got, err := x.Extract("https://example.invalid/", body, media, "")
					if err != nil || len(got.Records) != 1024 {
						b.Fatalf("rows=%d err=%v", len(got.Records), err)
					}
				}
			})
		}
	}
}
