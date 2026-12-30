package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/go-json-experiment/json/jsontext"

	"stiletto/pkg/sdk"
)

// JSONLine reads a single UTF-8 object without converting identifiers to float64.
func JSONLine(line []byte) (map[string]any, error) {
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if !jsontext.Value(line).IsValid() || d.Decode(&obj) != nil || obj == nil {
		return nil, fmt.Errorf("expected one UTF-8 JSON object with unique keys")
	}
	return obj, nil
}

// Decode one object per worker at a time. The window references the original
// bytes and has no scanner token limit. Physical lines are reported on errors.
func (x *Extractor) extractJSONLines(ctx context.Context, raw string, body []byte, robots string) (Result, error) {
	result := contentRules(Directives(robots))
	if result.Withdrawn {
		return result, nil
	}
	type line struct {
		data []byte
		num  int
	}
	window := make([]line, 0, min(512, 1+len(body)/32))
	number, offset := 0, 0
	for len(body) > 0 {
		window = window[:0]
		for len(body) > 0 && len(window) < cap(window) {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			var data []byte
			data, body, _ = bytes.Cut(body, []byte{'\n'})
			number++
			if data = bytes.Trim(data, " \t\r"); len(data) > 0 {
				window = append(window, line{data, number})
			}
		}
		err := x.batch(ctx, &result, len(window), func(j int) (sdk.Record, error) {
			l := window[j]
			obj, err := JSONLine(l.data)
			if err != nil {
				return sdk.Record{}, fmt.Errorf("JSON Lines line %d: %w", l.num, err)
			}
			row, err := x.record(raw, raw, offset+j, nil, obj, l.data)
			if err != nil {
				return sdk.Record{}, fmt.Errorf("JSON Lines line %d: %w", l.num, err)
			}
			return row, nil
		})
		if err != nil {
			return result, err
		}
		offset += len(window)
	}
	return result, ctx.Err()
}
