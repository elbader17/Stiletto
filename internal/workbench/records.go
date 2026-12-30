package workbench

import (
	"cmp"
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"stiletto/pkg/sdk"
)

// Walk reads a checkpoint in a single pass, or visits an inline set of records.
type Walk func(func(sdk.Record) error) error

type Filter struct {
	Field string `json:"field" jsonschema:"An exact field name in the catalog."`
	Op    string `json:"op" jsonschema:"eq, ne, contains, gt, gte, lt, lte, missing or present."`
	Value any    `json:"value,omitempty" jsonschema:"A JSON scalar of the same type as the field. Omit for missing and present."`
}

type Query struct {
	Where  []Filter `json:"where,omitempty" jsonschema:"All conditions must match. Text contains is case insensitive. Ordered filters compare numbers."`
	Select []string `json:"select,omitempty" jsonschema:"Fields and corresponding evidence to return. Defaults to every field."`
	Sort   string   `json:"sort,omitempty" jsonschema:"One scalar field. Missing values always sort last. Ties preserve input order."`
	Desc   bool     `json:"desc,omitempty" jsonschema:"Use descending sort order."`
	Offset int      `json:"offset,omitempty" jsonschema:"Skip this many matches. Maximum 10000 for sorted queries."`
	Limit  int      `json:"limit,omitempty" jsonschema:"Page size, 1 to 100. Defaults to 10."`
}

type Selection struct {
	Total   int          `json:"total"`
	Matched int          `json:"matched"`
	Records []sdk.Record `json:"records"`
	HasMore bool         `json:"has_more"`
}

// Keep decimal integer identifiers exact when comparing JSON from a checkpoint
// (json.Number) with fixture results (int64 or float64).
func number(v any) (json.Number, bool) {
	switch n := v.(type) {
	case int64:
		return json.Number(strconv.FormatInt(n, 10)), true
	case float64:
		return json.Number(strconv.FormatFloat(n, 'g', -1, 64)), true
	case json.Number:
		return n, true
	case int:
		return json.Number(strconv.Itoa(n)), true
	}
	return "", false
}

func compareNumbers(a, b json.Number) int {
	if x, e := a.Int64(); e == nil {
		if y, e := b.Int64(); e == nil {
			return cmp.Compare(x, y)
		}
	}
	x, _ := a.Float64()
	y, _ := b.Float64()
	if x != y {
		return cmp.Compare(x, y)
	}
	if a == b {
		return 0
	}
	// Only values indistinguishable in binary64 need an exact comparison.
	ax, okA := new(big.Rat).SetString(string(a))
	bx, okB := new(big.Rat).SetString(string(b))
	if okA && okB {
		return ax.Cmp(bx)
	}
	return cmp.Compare(a, b)
}

func (q Query) validate(fields []string) error {
	known := func(name string) bool { return name != "" && (fields == nil || slices.Contains(fields, name)) }
	if q.Sort != "" && !known(q.Sort) {
		return fmt.Errorf("unknown sort field %q", q.Sort)
	}
	if q.Desc && q.Sort == "" {
		return fmt.Errorf("desc requires sort")
	}
	if q.Sort != "" && q.Offset > 10000 {
		return fmt.Errorf("sorted offset exceeds 10000")
	}
	for _, name := range q.Select {
		if !known(name) {
			return fmt.Errorf("unknown selected field %q", name)
		}
	}
	for _, f := range q.Where {
		if !known(f.Field) {
			return fmt.Errorf("unknown filter field %q", f.Field)
		}
		switch f.Op {
		case "present", "missing":
			if f.Value != nil {
				return fmt.Errorf("%s takes no value", f.Op)
			}
		case "eq", "ne":
			if _, ok := number(f.Value); !ok {
				switch f.Value.(type) {
				case bool, string:
				default:
					return fmt.Errorf("%s expects a string, number or boolean", f.Op)
				}
			}
		case "contains":
			if _, ok := f.Value.(string); !ok {
				return fmt.Errorf("contains expects text")
			}
		case "lt", "lte", "gt", "gte":
			if _, ok := number(f.Value); !ok {
				return fmt.Errorf("%s expects a number", f.Op)
			}
		default:
			return fmt.Errorf("unknown filter operator %q", f.Op)
		}
	}
	return nil
}

func (f Filter) matches(v any) bool {
	switch f.Op {
	case "present":
		return v != nil
	case "missing":
		return v == nil
	case "contains":
		s, ok := v.(string)
		return ok && strings.Contains(strings.ToLower(s), strings.ToLower(f.Value.(string)))
	}
	if v == nil {
		return false
	}
	a, x := number(v)
	b, y := number(f.Value)
	if x && y {
		c := compareNumbers(a, b)
		switch f.Op {
		case "lt":
			return c < 0
		case "lte":
			return c <= 0
		case "gt":
			return c > 0
		case "gte":
			return c >= 0
		case "eq":
			return c == 0
		case "ne":
			return c != 0
		}
	}
	if f.Op != "eq" && f.Op != "ne" {
		return false
	}
	switch v := v.(type) {
	case string:
		s, ok := f.Value.(string)
		return ok && (v == s) == (f.Op == "eq")
	case bool:
		b, ok := f.Value.(bool)
		return ok && (v == b) == (f.Op == "eq")
	}
	return false
}

func (q Query) project(r sdk.Record) sdk.Record {
	if len(q.Select) == 0 {
		return r
	}
	out := r
	out.Fields = map[string]any{}
	out.Provenance = map[string]sdk.Evidence{}
	for _, name := range q.Select {
		if v, ok := r.Fields[name]; ok {
			out.Fields[name] = v
			if e, ok := r.Provenance[name]; ok {
				out.Provenance[name] = e
			}
		}
	}
	return out
}

type ranked struct {
	row   sdk.Record
	value any
	index int
}

// A max heap retains only offset+limit rows, independent of snapshot size.
type window struct {
	rows []ranked
	desc bool
}

func (w window) Len() int           { return len(w.rows) }
func (w window) Less(i, j int) bool { return w.order(w.rows[i], w.rows[j]) > 0 }
func (w window) Swap(i, j int)      { w.rows[i], w.rows[j] = w.rows[j], w.rows[i] }
func (w *window) Push(v any)        { w.rows = append(w.rows, v.(ranked)) }
func (w *window) Pop() any {
	last := len(w.rows) - 1
	v := w.rows[last]
	w.rows = w.rows[:last]
	return v
}
func (w window) order(a, b ranked) int {
	var c int
	switch {
	case a.value == nil && b.value != nil:
		return 1
	case a.value != nil && b.value == nil:
		return -1
	case a.value != nil:
		switch v := a.value.(type) {
		case json.Number:
			c = compareNumbers(v, b.value.(json.Number))
		case string:
			c = cmp.Compare(v, b.value.(string))
		case bool:
			if v != b.value.(bool) {
				if v {
					c = 1
				} else {
					c = -1
				}
			}
		}
	}
	if c == 0 {
		return cmp.Compare(a.index, b.index)
	}
	if w.desc {
		return -c
	}
	return c
}

func (q Query) Run(ctx context.Context, fields []string, walk Walk) (Selection, error) {
	out := Selection{Records: []sdk.Record{}}
	limit, err := PageSize(q.Offset, q.Limit)
	if err != nil {
		return out, err
	}
	if err := q.validate(fields); err != nil {
		return out, err
	}
	w := &window{desc: q.Desc}
	kind := ""
	err = walk(func(r sdk.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		out.Total++
		for _, f := range q.Where {
			if !f.matches(r.Fields[f.Field]) {
				return nil
			}
		}
		out.Matched++
		if q.Sort == "" {
			if out.Matched > q.Offset && len(out.Records) < limit {
				out.Records = append(out.Records, q.project(r))
			}
			return nil
		}
		v := r.Fields[q.Sort]
		if v != nil {
			if n, ok := number(v); ok {
				v = n
			}
			switch v.(type) {
			case json.Number, bool, string:
			default:
				return fmt.Errorf("sort field %q must be scalar", q.Sort)
			}
			t := fmt.Sprintf("%T", v)
			if kind != "" && t != kind {
				return fmt.Errorf("sort field %q contains mixed types", q.Sort)
			}
			kind = t
		}
		item := ranked{value: v, index: out.Total}
		if w.Len() < q.Offset+limit {
			item.row = q.project(r)
			heap.Push(w, item)
		} else if w.order(item, w.rows[0]) < 0 {
			item.row = q.project(r)
			w.rows[0] = item
			heap.Fix(w, 0)
		}
		return nil
	})
	if err != nil {
		return Selection{}, err
	}
	if q.Sort != "" {
		slices.SortFunc(w.rows, w.order)
		for _, r := range w.rows[min(q.Offset, len(w.rows)):] {
			out.Records = append(out.Records, r.row)
		}
	}
	out.HasMore = out.Matched-q.Offset > len(out.Records)
	return out, ctx.Err()
}

type FieldProfile struct {
	Present  int            `json:"present"`
	Missing  int            `json:"missing"`
	Coverage float64        `json:"coverage"`
	Types    map[string]int `json:"types"`
	Sources  map[string]int `json:"sources"`
	Min      json.Number    `json:"min,omitempty"`
	Max      json.Number    `json:"max,omitempty"`
	Mean     *float64       `json:"mean,omitempty"`
}
type Profile struct {
	Records int                      `json:"records"`
	Status  map[string]int           `json:"status"`
	Scope   map[string]int           `json:"scope"`
	Fields  map[string]*FieldProfile `json:"fields"`
}

// Summarize never retains a record or lists sample values. Only JSON numbers
// contribute to the numeric range and running mean.
func Summarize(ctx context.Context, fields []string, walk Walk) (Profile, error) {
	out := Profile{Status: map[string]int{}, Scope: map[string]int{}, Fields: map[string]*FieldProfile{}}
	field := func(name string) *FieldProfile {
		p := out.Fields[name]
		if p == nil {
			p = &FieldProfile{Types: map[string]int{}, Sources: map[string]int{}}
			out.Fields[name] = p
		}
		return p
	}
	for _, name := range fields {
		field(name)
	}
	err := walk(func(r sdk.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		out.Records++
		if r.Status != "" {
			out.Status[r.Status]++
		}
		if r.Scope != "" {
			out.Scope[r.Scope]++
		}
		for k, v := range r.Fields {
			p := field(k)
			if v == nil {
				continue
			}
			p.Present++
			if e, ok := r.Provenance[k]; ok {
				p.Sources[e.Source]++
			}
			if n, ok := number(v); ok {
				f, err := n.Float64()
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return fmt.Errorf("field %q outside numeric range", k)
				}
				p.Types["number"]++
				if p.Mean == nil {
					p.Min, p.Max = n, n
					p.Mean = new(float64)
				}
				if compareNumbers(n, p.Min) < 0 {
					p.Min = n
				}
				if compareNumbers(n, p.Max) > 0 {
					p.Max = n
				}
				count := float64(p.Types["number"])
				*p.Mean = (*p.Mean)*((count-1)/count) + f/count
			} else {
				switch v.(type) {
				case string:
					p.Types["string"]++
				case bool:
					p.Types["boolean"]++
				case []any, []string:
					p.Types["array"]++
				default:
					p.Types["object"]++
				}
			}
		}
		return nil
	})
	if err != nil {
		return Profile{}, err
	}
	for _, p := range out.Fields {
		p.Missing = out.Records - p.Present
		p.Coverage = 100 * float64(p.Present) / float64(max(1, out.Records))
	}
	return out, ctx.Err()
}
