package main

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/publicsuffix"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

// The per-job queue accepts published links and scoped public index results.
// All candidates share one attempt budget, including rendered documents.
const sourceLimit = 5

type candidate struct {
	url, kind, evidence string
	priority            int
}

func dataKind(media string) string {
	ct, _, _ := mime.ParseMediaType(media)
	switch {
	case ct == "application/json" || strings.HasSuffix(ct, "+json"):
		return "JSON"
	case ct == "application/rss+xml" || ct == "application/atom+xml":
		return "Feed"
	case ct == "text/csv":
		return "CSV"
	}
	return ""
}

func (a *attempts) allowedSource(raw string, explicitFile bool) bool {
	if frontier.Origin(raw) == frontier.Origin(a.target) {
		return true
	}
	seed, _ := url.Parse(a.target)
	dest, err := url.Parse(raw)
	if err != nil || a.job.SameOriginOnly || dest.Scheme != "https" || dest.Port() != "" ||
		net.ParseIP(dest.Hostname()) != nil || dest.Hostname() == "localhost" || strings.HasSuffix(dest.Hostname(), ".localhost") {
		return false
	}
	parent, e1 := publicsuffix.EffectiveTLDPlusOne(seed.Hostname())
	other, e2 := publicsuffix.EffectiveTLDPlusOne(dest.Hostname())
	// An unrelated host needs a typed, explicitly linked file (e.g. a CDN).
	return e1 == nil && e2 == nil && (parent == other || explicitFile)
}

// Split Link fields only at a new angle-bracketed reference. MIME parsing
// handles quoted types, relation lists and parameters in any order.
var httpLink = regexp.MustCompile(`(?:^|,)\s*<([^<>]+)>((?:[^,"]|"[^"]*")*)`)

func (a *attempts) discover(raw string, doc *goquery.Document, header http.Header) []candidate {
	var out []candidate
	base := raw
	if doc != nil {
		if href, ok := doc.Find("base[href]").First().Attr("href"); ok {
			if u, err := frontier.Normalize(base, href); err == nil {
				base = u
			}
		}
	}
	add := func(parent, ref, rel, media, as, evidence string) {
		raw, err := frontier.Normalize(parent, ref)
		if err != nil || ref == "" || raw == a.target || len(out) >= 128 {
			return
		}
		rels := extract.Directives(rel)
		if rels["nofollow"] || rels["sponsored"] || rels["ugc"] {
			return
		}
		u, _ := url.Parse(raw)
		ext := strings.ToUpper(strings.TrimPrefix(path.Ext(u.Path), "."))
		kind := dataKind(media)
		explicit := rels["distribution"] || rels["alternate"] || rels["describedby"] || (rels["preload"] && as == "fetch")
		fileMatches := kind != "" && (kind == ext || kind == "Feed" && (ext == "XML" || ext == "RSS" || ext == "ATOM"))
		if !a.allowedSource(raw, explicit && fileMatches) {
			return
		}
		rank := 0
		switch {
		case rels["sitemap"] || strings.HasSuffix(strings.ToLower(u.Path), "/sitemap.xml"):
			kind, rank = "XML", 3
		case a.job.Mode != "auto" || a.noImages:
			return
		case kind != "" && explicit:
		case kind != "" && evidence == "anchor":
			rank = 1
		case (ext == "RSS" || ext == "ATOM") && (explicit || evidence == "anchor"):
			kind, rank = "Feed", 2
		case (ext == "JSON" || ext == "CSV") && (explicit || evidence == "anchor"):
			kind, rank = ext, 2
		default:
			return
		}
		if evidence == "link element" {
			switch {
			case rels["alternate"]:
				evidence = "alternate version of the page"
			case rels["preload"]:
				evidence = "data preload"
			default:
				evidence = "link on the page"
			}
		}
		out = append(out, candidate{raw, kind, evidence, rank})
	}
	for _, h := range header.Values("Link") {
		for _, part := range httpLink.FindAllStringSubmatch(h, 128) {
			if _, params, err := mime.ParseMediaType("link" + part[2]); err == nil && params["anchor"] == "" {
				add(raw, part[1], params["rel"], params["type"], params["as"], "Link header")
			}
		}
	}
	if doc == nil {
		return out
	}
	datasetFiles(doc, func(href, media string) {
		add(base, href, "distribution", media, "", "JSON-LD dataset")
	})
	doc.Find("link[href],a[href]").EachWithBreak(func(_ int, l *goquery.Selection) bool {
		source := "link element"
		if l.Is("a") {
			source = "anchor"
		}
		add(base, l.AttrOr("href", ""), l.AttrOr("rel", ""), l.AttrOr("type", ""), l.AttrOr("as", ""), source)
		return len(out) < 128
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].priority < out[j].priority })
	return out
}

func (a *attempts) sourceGateway(ctx context.Context, raw string) (*politeness.Gateway, error) {
	origin := frontier.Origin(raw)
	if origin == frontier.Origin(a.target) {
		return a.gateway, nil
	}
	if g := a.sources[origin]; g != nil {
		return g, nil
	}
	if err := a.server.resume(ctx, origin); err != nil {
		return nil, err
	}
	sp := a.spec
	sp.Seeds = []string{raw}
	if a.sources == nil {
		a.sources = make(map[string]*politeness.Gateway)
	}
	g := politeness.NewWithStatelessRobots(sp, a.fetch, a.server.db, "direct")
	a.sources[origin] = g
	return g, nil
}

func (a *attempts) trySources(ctx context.Context, candidates []candidate) (bool, error) {
	if a.tried == nil {
		a.tried = make(map[string]bool)
		a.stopped = make(map[string]bool)
	}
	for len(candidates) > 0 {
		c := candidates[0]
		candidates = candidates[1:]
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		origin := frontier.Origin(c.url)
		if len(a.tried) >= sourceLimit {
			a.emit("warn", "This URL has reached its source limit.", nil)
			break
		}
		if a.tried[c.url] || a.stopped[origin] {
			continue
		}
		a.tried[c.url] = true
		a.evidence = c.evidence
		u, _ := url.Parse(c.url)
		a.emit("attempt", fmt.Sprintf("%s · %s · %s", c.kind, u.Host, c.evidence), nil)
		a.emit("info", "Published source · "+c.url, nil)
		before := a.total
		g, err := a.sourceGateway(ctx, c.url)
		if err == nil {
			switch c.kind {
			case "XML":
				err = a.sitemap(ctx, c.url, g)
			case "Image":
				err = a.livePhoto(ctx, c.url, g)
			default:
				var more []candidate
				more, err = a.listing(ctx, c.url, g)
				candidates = append(candidates, more...)
			}
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		a.evidence = ""
		if a.brainMatched && a.total == before {
			return true, nil
		}
		if a.total > before {
			if c.kind == "Image" {
				continue
			}
			return true, nil
		}
		if errors.Is(err, sdk.ErrBlocked) || errors.Is(err, sdk.ErrSoftBlocked) || errors.Is(err, sdk.ErrRateLimited) {
			a.stopped[origin] = true
		}
		a.emit("warn", u.Host+" · "+attemptReason(err), nil)
	}
	return a.hasResults(), nil
}

func (a *attempts) listing(ctx context.Context, raw string, g *politeness.Gateway) ([]candidate, error) {
	req := sdk.Request{Task: sdk.Task{URL: raw, Kind: "listing"}}
	res, err := g.Fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	if res.Status != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d while reading data.", res.Status)
	}
	if _, err := politeness.ValidatePublic(req, res); err != nil {
		return nil, err
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	robots := strings.Join(res.Header.Values("X-Robots-Tag"), ",")
	if excluded(robots) || extract.Directives(robots)["noimageindex"] {
		return nil, errWithdrawn
	}
	err = a.consumeData(ctx, raw, res.Body, ct, robots)
	// Empty endpoints may themselves advertise another representation.
	// Do not delegate discovery to a third-party file host.
	if !a.hasResults() && !extract.Directives(robots)["nofollow"] && a.allowedSource(raw, false) {
		return a.discover(raw, nil, res.Header), err
	}
	return nil, err
}

// Choose the parser from the live response, even if the referring link
// advertised a different format.
func (a *attempts) consumeData(ctx context.Context, raw string, body []byte, ct, robots string) error {
	switch {
	case isFeedMedia(ct):
		return a.readFeed(ctx, raw, ct, body, a.noImages)
	case dataKind(ct) == "":
		return errors.New("The source returned a different format.")
	case !a.noImages && ct == "application/json" && a.zaraJSON(ctx, raw, body):
		return nil
	}
	draft := spec.Spec{Seeds: []string{raw}}
	label, err := infer(&draft, a.job, body, ct, robots)
	if err != nil || len(draft.Fields) == 0 {
		return err
	}
	if dataKind(ct) == "JSON" && draft.JSONItems == "" {
		if table := embeddedTable(body); table.JSONItems != "" {
			draft = table
			label = "Nested JSON · " + draft.JSONItems
		}
	}
	x, err := extract.Compile(draft)
	if err != nil {
		return err
	}
	result, err := x.ExtractContext(ctx, raw, body, ct, robots)
	if err != nil || result.Withdrawn {
		return err
	}
	var rows []sdk.Record
	for _, row := range result.Records {
		if len(row.Fields) == 0 || row.Fields["error"] != nil || row.Fields["errors"] != nil {
			continue
		}
		if len(row.Fields) == 1 && (row.Fields["status"] != nil || row.Fields["message"] != nil || row.Fields["count"] != nil) {
			continue
		}
		rows = append(rows, row)
	}
	a.publish(ctx, raw, ct, label, draft.JSONItems, rows)
	return nil
}

func matchesTarget(target *url.URL, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || target.RawQuery != "" && target.RawQuery != u.RawQuery {
		return false
	}
	prefix := strings.TrimSuffix(target.EscapedPath(), "/")
	return u.EscapedPath() == prefix || strings.HasPrefix(u.EscapedPath(), prefix+"/")
}

func (a *attempts) tryPublishedMaps(ctx context.Context, cause error) error {
	if a.gateway == nil || a.noFollow || errors.Is(cause, sdk.ErrDataScope) || errors.Is(cause, sdk.ErrRateLimited) {
		return cause
	}
	var maps []candidate
	for _, ref := range a.gateway.Sitemaps(a.target) {
		raw, err := frontier.Normalize("", ref)
		if err != nil || raw == a.target || !a.allowedSource(raw, false) || a.tried[raw] {
			continue
		}
		if cause != nil && frontier.Origin(raw) == frontier.Origin(a.target) {
			continue
		}
		maps = append(maps, candidate{raw, "XML", "sitemap in robots.txt", 0})
	}
	if len(maps) == 0 {
		return cause
	}
	if cause != nil {
		a.emit("warn", attemptReason(cause), nil)
	}
	if ok, err := a.trySources(ctx, maps); ok || err != nil {
		return err
	}
	return cause
}
