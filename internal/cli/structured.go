package cli

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

// Preserve identifiers as text, including leading zeroes and large integers.
var identifiers = []string{"id", "sku", "isbn", "gtin", "uuid"}

// Propose a key only after seeing it on every extracted row without collisions.
func inferKey(s *spec.Spec, records []sdk.Record) {
	if len(s.Key) != 0 || len(records) < 2 {
		return
	}
	names := s.Names()
	for _, id := range identifiers {
		for _, name := range names {
			if !strings.EqualFold(name, id) {
				continue
			}
			seen := make(map[string]bool, len(records))
			for _, row := range records {
				value, _ := row.Fields[name].(string)
				if value == "" || seen[value] {
					break
				}
				seen[value] = true
			}
			if len(seen) == len(records) {
				s.Key = []string{name}
				return
			}
		}
	}
}

// Detect scalar fields in the first 100 objects, checking inferred types
// against later rows. Ambiguous values and long numbers remain text.
type jsonColumns map[string]string

func (c jsonColumns) observe(obj map[string]any, index int) {
	for name, value := range obj {
		old, known := c[name]
		if value == nil || !known && index >= 100 {
			continue
		}
		kind := ""
		switch v := value.(type) {
		case string:
		case bool:
			kind = "bool"
		case json.Number:
			if len(v) <= 15 {
				if _, err := v.Float64(); err == nil {
					kind = "number"
				}
			}
		default:
			if known {
				c[name] = ""
			}
			continue
		}
		lower := strings.ToLower(name)
		if known && kind != old || slices.Contains(identifiers, lower) || strings.HasSuffix(lower, "_id") {
			kind = ""
		}
		c[name] = kind
	}
}

func (c jsonColumns) fields() map[string]spec.Field {
	fields := columnFields(slices.Sorted(maps.Keys(c)))
	for k, v := range fields {
		v.Type = c[k]
		fields[k] = v
	}
	return fields
}

// Infer pagination only from an explicit, in-scope link. A bare cursor
// or page number does not describe a URL to request.
func publishedNext(s spec.Spec, obj map[string]any) (string, string) {
	seed := s.Seeds[0]
	if _, entitled := s.API[seed]; entitled {
		return "", ""
	}
	links, _ := obj["links"].(map[string]any)
	for _, link := range []struct {
		path  string
		value any
	}{{"$.links.next", links["next"]}, {"$.next", obj["next"]}} {
		path := link.path
		if ref, ok := link.value.(map[string]any); ok {
			path += ".href"
			link.value = ref["href"]
		}
		href, _ := link.value.(string)
		href = strings.TrimSpace(href)
		if !strings.HasPrefix(href, "?") && !strings.Contains(href, "/") && !strings.HasSuffix(href, ".json") {
			continue
		}
		u, err := frontier.Normalize(seed, href)
		if err == nil && u != seed && s.Allowed().Allows(u) {
			return path, u
		}
	}
	return "", ""
}
