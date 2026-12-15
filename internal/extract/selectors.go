package extract

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"github.com/antchfx/xpath"
	"github.com/ohler55/ojg/jp"

	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func compileSource(d spec.Field) (field, error) {
	f := field{def: d}
	for k, v := range map[string]string{"css": d.CSS, "xpath": d.XPath, "jsonpath": d.JSONPath, "jsonld": d.JSONLD, "regex": d.Regex, "meta": d.Meta} {
		if v == "" {
			continue
		}
		if f.evidence.Source != "" {
			return f, fmt.Errorf("requires one selector")
		}
		f.evidence = sdk.Evidence{Source: k, Selector: v, Attr: d.Attr}
	}
	if d.Attr != "" && d.CSS == "" && d.XPath == "" {
		return f, fmt.Errorf("attr needs css or xpath")
	}
	var err error
	switch f.evidence.Source {
	case "css":
		f.css, err = cascadia.Compile(d.CSS)
	case "xpath":
		f.xpath, err = xpath.Compile(d.XPath)
	case "jsonld", "jsonpath":
		f.query, err = jp.ParseString(f.evidence.Selector)
	case "regex":
		f.re, err = regexp.Compile(d.Regex)
	case "meta":
	default:
		return f, fmt.Errorf("requires one selector")
	}
	return f, err
}

// Bind all JSON-LD lookups for a row to one object. Never combine matches
// from independent scripts. A visible identifier disambiguates product lists.
func (x *Extractor) entity(s *goquery.Selection, body []byte) any {
	var objects, products []map[string]any
	var add func(any)
	add = func(v any) {
		switch n := v.(type) {
		case []any:
			for _, item := range n {
				add(item)
			}
		case map[string]any:
			objects = append(objects, n)
			types, _ := n["@type"].([]any)
			if n["@type"] == "Product" || slices.Contains(types, any("Product")) {
				products = append(products, n)
			}
			if g, ok := n["@graph"]; ok {
				add(g)
			}
		}
	}
	s.Find("script[type='application/ld+json']").Each(func(_ int, n *goquery.Selection) {
		var obj any
		d := json.NewDecoder(strings.NewReader(n.Text()))
		d.UseNumber()
		if json.Valid([]byte(n.Text())) && d.Decode(&obj) == nil {
			add(obj)
		}
	})
	if len(products) > 0 {
		// Graph lookups see only the selected product, even if a later product
		// supplies an optional property missing on the first one.
		objects = products
		for i, obj := range objects {
			wrapper := maps.Clone(obj)
			wrapper["@graph"] = []any{obj}
			objects[i] = wrapper
		}
	}
	for _, f := range x.fields {
		if f.name != "sku" && f.name != "mpn" && f.name != "gtin" && f.name != "productID" && f.name != "@id" {
			continue
		}
		for _, src := range f.sources {
			if src.def.JSONLD != "" || src.def.JSONPath != "" {
				continue
			}
			v := src.read(s, nil, body, nil)
			if v == nil || strings.TrimSpace(fmt.Sprint(v)) == "" {
				continue
			}
			for _, obj := range objects {
				if strings.TrimSpace(fmt.Sprint(v)) == fmt.Sprint(obj[f.name]) {
					return obj
				}
			}
			return nil
		}
	}
	// Prefer an object that can supply a key, then one matching any field.
	for _, keyOnly := range []bool{true, false} {
		for _, obj := range objects {
			for _, f := range x.fields {
				if keyOnly && !f.def.Required && !slices.Contains(x.s.Key, f.name) {
					continue
				}
				for _, src := range f.sources {
					if src.def.JSONLD != "" && len(src.query.Get(obj)) > 0 {
						return obj
					}
				}
			}
		}
	}
	return nil
}
func bestCandidate(raw string) string {
	var best string
	var score float64
	for _, entry := range strings.Split(raw, ",") {
		parts := strings.Fields(entry)
		if len(parts) == 0 {
			continue
		}
		n := 1.0
		if len(parts) > 1 {
			v, err := strconv.ParseFloat(strings.TrimRight(parts[1], "wx"), 64)
			if err != nil {
				continue
			}
			n = v
		}
		if n > score {
			best = parts[0]
			score = n
		}
	}
	return best
}

func imageURLs(v any, base string) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		list = []any{v}
	}
	var out []string
	for _, item := range list {
		if obj, ok := item.(map[string]any); ok {
			item = obj["url"]
			if item == nil {
				item = obj["contentUrl"]
			}
		}
		str, ok := item.(string)
		if !ok || strings.TrimSpace(str) == "" {
			continue
		}
		u, e := frontier.Normalize(base, str)
		if e != nil {
			return nil, e
		}
		out = append(out, u)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("expected a URL")
	}
	return out, nil
}
