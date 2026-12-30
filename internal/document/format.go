// Package document keeps fixture detection and publisher media types in sync.
package document

import (
	"encoding/json"
	"mime"
	"path/filepath"
	"strings"
)

// Format returns the extraction format, ignoring media type parameters.
func Format(media string) string {
	ct, _, _ := mime.ParseMediaType(media)
	switch ct {
	case "application/jsonl", "application/x-ndjson", "application/ndjson":
		return "jsonl"
	case "text/csv":
		return "csv"
	case "application/json":
		return "json"
	case "text/html", "application/xhtml+xml":
		return "html"
	case "application/xml", "text/xml", "application/rss+xml", "application/atom+xml", "application/rdf+xml":
		return "xml"
	}
	if strings.HasSuffix(ct, "+json") {
		return "json"
	}
	return ""
}

// Media returns a representative content type for an offline sample.
func Media(format string) string {
	switch format {
	case "html":
		return "text/html"
	case "csv":
		return "text/csv"
	case "json":
		return "application/json"
	case "jsonl":
		return "application/x-ndjson"
	case "xml", "feed", "sitemap":
		return "application/xml"
	}
	return ""
}

func Fixture(path string, body []byte) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".csv":
		return Media("csv")
	case ".jsonl", ".ndjson":
		return Media("jsonl")
	case ".json":
		return Media("json")
	case ".xml", ".rss", ".atom":
		return Media("xml")
	}
	if json.Valid(body) {
		return Media("json")
	}
	return Media("html")
}
