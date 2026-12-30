// Package extract compiles a declarative spider once, for both live and offline extraction.
package extract

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/andybalholm/cascadia"
	"github.com/antchfx/htmlquery"
	"github.com/antchfx/xpath"
	"github.com/ohler55/ojg/jp"
	"golang.org/x/net/html"
	"stiletto/internal/document"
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
	slots                chan struct{}
	budget               *sampleBudget
	s                    spec.Spec
	fields               []field
	items, follow, empty cascadia.Selector
	hasLD                bool
	rows, next           jp.Expr
}

func Compile(s spec.Spec) (*Extractor, error) {
	workers := max(1, min(s.Limits.Workers, runtime.GOMAXPROCS(0)))
	x := &Extractor{s: s, slots: make(chan struct{}, workers)}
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
			return nil, fmt.Errorf("json_items: %w", err)
		}
	}
	if s.JSONNext != "" {
		x.next, err = jp.ParseString(s.JSONNext)
		if err != nil {
			return nil, fmt.Errorf("json_next: %w", err)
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

func contentRules(directives map[string]bool) Result {
	withdraw := directives["noindex"] || directives["none"]
	return Result{
		Withdrawn: withdraw,
		NoArchive: withdraw || directives["noarchive"],
		NoImages:  directives["noimageindex"],
	}
}

// Read only a published link from the root. The engine applies scope, depth
// and the usual request policies before visiting it.
func (x *Extractor) nextLink(raw string, root any) ([]string, error) {
	links := x.next.Get(root)
	if len(links) > 1 {
		return nil, fmt.Errorf("json_next matched more than one value")
	}
	if len(links) == 0 || links[0] == nil {
		return nil, nil
	}
	href, ok := links[0].(string)
	if !ok {
		return nil, fmt.Errorf("json_next must select a URL string or null")
	}
	if strings.TrimSpace(href) == "" {
		return nil, nil
	}
	u, err := frontier.Normalize(raw, href)
	if err != nil {
		return nil, fmt.Errorf("json_next: %w", err)
	}
	if u == raw {
		return nil, nil
	}
	return []string{u}, nil
}

func (x *Extractor) Extract(raw string, body []byte, media, robots string) (Result, error) {
	return x.ExtractContext(context.Background(), raw, body, media, robots)
}

// ExtractContext limits parsing and record extraction across concurrent pages.
func (x *Extractor) ExtractContext(ctx context.Context, raw string, body []byte, media, robots string) (Result, error) {
	var result Result
	if budget := budgetFrom(ctx); budget != nil {
		// Keep compiled selectors shareable across callers.
		local := *x
		local.budget = budget
		x = &local
	}
	select {
	case <-ctx.Done():
		return result, ctx.Err()
	case x.slots <- struct{}{}:
		defer func() { <-x.slots }()
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	var rows []any
	var selections *goquery.Selection
	var err error
	base := raw
	format := document.Format(media)
	_, entitled := x.s.API[raw]
	if entitled && format != "json" {
		return result, fmt.Errorf("api_access expects a JSON document")
	}
	switch format {
	case "csv":
		return x.extractCSV(ctx, raw, body, robots)
	case "jsonl":
		return x.extractJSONLines(ctx, raw, body, robots)
	case "json":
		rules := Directives(robots)
		result = contentRules(rules)
		if entitled {
			result.NoImages, result.NoArchive = true, true
		}
		follow := x.next != nil && !rules["nofollow"] && !rules["none"] && !entitled
		if result.Withdrawn && !follow {
			return result, nil
		}
		var root any
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&root); err != nil || len(bytes.Trim(body[dec.InputOffset():], " \t\n\r")) > 0 {
			if result.Withdrawn {
				return result, nil
			}
			return result, fmt.Errorf("invalid JSON response")
		}
		if follow {
			result.Links, err = x.nextLink(raw, root)
			// A bad link cannot override an explicit withdrawal.
			if err != nil && !result.Withdrawn {
				return result, err
			}
		}
		if result.Withdrawn {
			return result, nil
		}
		if x.rows != nil {
			rows = x.rows.Get(root)
		} else {
			rows = []any{root}
		}
	default:
		doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
		if err != nil {
			return result, err
		}
		base = DocumentBase(raw, doc)
		directives := Directives(robots + "," + MetaRobots(doc))
		result = contentRules(directives)
		result.EmptyOK = x.empty != nil && doc.FindMatcher(x.empty).Length() > 0
		if x.follow != nil && !directives["nofollow"] && !directives["none"] {
			doc.FindMatcher(x.follow).EachWithBreak(func(_ int, s *goquery.Selection) bool {
				if Directives(s.AttrOr("rel", ""))["nofollow"] {
					return true
				}
				if href, ok := s.Attr("href"); ok && strings.TrimSpace(href) != "" {
					if u, e := frontier.Normalize(base, href); e == nil {
						if !x.budget.consume(len(u)) {
							err = ErrSampleLimit
							return false
						}
						result.Links = append(result.Links, u)
					}
				}
				return true
			})
			if err != nil {
				return Result{}, err
			}
		}
		if result.Withdrawn {
			return result, nil
		}
		if x.items == nil {
			selections = doc.Selection
		} else {
			selections = doc.FindMatcher(x.items)
		}
	}
	n := len(rows)
	if selections != nil {
		n = selections.Length()
	}
	for offset := 0; offset < n; offset += maxBatchRows {
		err := x.batch(ctx, &result, min(maxBatchRows, n-offset), func(j int) (sdk.Record, error) {
			i := offset + j
			if selections != nil {
				return x.record(raw, base, i, selections.Eq(i), nil, body)
			}
			return x.record(raw, base, i, nil, rows[i], body)
		})
		if err != nil {
			return result, err
		}
	}
	return result, ctx.Err()
}

func (x *Extractor) record(raw, base string, i int, sel *goquery.Selection, row any, body []byte) (sdk.Record, error) {
	if !x.budget.consume(len(raw) + len(x.s.Name)) {
		return sdk.Record{}, ErrSampleLimit
	}
	fields := make(map[string]any, len(x.fields))
	evidence := make(map[string]sdk.Evidence, len(x.fields))
	var entity any
	if sel != nil && x.hasLD {
		entity = x.entity(sel, body)
	}
	for j := range x.fields {
		f := &x.fields[j]
		var last error
		for k := range f.sources {
			src := &f.sources[k]
			v := src.read(sel, row, body, entity)
			if v == nil || strings.TrimSpace(textValue(v)) == "" {
				continue
			}
			value, err := convert(f.def.Type, v, base)
			if err != nil {
				last = err
				continue
			}
			if x.budget != nil && !x.budget.value(f.name, len(src.evidence.Selector)+len(src.evidence.Attr), value) {
				return sdk.Record{}, ErrSampleLimit
			}
			fields[f.name] = value
			evidence[f.name] = src.evidence
			break
		}
		if _, ok := fields[f.name]; !ok {
			if last != nil {
				return sdk.Record{}, fmt.Errorf("row %d field %s: %w", i+1, f.name, last)
			}
			if f.def.Required {
				return sdk.Record{}, fmt.Errorf("row %d: missing field %s", i+1, f.name)
			}
		}
	}
	if len(fields) == 0 {
		return sdk.Record{}, nil
	}
	parts := make([]any, 0, len(x.s.Key))
	if len(x.s.Key) == 0 {
		parts = []any{raw, i}
	} else {
		for _, k := range x.s.Key {
			v, ok := fields[k]
			if !ok {
				return sdk.Record{}, fmt.Errorf("missing record key %s", k)
			}
			parts = append(parts, v)
		}
	}
	b, _ := json.Marshal(parts)
	digest := sha256.Sum256(b)
	scope := "Public"
	_, entitled := x.s.API[raw]
	if entitled {
		scope = "OperatorEntitled"
	}
	return sdk.Record{Provenance: evidence, Key: hex.EncodeToString(digest[:]), URL: raw, Fields: fields, Spider: x.s.Name, Scope: scope, NoImages: entitled}, nil
}

// DocumentBase keeps discovery, pagination and extracted URLs aligned.
func DocumentBase(raw string, doc *goquery.Document) string {
	if href, ok := doc.Find("base[href]").First().Attr("href"); ok {
		if u, err := frontier.Normalize(raw, href); err == nil {
			return u
		}
	}
	return raw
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
func (f *field) read(s *goquery.Selection, row any, body []byte, entity any) any {
	switch {
	case f.css != nil && s != nil:
		node := f.css.MatchFirst(s.Nodes[0])
		if node == nil {
			return nil
		}
		a := goquery.Selection{Nodes: []*html.Node{node}}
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
		return f.lookup(entity)
	case f.def.JSONPath != "":
		return f.lookup(row)
	case f.re != nil:
		var sample string
		if s != nil {
			sample = s.Text()
		} else if row != nil {
			b, _ := json.Marshal(row)
			sample = string(b)
		} else {
			sample = string(body)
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

// Direct JSON object fields are also the common CSV column lookup. Avoid
// allocating the general JSONPath evaluator's stack for each cell.
func (f *field) lookup(row any) any {
	if len(f.query) == 2 {
		if _, root := f.query[0].(jp.Root); root {
			if key, ok := f.query[1].(jp.Child); ok {
				if obj, ok := row.(map[string]any); ok {
					return obj[string(key)]
				}
			}
		}
	}
	if a := f.query.Get(row); len(a) > 0 {
		return a[0]
	}
	return nil
}

func textValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	default:
		return fmt.Sprint(t)
	}
}

func convert(kind string, v any, base string) (any, error) {
	switch kind {
	case "url":
		urls, err := imageURLs(v, base)
		if err != nil {
			return nil, err
		}
		return urls[0], nil
	case "urls":
		return imageURLs(v, base)
	}
	t := strings.Join(strings.Fields(textValue(v)), " ")
	switch kind {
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
