package main

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

// Select a table from a page's state by the fields in its rows, even when
// the containing object and collection names change between pages.
func embeddedTable(body []byte) spec.Spec {
	var root any
	var best spec.Spec
	if json.Unmarshal(body, &root) != nil {
		return best
	}
	score := 0
	quote := func(key string) string {
		name, _ := json.Marshal(key)
		return "[" + string(name) + "]"
	}
	var visit func(any, string, int)
	visit = func(v any, path string, depth int) {
		if depth > 10 || len(path) > 512 {
			return
		}
		switch data := v.(type) {
		case map[string]any:
			var keys []string
			for k, child := range data {
				switch child.(type) {
				case map[string]any, []any:
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				visit(data[k], path+quote(k), depth+1)
			}
		case []any:
			if len(data) == 0 {
				return
			}
			row, _ := data[0].(map[string]any)
			var keys []string
			signals := 0
			for k, value := range row {
				switch value.(type) {
				case string, float64, bool:
					keys = append(keys, k)
					switch strings.ToLower(k) {
					case "title", "name", "description", "price", "image", "image_url", "url", "sku", "caption", "nombre", "precio":
						signals++
					}
				}
			}
			// Configuration flags, counters and string arrays aren't records.
			rank := signals*10 + min(len(data), 9)
			if len(keys) < 2 || signals == 0 || rank <= score {
				return
			}
			score = rank
			sort.Strings(keys)
			best.JSONItems = path + "[*]"
			best.Fields = make(map[string]spec.Field)
			for _, key := range keys[:min(len(keys), 40)] {
				best.Fields[key] = spec.Field{JSONPath: "$" + quote(key)}
			}
		}
	}
	visit(root, "$", 0)
	return best
}

func (a *attempts) embedded(ctx context.Context, doc *goquery.Document) bool {
	doc.Find(`script[type="application/json"]:not([src])`).EachWithBreak(func(i int, node *goquery.Selection) bool {
		body := []byte(node.Text())
		draft := embeddedTable(body)
		if draft.JSONItems != "" {
			x, err := extract.Compile(draft)
			if err == nil {
				result, err := x.ExtractContext(ctx, a.target, body, "application/json", "")
				if err == nil && !result.Withdrawn {
					a.publish(ctx, a.target, "application/json", "Embedded JSON · "+draft.JSONItems, draft.JSONItems, result.Records)
				}
			}
		}
		return !a.hasResults() && ctx.Err() == nil && i < 15
	})
	return a.hasResults()
}

// Follow only actual distributions of a declared Dataset. A URL in a
// random script, a creator profile or an organization is not a data source.
func datasetFiles(doc *goquery.Document, add func(string, string)) {
	var visit func(any, int, bool)
	visit = func(node any, depth int, distribution bool) {
		if depth > 10 {
			return
		}
		switch v := node.(type) {
		case []any:
			for _, child := range v {
				visit(child, depth+1, distribution)
			}
		case map[string]any:
			if distribution {
				if href, ok := v["contentUrl"].(string); ok {
					add(href, ldText(v["encodingFormat"]))
				}
				return
			}
			if strings.TrimPrefix(ldText(v["@type"]), "https://schema.org/") == "Dataset" {
				visit(v["distribution"], depth+1, true)
			}
			for _, key := range []string{"@graph", "mainEntity", "dataset", "hasPart"} {
				visit(v[key], depth+1, false)
			}
		}
	}
	doc.Find(`script[type="application/ld+json"]`).Each(func(_ int, node *goquery.Selection) {
		body := node.Text()
		var root any
		if strings.Contains(body, "distribution") && json.Unmarshal([]byte(body), &root) == nil {
			visit(root, 0, false)
		}
	})
}
