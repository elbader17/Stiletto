package extract

import (
	"os"
	"stiletto/internal/spec"
	"testing"
)

func TestReferenceSpiders(t *testing.T) {
	for _, tt := range []struct {
		spider, page, media, field string
		value                      any
		count                      int
	}{{"catalog", "catalog.html", "text/html", "price", 12.5, 1}, {"api", "observations.json", "application/json", "station", "North", 2}, {"feed", "news.html", "text/html", "date", "2026-06-21", 1}} {
		data, e := os.ReadFile("../../examples/" + tt.spider + ".yaml")
		if e != nil {
			t.Fatal(e)
		}
		s, e := spec.Parse(data)
		if e != nil {
			t.Fatal(e)
		}
		x, e := Compile(s)
		if e != nil {
			t.Fatal(e)
		}
		b, e := os.ReadFile("../../testdata/site/" + tt.page)
		if e != nil {
			t.Fatal(e)
		}
		got, e := x.Extract("http://127.0.0.1:8080/"+tt.page, b, tt.media, "")
		if e != nil || len(got.Records) != tt.count || got.Records[0].Fields[tt.field] != tt.value {
			t.Fatal(got, e)
		}
	}
}
func TestDirectivesAndStructuredData(t *testing.T) {
	s := spec.Spec{Follow: "a", Fields: map[string]spec.Field{"name": {JSONLD: "$.name", Required: true}}}
	x, e := Compile(s)
	if e != nil {
		t.Fatal(e)
	}
	b := []byte(`<script type="application/ld+json">{"name":"Atlas"}</script><a href="/book">book</a><a rel="nofollow" href="/private">detail</a>`)
	r, e := x.Extract("https://example.invalid/", b, "text/html", "noarchive")
	if e != nil || !r.NoArchive || len(r.Links) != 1 || len(r.Records) != 1 {
		t.Fatal(r, e)
	}
	r, e = x.Extract("https://example.invalid/", b, "text/html", "none")
	if e != nil || len(r.Links)+len(r.Records) > 0 {
		t.Fatal(r, e)
	}
}
func TestSources(t *testing.T) {
	for _, tt := range []struct{ kind, xml, next string }{{"sitemap", "<sitemapindex><sitemap><loc>https://example.invalid/map</loc></sitemap></sitemapindex>", "sitemap"}, {"feed", `<feed><entry><link rel="self" href="no"/><link href="yes"/></entry></feed>`, "page"}, {"feed", `<rss><channel><item><link>yes</link></item></channel></rss>`, "page"}} {
		links, e := Sources(tt.kind, "https://example.invalid/", []byte(tt.xml))
		if e != nil || len(links) != 1 || links[0].Kind != tt.next {
			t.Fatal(links, e)
		}
	}
}

func TestCSVCatalog(t *testing.T) {
	x, err := Compile(spec.Spec{Fields: map[string]spec.Field{"name": {JSONPath: "$.title", Required: true}, "price": {JSONPath: "$.price", Type: "number", Required: true}, "image_url": {JSONPath: "$.image", Type: "url"}}})
	if err != nil {
		t.Fatal(err)
	}
	const base = "https://cdn.example.invalid/publisher/catalog.csv"
	data := []byte("\ufefftitle,price,image\r\n\"Harbor, Atlas\",18.5,atlas.jpg\r\nBook,3,\r\n")
	r, err := x.Extract(base, data, "text/csv; charset=utf-8", "noarchive")
	if err != nil || !r.NoArchive || len(r.Records) != 2 || r.Records[0].URL != base || r.Records[0].Fields["name"] != "Harbor, Atlas" || r.Records[0].Fields["price"] != 18.5 || r.Records[0].Fields["image_url"] != "https://cdn.example.invalid/publisher/atlas.jpg" || r.Records[1].Fields["image_url"] != nil {
		t.Fatal(r, err)
	}
	for _, sample := range []string{"", "title,title\na,b\n", "title,\na,b\n", "title,price\nAtlas\n", "<html><h1>Unavailable</h1></html>"} {
		if _, err := x.Extract(base, []byte(sample), "text/csv", ""); err == nil {
			t.Fatalf("accepted invalid CSV %q", sample)
		}
	}
	r, err = x.Extract(base, data, "text/csv", "noindex")
	if err != nil || len(r.Records) != 0 || !r.NoArchive {
		t.Fatal(r, err)
	}
}
