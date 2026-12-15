package extract

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func (x *Extractor) extractCSV(raw string, body []byte, robots string) (Result, error) {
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
	reader.ReuseRecord = true
	for i := 0; ; i++ {
		cells, err := reader.Read()
		if err == io.EOF {
			return result, nil
		}
		if err != nil {
			return result, fmt.Errorf("CSV record %d: %w", i+1, err)
		}
		for col, key := range header {
			row[key] = cells[col]
		}
		if err := x.appendRecord(&result, raw, raw, i, nil, row, nil); err != nil {
			return result, err
		}
	}
}
