// Package extract compiles a declarative spider once, for both live and offline extraction.
package extract

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"github.com/antchfx/htmlquery"
	"github.com/antchfx/xpath"
	"github.com/ohler55/ojg/jp"
	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type field struct {
	sources  []field
	evidence sdk.Evidence
	name     string
	def      spec.Field
	css      cascadia.Selector
	xpath    *xpath.Expr
	query    jp.Expr
	re       *regexp.Regexp
}
type Extractor struct {
	s                    spec.Spec
	fields               []field
	items, follow, empty cascadia.Selector
	hasLD                bool
	rows                 jp.Expr
}

func Compile(s spec.Spec) (*Extractor, error) {
	x := &Extractor{s: s}
	var err error
	if s.Items != "" && s.JSONItems != "" {
		return nil, fmt.Errorf("items and json_items are mutually exclusive")
	}
	if s.Items != "" {
		x.items, err = cascadia.Compile(s.Items)
		if err != nil {
			return nil, err
		}
	}
	if s.Follow != "" {
		x.follow, err = cascadia.Compile(s.Follow)
		if err != nil {
			return nil, err
		}
	}
	if s.WaitFor != "" {
		if !s.Render {
			return nil, fmt.Errorf("wait_for requires render")
		}
		if _, err = cascadia.Compile(s.WaitFor); err != nil {
			return nil, err
		}
	}
	if s.JSONItems != "" {
		x.rows, err = jp.ParseString(s.JSONItems)
		if err != nil {
			return nil, err
		}
	}
	if s.Quality != nil && s.Quality.EmptySelector != "" {
		x.empty, err = cascadia.Compile(s.Quality.EmptySelector)
		if err != nil {
			return nil, fmt.Errorf("empty_selector: %w", err)
		}
	}
	for _, name := range s.Names() {
		d := s.Fields[name]
		if strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("empty field name")
		}
		switch d.Type {
		case "", "string", "int", "number", "bool", "url", "urls", "date", "currency":
		default:
			return nil, fmt.Errorf("invalid type %q", d.Type)
		}
		f := field{name: name, def: d}
		defs := d.Sources
		if defs == nil {
			defs = []spec.Field{d}
		} else if len(defs) == 0 || d.CSS+d.XPath+d.JSONPath+d.JSONLD+d.Regex+d.Meta+d.Attr != "" {
			return nil, fmt.Errorf("%s: use sources or one selector", name)
		}
		for _, src := range defs {
			if d.Sources != nil && (src.Type != "" || src.Required || src.Sources != nil) {
				return nil, fmt.Errorf("%s: sources only accept selectors and attr", name)
			}
			a, err := compileSource(src)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", name, err)
			}
			x.hasLD = x.hasLD || src.JSONLD != ""
			f.sources = append(f.sources, a)
		}
		x.fields = append(x.fields, f)
	}
	return x, nil
}

type Result struct {
	Records   []sdk.Record
	Links     []string
	NoArchive bool
	Withdrawn bool
	EmptyOK   bool
	NoImages  bool
}

func (x *Extractor) Extract(raw string, body []byte, media, robots string) (Result, error) {
	var result Result
	var doc *goquery.Document
	var rows []any
	var selections []*goquery.Selection
	var err error
	base := raw
	ct, _, _ := mime.ParseMediaType(media)
	if ct == "text/csv" {
		return x.extractCSV(raw, body, robots)
	}
	if ct == "application/json" || strings.HasSuffix(ct, "+json") {
		var root any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if !json.Valid(body) {
			return result, fmt.Errorf("invalid JSON response")
		}
		if err := dec.Decode(&root); err != nil {
			return result, err
		}
		if x.rows != nil {
			rows = x.rows.Get(root)
		} else {
			rows = []any{root}
		}
	} else {
		doc, err = goquery.NewDocumentFromReader(bytes.NewReader(body))
		if err != nil {
			return result, err
		}
		if href, ok := doc.Find("base[href]").First().Attr("href"); ok {
			if b, e := frontier.Normalize(raw, href); e == nil {
				base = b
			}
		}
		robots += "," + MetaRobots(doc)
		if x.items == nil {
			selections = []*goquery.Selection{doc.Selection}
		} else {
			doc.FindMatcher(x.items).Each(func(_ int, s *goquery.Selection) { selections = append(selections, s) })
		}
	}
	directives := Directives(robots)
	result.EmptyOK = x.empty != nil && doc != nil && doc.FindMatcher(x.empty).Length() > 0
	result.NoImages = directives["noimageindex"]
	result.NoArchive = directives["noarchive"] || directives["none"]
	if doc != nil && x.follow != nil && !directives["nofollow"] && !directives["none"] {
		doc.FindMatcher(x.follow).Each(func(_ int, s *goquery.Selection) {
			if Directives(s.AttrOr("rel", ""))["nofollow"] {
				return
			}
			if href, ok := s.Attr("href"); ok && strings.TrimSpace(href) != "" {
				if u, e := frontier.Normalize(base, href); e == nil {
					result.Links = append(result.Links, u)
				}
			}
		})
	}
	if directives["noindex"] || directives["none"] {
		result.NoArchive = true
		result.Withdrawn = true
		return result, nil
	}
	n := len(rows) + len(selections)
	for i := 0; i < n; i++ {
		var sel *goquery.Selection
		var row any
		if doc != nil {
			sel = selections[i]
		} else {
			row = rows[i]
		}
		if err := x.appendRecord(&result, raw, base, i, sel, row, body); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (x *Extractor) appendRecord(result *Result, raw, base string, i int, sel *goquery.Selection, row any, body []byte) error {
	fields := map[string]any{}
	evidence := map[string]sdk.Evidence{}
	var entity any
	if sel != nil && x.hasLD {
		entity = x.entity(sel, body)
	}
	for _, f := range x.fields {
		var last error
		for _, src := range f.sources {
			v := src.read(sel, row, body, entity)
			if v == nil || strings.TrimSpace(fmt.Sprint(v)) == "" {
				continue
			}
			value, err := convert(f.def.Type, v, base)
			if err != nil {
				last = err
				continue
			}
			fields[f.name] = value
			evidence[f.name] = src.evidence
			break
		}
		if _, ok := fields[f.name]; !ok {
			if last != nil {
				return fmt.Errorf("row %d field %s: %w", i+1, f.name, last)
			}
			if f.def.Required {
				return fmt.Errorf("row %d: missing field %s", i+1, f.name)
			}
		}
	}
	if len(fields) == 0 {
		return nil
	}
	var parts []any
	if len(x.s.Key) == 0 {
		parts = []any{raw, i}
	} else {
		for _, k := range x.s.Key {
			v, ok := fields[k]
			if !ok {
				return fmt.Errorf("missing record key %s", k)
			}
			parts = append(parts, v)
		}
	}
	b, _ := json.Marshal(parts)
	result.Records = append(result.Records, sdk.Record{Provenance: evidence, Key: fmt.Sprintf("%x", sha256.Sum256(b)), URL: raw, Fields: fields, Spider: x.s.Name, Scope: "Public"})
	return nil
}
func MetaRobots(doc *goquery.Document) string {
	var robots string
	doc.Find("meta[name]").Each(func(_ int, s *goquery.Selection) {
		n := strings.ToLower(s.AttrOr("name", ""))
		if n == "robots" || n == "stiletto" {
			robots += "," + s.AttrOr("content", "")
		}
	})
	return robots
}
func Directives(value string) map[string]bool {
	m := map[string]bool{}
	for _, token := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		m[token] = true
	}
	return m
}
func (f field) read(s *goquery.Selection, row any, body []byte, entity any) any {
	switch {
	case f.css != nil && s != nil:
		a := s.FindMatcher(f.css).First()
		if s.IsMatcher(f.css) {
			a = s
		}
		if f.def.Attr != "" {
			if f.def.Attr == "srcset" {
				return bestCandidate(a.AttrOr("srcset", ""))
			}
			return a.AttrOr(f.def.Attr, "")
		}
		return a.Text()
	case f.xpath != nil && s != nil:
		node := htmlquery.QuerySelector(s.Nodes[0], f.xpath)
		if node == nil {
			return nil
		}
		if f.def.Attr != "" {
			return htmlquery.SelectAttr(node, f.def.Attr)
		}
		return htmlquery.InnerText(node)
	case f.def.Meta != "" && s != nil:
		var content string
		s.Find("meta").EachWithBreak(func(_ int, m *goquery.Selection) bool {
			if strings.EqualFold(m.AttrOr("property", ""), f.def.Meta) || strings.EqualFold(m.AttrOr("name", ""), f.def.Meta) {
				content = m.AttrOr("content", "")
			}
			return content == ""
		})
		return content
	case f.def.JSONLD != "" && entity != nil:
		if a := f.query.Get(entity); len(a) > 0 {
			return a[0]
		}
	case f.def.JSONPath != "":
		if a := f.query.Get(row); len(a) > 0 {
			return a[0]
		}
	case f.re != nil:
		sample := string(body)
		if s != nil {
			sample = s.Text()
		} else if row != nil {
			b, _ := json.Marshal(row)
			sample = string(b)
		}
		m := f.re.FindStringSubmatch(sample)
		if len(m) > 1 {
			return m[1]
		}
		if len(m) > 0 {
			return m[0]
		}
	}
	return nil
}
func convert(kind string, v any, base string) (any, error) {
	t := strings.Join(strings.Fields(fmt.Sprint(v)), " ")
	switch kind {
	case "url":
		urls, err := imageURLs(v, base)
		if err != nil {
			return nil, err
		}
		return urls[0], nil
	case "urls":
		return imageURLs(v, base)
	case "int":
		return strconv.ParseInt(t, 10, 64)
	case "number", "currency":
		if kind == "currency" {
			t = strings.Trim(t, " $€£¥")
		}
		n, e := strconv.ParseFloat(t, 64)
		if e == nil && (math.IsInf(n, 0) || math.IsNaN(n)) {
			return nil, fmt.Errorf("non-finite numeric value")
		}
		return n, e
	case "bool":
		return strconv.ParseBool(t)
	case "date":
		for _, layout := range []string{"2006-01-02", time.RFC3339, time.RFC1123} {
			if d, e := time.Parse(layout, t); e == nil {
				return d.Format("2006-01-02"), nil
			}
		}
		return nil, fmt.Errorf("invalid date")
	}
	return t, nil
}
