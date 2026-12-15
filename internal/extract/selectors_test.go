package extract

import (
	"stiletto/internal/spec"
	"testing"
)

func TestEntityAndSourceOrder(t *testing.T) {
	body := []byte(`<script type="application/ld+json">{"@type":"Product","sku":"A","price":"unknown"}</script>
 <script type="application/ld+json">{"@type":"Product","sku":"B","image":"/B.jpg"}</script>
 <meta property="og:title" content="Chair"><span class="price">30</span><img srcset="/small.jpg 80w, /large.jpg 400w">`)
	s := spec.Spec{Key: []string{"sku"}, Fields: map[string]spec.Field{
		"sku":   {JSONLD: "$.sku", Required: true},
		"image": {JSONLD: "$.image", Type: "url"},
		"title": {Meta: "og:title"},
		"price": {Type: "number", Sources: []spec.Field{{JSONLD: "$.price"}, {CSS: ".price"}}},
		"photo": {CSS: "img", Attr: "srcset", Type: "url"},
	}}
	x, err := Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := x.Extract("https://example.invalid/", body, "text/html", "")
	if err != nil || len(got.Records) != 1 {
		t.Fatal(got, err)
	}
	r := got.Records[0]
	if r.Fields["sku"] != "A" || r.Fields["image"] != nil || r.Fields["title"] != "Chair" || r.Fields["price"] != 30.0 || r.Provenance["price"].Source != "css" || r.Fields["photo"] != "https://example.invalid/large.jpg" {
		t.Fatal(r)
	}
	s.Fields["sku"] = spec.Field{CSS: "b", Required: true}
	x, err = Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err = x.Extract("https://example.invalid/", append(body, []byte("<b>B</b>")...), "text/html", "")
	if err != nil || got.Records[0].Fields["image"] != "https://example.invalid/B.jpg" {
		t.Fatal(got, err)
	}
}
func TestInvalidSources(t *testing.T) {
	for _, f := range []spec.Field{
		{Sources: []spec.Field{}}, {CSS: "p", Sources: []spec.Field{{CSS: "p"}}}, {Sources: []spec.Field{{CSS: "p", Meta: "og:title"}}}, {Sources: []spec.Field{{Type: "int", CSS: "p"}}},
	} {
		if _, e := Compile(spec.Spec{Fields: map[string]spec.Field{"name": f}}); e == nil {
			t.Fatal(f)
		}
	}
}

func TestGraphSelectorKeepsOneProduct(t *testing.T) {
	x, e := Compile(spec.Spec{Fields: map[string]spec.Field{
		"sku":   {JSONLD: "$['@graph'][*].sku", Required: true},
		"photo": {JSONLD: "$['@graph'][*].image"},
	}})
	if e != nil {
		t.Fatal(e)
	}
	body := []byte(`<script type="application/ld+json">{"@graph":[{"@type":"Product","sku":"A"},{"@type":"Product","sku":"B","image":"/B.jpg"}]}</script>`)
	result, err := x.Extract("https://example.invalid/", body, "text/html", "")
	if err != nil || len(result.Records) != 1 || result.Records[0].Fields["sku"] != "A" || result.Records[0].Fields["photo"] != nil {
		t.Fatal(err, result)
	}
}
