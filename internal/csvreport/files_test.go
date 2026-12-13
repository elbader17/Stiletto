package csvreport

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"stiletto/pkg/sdk"
)

var assets = fstest.MapFS{"stiletto-logo.jpeg": {Data: []byte("test logo")}}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func embedded(t *testing.T, html []byte, id string, target any) {
	t.Helper()
	_, after, ok := bytes.Cut(html, []byte(`<script type="application/json" id="`+id+`">`))
	value, _, closed := bytes.Cut(after, []byte("</script>"))
	if !ok || !closed {
		t.Fatalf("missing %s data", id)
	}
	if err := json.Unmarshal(value, target); err != nil {
		t.Fatalf("invalid %s data: %v", id, err)
	}
}

func TestExportMatchesViewer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog #1.CSV")
	records := []sdk.Record{
		{URL: "https://example.com/1", Fields: map[string]any{
			"title": "Book, \"one\"\n</script>", "source_url": "custom", "price": json.Number("1234567890123456789"),
		}},
		{URL: "https://example.com/2", Fields: map[string]any{
			"images": []string{"./images/cover.png"}, "available": false, "price": 0,
		}},
	}
	visit := func(yield func(sdk.Record) error) error {
		for _, r := range records {
			if err := yield(r); err != nil {
				return err
			}
		}
		return nil
	}
	ctx := context.Background()
	if err := Export(ctx, path, []string{"title", "optional"}, visit, assets); err != nil {
		t.Fatal(err)
	}
	csvBytes := read(t, path)
	got, err := csv.NewReader(bytes.NewReader(csvBytes)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"available", "images", "optional", "price", "source_url", "title", "_source_url"},
		{"", "", "", "1234567890123456789", "custom", records[0].Fields["title"].(string), records[0].URL},
		{"false", `["./images/cover.png"]`, "", "0", "", "", records[1].URL},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected CSV: %#v", got)
	}
	html := read(t, HTMLPath(path))
	var header []string
	var rows [][]string
	embedded(t, html, "fields", &header)
	embedded(t, html, "rows", &rows)
	if !reflect.DeepEqual(header, got[0]) || !reflect.DeepEqual(rows, got[1:]) {
		t.Fatal("viewer differs from CSV")
	}
	if !bytes.Contains(html, []byte("catalog%20%231.CSV")) {
		t.Fatal("download link does not preserve the CSV filename")
	}
	records = records[:1]
	if err := Export(ctx, path, nil, visit, fstest.MapFS{}); err == nil {
		t.Fatal("expected missing logo error")
	}
	if !bytes.Equal(read(t, path), csvBytes) || !bytes.Equal(read(t, HTMLPath(path)), html) {
		t.Fatal("failed export changed the previous files")
	}
	if err := Export(ctx, path, nil, visit, assets); err != nil {
		t.Fatal(err)
	}
	embedded(t, read(t, HTMLPath(path)), "rows", &rows)
	if len(rows) != 1 {
		t.Fatal("replacement viewer did not refresh")
	}
}

func TestViewExistingCSV(t *testing.T) {
	for _, fixture := range []struct {
		name, content string
		header        []string
		rows          [][]string
	}{
		{"empty", "", []string{}, [][]string{}},
		{"header only", "title,price\r\n", []string{"title", "price"}, [][]string{}},
		{"spreadsheet", "\ufeffname,notes\r\nMug,\"first\r\nsecond\"\r\n", []string{"name", "notes"}, [][]string{{"Mug", "first\nsecond"}}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "report.csv")
			if err := os.WriteFile(path, []byte(fixture.content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := View(context.Background(), path, assets); err != nil {
				t.Fatal(err)
			}
			html := read(t, HTMLPath(path))
			var header []string
			var rows [][]string
			embedded(t, html, "fields", &header)
			embedded(t, html, "rows", &rows)
			if !reflect.DeepEqual(header, fixture.header) || !reflect.DeepEqual(rows, fixture.rows) || string(read(t, path)) != fixture.content {
				t.Fatal("CSV import changed the data")
			}
			if err := os.WriteFile(path, []byte("title,notes\njust one field\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := View(context.Background(), path, assets); err == nil || !strings.Contains(err.Error(), "CSV row 2") {
				t.Fatalf("expected a CSV row error, got %v", err)
			}
			if !bytes.Equal(html, read(t, HTMLPath(path))) {
				t.Fatal("invalid CSV replaced the previous viewer")
			}
		})
	}
}
