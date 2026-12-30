package workbench

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"stiletto/internal/document"
	"stiletto/internal/extract"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

const (
	MaxFixtures = 32
	MaxLimit    = 100
	MaxLinks    = 50
)

// Fixture contents are always data. The workbench cannot resolve local paths.
type Fixture struct {
	Body   string `json:"body" jsonschema:"Public sample contents as UTF-8 text. Never a path or URL to fetch."`
	URL    string `json:"url,omitempty" jsonschema:"Sample URL, absolute or relative to the first entry. Defaults to the first page seed."`
	Format string `json:"format,omitempty" jsonschema:"Use html, json, jsonl, csv, feed or sitemap. Set explicitly for CSV, JSON Lines and XML."`
	Robots string `json:"robots,omitempty" jsonschema:"Optional X-Robots-Tag directives from this response."`
	Depth  int    `json:"depth,omitempty" jsonschema:"Depth at which this page was observed. Seeds are at depth zero."`
}

type Link struct {
	URL      string `json:"url"`
	Kind     string `json:"kind"`
	Decision string `json:"decision"`
}

type Page struct {
	URL            string             `json:"url"`
	Format         string             `json:"format"`
	ExtractionOK   bool               `json:"extraction_ok" jsonschema:"Page supplied usable evidence before checking expected values and catalog quality."`
	RecordCount    int                `json:"record_count"`
	DuplicateKeys  int                `json:"duplicate_keys"`
	LinkCount      int                `json:"link_count"`
	EligibleLinks  int                `json:"eligible_links"`
	Links          []Link             `json:"links"`
	NoArchive      bool               `json:"no_archive"`
	NoImages       bool               `json:"no_images"`
	Withdrawn      bool               `json:"withdrawn"`
	EmptyConfirmed bool               `json:"empty_confirmed"`
	Coverage       map[string]float64 `json:"coverage"`
	Issues         []string           `json:"issues"`
	// Keep eligible targets separately. Rejected links can fill the visible
	// preview before the first eligible link appears.
	targets []string
}

type Preview struct {
	Page
	Records []sdk.Record `json:"records"`
	Offset  int          `json:"offset"`
	HasMore bool         `json:"has_more"`
}

func (f Fixture) Resolve(s spec.Spec) (Fixture, error) {
	var err error
	f.URL, err = s.SampleURL(f.URL)
	if err != nil {
		return f, err
	}
	if f.Depth < 0 || f.Depth > s.Limits.Depth {
		return f, fmt.Errorf("fixture depth must be between 0 and %d", s.Limits.Depth)
	}
	if int64(len(f.Body)) > s.Limits.Bytes {
		return f, fmt.Errorf("fixture exceeds limits.bytes (%d)", s.Limits.Bytes)
	}
	if _, ok := s.API[f.URL]; ok {
		if f.Format != "" && f.Format != "json" {
			return f, fmt.Errorf("api_access expects a synthetic JSON sample")
		}
		f.Format = "json"
	}
	for _, source := range s.CDNSources {
		if f.URL == source.URL {
			if f.Format != "" && f.Format != source.Format {
				return f, fmt.Errorf("CDN fixture expects %s, received %s", source.Format, f.Format)
			}
			f.Format = source.Format
		}
	}
	if f.Format == "" {
		switch {
		case slices.Contains(s.Feeds, f.URL):
			f.Format = "feed"
		case slices.Contains(s.Sitemaps, f.URL):
			f.Format = "sitemap"
		default:
			f.Format = document.Format(document.Fixture("", []byte(f.Body)))
		}
	}
	if document.Media(f.Format) == "" || f.Format == "xml" {
		return f, fmt.Errorf("expected fixture format html, json, jsonl, csv, feed or sitemap")
	}
	return f, nil
}

func PageSize(offset, limit int) (int, error) {
	if offset < 0 || limit < 0 || limit > MaxLimit {
		return 0, fmt.Errorf("use a non-negative offset and a limit from 1 to %d", MaxLimit)
	}
	if limit == 0 {
		limit = 10
	}
	return limit, nil
}

// Inspect runs the same selectors used by the engine. No result is truncated
// until after counting records and measuring coverage across the whole sample.
func Inspect(ctx context.Context, s spec.Spec, x *extract.Extractor, f Fixture, offset, limit int) (Preview, error) {
	n, err := PageSize(offset, limit)
	if err != nil {
		return Preview{}, err
	}
	f, err = f.Resolve(s)
	if err != nil {
		return Preview{}, err
	}
	page, records, err := readPage(ctx, s, x, f)
	if err != nil {
		return Preview{}, err
	}
	start := min(offset, len(records))
	end := min(start+n, len(records))
	return Preview{Page: page, Records: append([]sdk.Record{}, records[start:end]...), Offset: offset, HasMore: end < len(records)}, nil
}

func readPage(ctx context.Context, s spec.Spec, x *extract.Extractor, f Fixture) (Page, []sdk.Record, error) {
	p := Page{URL: f.URL, Format: f.Format, Issues: []string{}, Links: []Link{}, Coverage: map[string]float64{}}
	if err := ctx.Err(); err != nil {
		return p, nil, err
	}
	scope := s.Allowed()
	seen := map[string]bool{f.URL: true}
	link := func(u, kind string) {
		l := Link{URL: u, Kind: kind, Decision: "eligible"}
		switch {
		case !scope.Allows(u):
			l.Decision = "outside_scope"
		case f.Depth >= s.Limits.Depth:
			l.Decision = "depth_limit"
		case seen[u]:
			l.Decision = "duplicate"
		default:
			p.EligibleLinks++
			seen[u] = true
			if len(p.targets) < MaxLinks {
				p.targets = append(p.targets, u)
			}
		}
		p.LinkCount++
		if len(p.Links) < MaxLinks {
			p.Links = append(p.Links, l)
		}
	}
	body := []byte(f.Body)
	cdn := false
	for _, src := range s.CDNSources {
		if src.URL == f.URL {
			cdn = true
			break
		}
	}
	if f.Format == "feed" || f.Format == "sitemap" {
		tags := extract.Directives(f.Robots)
		p.NoArchive = true
		if !tags["none"] && !tags["nofollow"] {
			links, err := extract.SourcesContext(ctx, f.Format, f.URL, body)
			if err != nil {
				return p, nil, err
			}
			for _, l := range links {
				if cdn && l.Kind == "feed" {
					l.Kind = "cdn-feed"
				}
				link(l.URL, l.Kind)
			}
		}
		p.ExtractionOK = true
		return p, nil, ctx.Err()
	}
	r, err := x.ExtractContext(ctx, f.URL, body, document.Media(f.Format), f.Robots)
	if err != nil {
		return p, nil, err
	}
	p.NoArchive, p.NoImages, p.Withdrawn = r.NoArchive, r.NoImages, r.Withdrawn
	p.EmptyConfirmed = r.EmptyOK || s.Quality != nil && s.Quality.AllowEmpty
	kind := "page"
	if cdn && f.Format == "json" {
		kind = "cdn-json"
	}
	for _, u := range r.Links {
		link(u, kind)
	}
	keys := map[string]int{}
	p.RecordCount = len(r.Records)
	for i, rec := range r.Records {
		if err := ctx.Err(); err != nil {
			return p, nil, err
		}
		r.Records[i].NoImages = r.NoImages
		keys[rec.Key]++
		if keys[rec.Key] == 2 {
			p.DuplicateKeys++
		}
		for name := range rec.Fields {
			p.Coverage[name]++
		}
	}
	for name := range s.Fields {
		p.Coverage[name] = 100 * p.Coverage[name] / float64(max(1, p.RecordCount))
	}
	switch {
	case p.Withdrawn:
		p.Issues = append(p.Issues, "withdrawn by content directives")
	case p.DuplicateKeys > 0:
		p.Issues = append(p.Issues, "duplicate key within one document")
	case p.RecordCount == 0 && !p.EmptyConfirmed && p.EligibleLinks == 0:
		p.Issues = append(p.Issues, "no records matched and no eligible links")
	}
	p.ExtractionOK = len(p.Issues) == 0
	return p, r.Records, nil
}

// FormatFromPath supplies the same offline hints as dry-run, leaving inference
// to Resolve for entries whose declared format takes precedence.
func (f *Fixture) FormatFromPath(s spec.Spec, path string) {
	if f.Format != "" {
		return
	}
	raw, err := s.SampleURL(f.URL)
	if err != nil {
		return
	}
	for _, src := range s.CDNSources {
		if raw == src.URL {
			return
		}
	}
	format := document.Format(document.Fixture(path, []byte(f.Body)))
	if format == "xml" {
		if slices.Contains(s.Sitemaps, raw) || strings.Contains(f.Body, "<urlset") || strings.Contains(f.Body, "<sitemapindex") {
			format = "sitemap"
		} else {
			format = "feed"
		}
	}
	f.Format = format
}
