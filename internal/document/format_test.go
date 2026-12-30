package document

import "testing"

func TestFormatAndSampleDetection(t *testing.T) {
	for _, tt := range []struct{ media, want string }{
		{"Application/X-NDJSON; charset=UTF-8", "jsonl"},
		{"application/jsonl", "jsonl"}, {"application/ndjson", "jsonl"},
		{"application/ld+json", "json"}, {"application/vnd.catalog+json", "json"},
		{"text/ndjson-data", ""}, {"application/octet-stream", ""},
		{"application/json-private", ""}, {"text/csv; charset=utf-8", "csv"},
		{"application/xhtml+xml", "html"}, {"application/rss+xml", "xml"},
	} {
		if got := Format(tt.media); got != tt.want {
			t.Errorf("%q: %q, want %q", tt.media, got, tt.want)
		}
	}
	for _, tt := range []struct{ file, data, want string }{
		{"books.JSONL", "{}", "jsonl"}, {"export.ndjson", "{}\n{}", "jsonl"},
		{"raw.json", "incomplete", "json"}, {"raw.csv", "name\nAtlas", "csv"},
		{"blog.atom", "<feed/>", "xml"}, {"news.RSS", "<rss/>", "xml"},
		{"", "{}", "json"}, {"", "<title>Books</title>", "html"},
	} {
		if got := Format(Fixture(tt.file, []byte(tt.data))); got != tt.want {
			t.Errorf("%q: %q, want %q", tt.file, got, tt.want)
		}
	}
}
