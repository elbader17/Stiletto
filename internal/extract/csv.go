package extract

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"stiletto/pkg/sdk"
)

func (x *Extractor) extractCSV(ctx context.Context, raw string, body []byte, robots string) (Result, error) {
	directives := Directives(robots)
	result := Result{NoArchive: directives["noarchive"] || directives["noindex"] || directives["none"]}
	result.NoImages = directives["noimageindex"]
	if directives["none"] || directives["noindex"] {
		result.Withdrawn = true
		return result, nil
	}

	data := bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
	if !utf8.Valid(data) {
		return result, fmt.Errorf("CSV catalog must be UTF-8")
	}
	if strings.HasPrefix(http.DetectContentType(data), "text/html") {
		return result, fmt.Errorf("expected a CSV catalog, received HTML")
	}
	reader := csv.NewReader(bytes.NewReader(data))
	header, err := reader.Read()
	if err == io.EOF {
		return result, fmt.Errorf("CSV catalog needs a header row")
	}
	if err != nil {
		return result, fmt.Errorf("CSV header: %w", err)
	}
	row := make(map[string]any, len(header))
	for _, key := range header {
		if _, found := row[key]; found || strings.TrimSpace(key) == "" {
			return result, fmt.Errorf("duplicate or empty CSV column %q", key)
		}
		row[key] = nil
	}
	// The CSV decoder reuses its cell slice. Copy values into a bounded
	// window of reusable maps, then finish that window before refilling it.
	reader.ReuseRecord = true
	size := max(1, min(512, 8192/len(header)))
	if cap(x.slots) == 1 || size < 2*minRowsPerWorker {
		size = 1
	}
	rows := []map[string]any{row}
	for offset := 0; ; offset += size {
		var readErr error
		n := 0
		for ; n < size; n++ {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			var cells []string
			cells, readErr = reader.Read()
			if readErr != nil {
				break
			}
			if n == len(rows) {
				rows = append(rows, make(map[string]any, len(header)))
			}
			for col, key := range header {
				rows[n][key] = cells[col]
			}
		}
		if err := x.batch(ctx, &result, n, func(j int) (sdk.Record, error) {
			return x.record(raw, raw, offset+j, nil, rows[j], nil)
		}); err != nil {
			return result, err
		}
		if readErr == io.EOF {
			return result, nil
		}
		if readErr != nil {
			return result, fmt.Errorf("CSV record %d: %w", offset+n+1, readErr)
		}
	}
}
