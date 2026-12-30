package extract

import (
	"context"
	"errors"
	"sync/atomic"
)

// SampleLimits bounds work across pages and repeated selector probes in one
// inline tool call. Ordinary crawls, local file commands and replay opt out.
type SampleLimits struct {
	Rows   int64 `json:"rows"`
	Fields int64 `json:"field_checks"`
	Bytes  int64 `json:"expanded_bytes"`
}

var ErrSampleLimit = errors.New("sample work limit exceeded, use fewer rows, fields or shorter values")

type sampleBudget struct {
	rows, fields, bytes atomic.Int64
}

type budgetKey struct{}

func (l SampleLimits) Apply(ctx context.Context) context.Context {
	b := &sampleBudget{}
	b.rows.Store(l.Rows)
	b.fields.Store(l.Fields)
	b.bytes.Store(l.Bytes)
	return context.WithValue(ctx, budgetKey{}, b)
}

func budgetFrom(ctx context.Context) *sampleBudget {
	b, _ := ctx.Value(budgetKey{}).(*sampleBudget)
	return b
}

func (b *sampleBudget) consume(n int) bool {
	return b == nil || b.bytes.Add(-int64(n)) >= 0
}

// An input can repeat a long value, URL or selector in each output row.
// Charge those bytes before accumulating records or serializing a result.
func (b *sampleBudget) value(name string, evidenceLen int, v any) bool {
	size := len(name)*2 + evidenceLen
	switch value := v.(type) {
	case string:
		size += len(value)
	case []string:
		for _, u := range value {
			size += len(u)
		}
	default:
		size += 8
	}
	return b.consume(size)
}
