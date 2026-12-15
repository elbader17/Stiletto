package cli

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"gopkg.in/yaml.v3"
	"stiletto/internal/csvreport"
	"stiletto/internal/egress"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

type reference struct {
	Kind     string `json:"kind"`
	URL      string `json:"url"`
	Evidence string `json:"evidence"`
}

func discover(ctx context.Context, args []string, out, stderr io.Writer, assets fs.FS) error {
	if len(args) == 0 {
		return fmt.Errorf("discover needs a URL")
	}
	f := flag.NewFlagSet("discover", flag.ContinueOnError)
	f.SetOutput(stderr)
	contact := f.String("contact", os.Getenv("STILETTO_CONTACT"), "operator contact")
	dir := f.String("out", "", "new report directory")
	fixture := f.String("fixture", "", "inspect a local sample")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "name": "discovered", "seeds": []string{args[0]}, "contact": *contact, "fields": map[string]spec.Field{"title": {CSS: "title"}}})
	s, err := spec.Parse(raw)
	if err != nil {
		return err
	}
	u := s.Seeds[0]
	var body []byte
	var ct, robots string
	var maps []string
	if *fixture != "" {
		body, err = os.ReadFile(*fixture)
		if err != nil {
			return err
		}
		ct = media(*fixture, body)
		if strings.EqualFold(filepath.Ext(*fixture), ".xml") {
			ct = "application/xml"
		}
	} else {
		tmp, err := os.MkdirTemp("", "stiletto-discovery-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		db, err := store.Open(ctx, filepath.Join(tmp, "state.sqlite"), s.Name)
		if err != nil {
			return err
		}
		defer db.Close()
		client, err := egress.New(s, os.Getenv("STILETTO_PROXY"))
		if err != nil {
			return err
		}
		defer client.Close()
		g := politeness.New(s, client.Fetch, db, client.ID(""))
		req := sdk.Request{Task: sdk.Task{URL: u, Kind: "discovery"}}
		res, err := g.Fetch(ctx, req)
		if err != nil {
			return err
		}
		if _, err = politeness.ValidatePublic(req, res); err != nil {
			return err
		}
		body = res.Body
		ct = res.Header.Get("Content-Type")
		robots = strings.Join(res.Header.Values("X-Robots-Tag"), ",")
		maps = g.Sitemaps(u)
	}
	if int64(len(body)) > s.Limits.Bytes {
		return fmt.Errorf("discovery sample exceeds the byte limit")
	}
	refs, err := inspect(&s, body, ct, robots, maps)
	if err != nil {
		return err
	}
	x, err := extract.Compile(s)
	if err != nil {
		return err
	}
	report := map[string]any{"sources": refs, "proposal": s}
	if len(s.Seeds) > 0 {
		sample, err := x.Extract(u, body, ct, robots)
		if err != nil {
			return fmt.Errorf("could not validate the draft against the sample: %w", err)
		}
		report["sample_records"] = len(sample.Records)
	}
	proposal, err := yaml.Marshal(s)
	if err != nil {
		return err
	}
	if *dir != "" {
		if _, e := os.Lstat(*dir); !os.IsNotExist(e) {
			return fmt.Errorf("choose a new output directory")
		}
		if err = os.MkdirAll(filepath.Dir(*dir), 0755); err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(filepath.Dir(*dir), ".stiletto-discover-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err = os.WriteFile(filepath.Join(tmp, "spider.yaml"), proposal, 0600); err != nil {
			return err
		}
		err = csvreport.Export(ctx, filepath.Join(tmp, "sources.csv"), []string{"kind", "evidence"}, func(yield func(sdk.Record) error) error {
			for _, ref := range refs {
				if e := yield(sdk.Record{URL: ref.URL, Fields: map[string]any{"kind": ref.Kind, "evidence": ref.Evidence}}); e != nil {
					return e
				}
			}
			return nil
		}, assets)
		if err != nil {
			return err
		}
		if err = os.Rename(tmp, *dir); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(report)
}

func inspect(s *spec.Spec, body []byte, ct, robots string, maps []string) ([]reference, error) {
	base := s.Seeds[0]
	var refs []reference
	seen := map[reference]bool{}
	add := func(kind, raw, evidence string) {
		if raw == "" || len(refs) >= 500 {
			return
		}
		u, e := frontier.Normalize(base, raw)
		if e != nil {
			return
		}
		r := reference{kind, u, evidence}
		if !seen[r] {
			refs = append(refs, r)
			seen[r] = true
		}
	}
	d, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	tags := extract.Directives(robots + "," + extract.MetaRobots(d))
	if tags["none"] || tags["noindex"] {
		return nil, fmt.Errorf("discovery suppressed by content directives")
	}
	switch {
	case strings.Contains(ct, "json"):
		add("JSON", base, "published document")
		var data any
		if err := json.Unmarshal(body, &data); err != nil {
			return nil, err
		}
		if obj, ok := data.(map[string]any); ok {
			arrays := []string{}
			for k, v := range obj {
				if _, ok := v.([]any); ok {
					arrays = append(arrays, k)
				}
			}
			if len(arrays) != 1 {
				arrays = []string{"products", "items", "data", "results", "records"}
			}
			for _, name := range arrays {
				if list, ok := obj[name].([]any); ok {
					quoted, _ := json.Marshal(name)
					s.JSONItems = "$[" + string(quoted) + "][*]"
					data = list
					break
				}
			}
		}
		if list, ok := data.([]any); ok {
			if s.JSONItems == "" {
				s.JSONItems = "$[*]"
			}
			if len(list) > 0 {
				data = list[0]
			}
		}
		var names []string
		if obj, ok := data.(map[string]any); ok {
			for name, v := range obj {
				switch v.(type) {
				case string, float64, bool:
					names = append(names, name)
				}
			}
			sort.Strings(names)
		}
		s.Fields = columnFields(names)
	case strings.Contains(ct, "csv"):
		add("CSV", base, "published document")
		names, e := csv.NewReader(bytes.NewReader(bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf}))).Read()
		if e != nil {
			return nil, e
		}
		s.Fields = columnFields(names)
	case strings.Contains(ct, "xml") && !strings.Contains(ct, "xhtml"):
		add("XML", base, "published document")
		if d.Find("urlset,sitemapindex").Length() > 0 {
			s.Sitemaps = s.Seeds
		} else {
			s.Feeds = s.Seeds
		}
		s.Seeds = nil
		s.Fields = map[string]spec.Field{"title": {CSS: "h1"}}
	default:
		add("HTML", base, "published document")
		if err := inferHTML(s, d, body, ct, robots, tags); err != nil {
			return nil, err
		}
		if d.Find("script[type='application/ld+json']").Length() > 0 {
			add("JSON-LD", base, "embedded structured data")
		}
		if d.Find("[itemprop],[itemscope]").Length() > 0 {
			add("Microdata", base, "item properties")
		}
		if d.Find("meta[property^='og:']").Length() > 0 {
			add("Open Graph", base, "page metadata")
		}
		if !tags["nofollow"] {
			if href, ok := d.Find("base[href]").First().Attr("href"); ok {
				if b, e := frontier.Normalize(base, href); e == nil {
					base = b
				}
			}
			d.Find("a[href],link[href]").Each(func(_ int, a *goquery.Selection) {
				href, _ := a.Attr("href")
				rel := strings.ToLower(a.AttrOr("rel", ""))
				if extract.Directives(rel)["nofollow"] {
					return
				}
				path := strings.ToLower(strings.SplitN(href, "?", 2)[0])
				typ := strings.ToLower(a.AttrOr("type", ""))
				switch {
				case strings.Contains(rel, "service-desc") || strings.Contains(rel, "service-doc"):
					add("API documentation", href, rel)
				case strings.Contains(rel, "sitemap") || strings.HasSuffix(path, "sitemap.xml"):
					add("Sitemap", href, "published link")
				case strings.Contains(typ, "rss") || strings.HasSuffix(path, ".rss"):
					add("RSS", href, "published feed")
				case strings.Contains(typ, "atom") || strings.HasSuffix(path, ".atom"):
					add("Atom", href, "published feed")
				case strings.Contains(typ, "json") || strings.HasSuffix(path, ".json"):
					add("JSON", href, "published data link")
				case strings.Contains(typ, "csv") || strings.HasSuffix(path, ".csv"):
					add("CSV", href, "published data link")
				case strings.HasSuffix(path, ".xml"):
					add("XML", href, "published data link")
				}
			})
		}
	}
	if !tags["nofollow"] {
		for _, u := range maps {
			add("Sitemap", u, "robots.txt")
		}
	}
	return refs, nil
}

func columnFields(names []string) map[string]spec.Field {
	fields := map[string]spec.Field{}
	for _, name := range names {
		if len(fields) >= 40 {
			break
		}
		if strings.TrimSpace(name) != "" {
			quoted, _ := json.Marshal(name)
			fields[name] = spec.Field{JSONPath: "$[" + string(quoted) + "]"}
		}
	}
	if len(fields) == 0 {
		fields["value"] = spec.Field{JSONPath: "$"}
	}
	return fields
}
