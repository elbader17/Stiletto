package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

func TestDiscoverRepeatedCards(t *testing.T) {
	dir := t.TempDir()
	var body strings.Builder
	body.WriteString(`<h1>All products</h1><nav><ul><li><h3>Menu</h3></li></ul></nav><ol>`)
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&body, `<li><article class="listing-card"><img src="/covers/%[1]d.jpg">
 <h3><a title="Full title %[1]d" href="/product/%[1]d">Short…</a></h3>
 <p class="price_color">£12.50</p><p class="availability">In stock</p></article></li>`, i)
	}
	body.WriteString(`</ol><ul><li class="next"><a href="/page/2">next</a></li></ul>`)
	sample := file(t, filepath.Join(dir, "listing.html"), body.String())
	dest := filepath.Join(dir, "draft")
	raw := command(t, 0, "discover", "https://example.invalid/", "--contact", "team@example.invalid", "--out", dest, "--fixture", sample)
	var result struct {
		Sample int `json:"sample_records"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Sample != 20 {
		t.Fatal(err, raw)
	}
	s, err := spec.Parse([]byte(contents(t, filepath.Join(dest, "spider.yaml"))))
	if err != nil || len(s.Key) != 1 || s.Key[0] != "product_url" {
		t.Fatal(err, s)
	}
	x, err := extract.Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := x.Extract(s.Seeds[0], []byte(body.String()), "text/html", "")
	if err != nil || len(got.Records) != 20 || len(got.Links) != 1 || got.Links[0] != "https://example.invalid/page/2" {
		t.Fatal(err, got)
	}
	for i, r := range got.Records {
		f := r.Fields
		if f["title"] != fmt.Sprintf("Full title %d", i+1) || f["image_url"] != fmt.Sprintf("https://example.invalid/covers/%d.jpg", i+1) || f["price"] != 12.5 || f["availability"] != "In stock" || f["product_url"] != fmt.Sprintf("https://example.invalid/product/%d", i+1) {
			t.Fatal(f)
		}
	}
}

func TestDiscoverConservativeKeysAndPagination(t *testing.T) {
	for _, next := range []string{`<a class="next" rel="nofollow" href="/2">More</a>`, `<a class="next" href="https://other.invalid/">Other</a>`, `<meta name="robots" content="nofollow"><a rel="next" href="/2">More</a>`} {
		s := spec.Spec{Seeds: []string{"https://example.invalid/"}}
		row := `<div class="product-card"><h4><a href="/same">Lamp</a></h4><span class="price">Contact us</span></div>`
		_, err := inspect(context.Background(), &s, []byte(row+row+next), "text/html", "", nil)
		if err != nil || s.Items != "div.product-card" || len(s.Key) != 0 || s.Follow != "" || s.Fields["price"].Type != "string" {
			t.Fatal(err, s)
		}
	}
}
