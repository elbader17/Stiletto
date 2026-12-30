package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/internal/render"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

const maxRecords = 1000

var errWithdrawn = errors.New("The site excludes this content from indexing.")

func excluded(robots string) bool {
	d := extract.Directives(robots)
	return d["none"] || d["noindex"]
}

// One chain per submitted URL. Reuse its gateway for same-origin alternatives
// so scopes, crawl delays, cached policies and host stops continue to apply.
type attempts struct {
	brainCalls      int
	patternCalls    int
	searchAttempted bool
	brainStopped    bool
	brainMatched    bool
	brainSelector   string
	pagePlans       map[string]extractionPlan
	evidence        string
	server          *server
	job             job
	spec            spec.Spec
	request         sdk.Handler
	emit            emitFunc
	gateway         *politeness.Gateway
	target          string
	total           int
	sources         map[string]*politeness.Gateway
	tried           map[string]bool
	stopped         map[string]bool
	noFollow        bool
	noImages        bool
}

func (a *attempts) fetch(ctx context.Context, r sdk.Request) (sdk.Response, error) {
	r.MaxBytes = a.spec.Limits.Bytes
	if r.Kind == "sitemap" {
		r.MaxBytes = maxSitemapBytes
	}
	return a.request(ctx, r)
}

func (a *attempts) plan(raw, media, label, selector, follow string, names []string) {
	a.emit("strategy", label, names)
	plan := map[string]any{
		"url": raw, "media": media, "fields": names, "label": label,
		"selector": selector, "follow": follow,
	}
	if a.evidence != "" {
		plan["evidence"] = a.evidence
	}
	if frontier.Origin(raw) != frontier.Origin(a.target) {
		if u, err := url.Parse(raw); err == nil {
			plan["provider"] = u.Hostname()
		}
	}
	a.emit("plan", "", plan)
}

func recordNames(rows []sdk.Record) []string {
	keys := map[string]bool{}
	for _, row := range rows {
		for name := range row.Fields {
			keys[name] = true
		}
	}
	fields := make([]string, 0, len(keys))
	for name := range keys {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	return fields
}

func (a *attempts) hasResults() bool { return a.total > 0 || a.brainMatched }

func (a *attempts) publish(ctx context.Context, raw, media, label, selector string, rows []sdk.Record) bool {
	if a.scanRecords() && len(rows) > 0 {
		for i := range rows {
			if rows[i].URL == "" {
				rows[i].URL = raw
			}
		}
		if selected, how, ok := a.adapt(ctx, raw, existingGroup(rows)); ok {
			return a.sendRows(ctx, raw, media, label+" · "+how, selector, selected)
		}
		if a.brainMatched {
			return true
		}
		a.emit("warn", "Using the fields Stiletto detected.", nil)
	}
	return a.sendRows(ctx, raw, media, label, selector, rows)
}

func (a *attempts) sendRows(ctx context.Context, raw, media, label, selector string, rows []sdk.Record) bool {
	if len(rows) == 0 || ctx.Err() != nil {
		return a.brainMatched
	}
	if len(rows) > maxRecords {
		rows = rows[:maxRecords]
	}
	a.plan(raw, media, label, selector, "", recordNames(rows))
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		a.emit("row", "", map[string]any{"fields": row.Fields, "sources": row.Provenance, "url": raw})
		a.total++
	}
	if len(rows) == maxRecords {
		a.emit("warn", "Reached the 1,000-record limit.", nil)
	}
	return a.total > 0
}

func record() sdk.Record {
	return sdk.Record{Fields: map[string]any{}, Provenance: map[string]sdk.Evidence{}}
}

func field(row sdk.Record, name, value, source, selector string) {
	if value = strings.TrimSpace(value); value != "" {
		row.Fields[name] = value
		row.Provenance[name] = sdk.Evidence{Source: source, Selector: selector}
	}
}

func attemptReason(err error) string {
	switch {
	case err == nil:
		return "The page returned no records."
	case errors.Is(err, errVerification):
		return "The page requires verification."
	}
	message, _ := explain(err)
	return message
}

func titleOnly(rows []sdk.Record) bool {
	return len(rows) == 1 && len(rows[0].Fields) == 1 && rows[0].Fields["title"] != nil
}

// Re-evaluate the rendered DOM too. Both passes share the request budget.
func (a *attempts) alternateHTML(ctx context.Context, req sdk.Request, page sdk.Response, robots string, primary []sdk.Record, rendered bool) (bool, error) {
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(page.Body))
	if err != nil {
		return false, nil
	}
	tags := extract.Directives(robots + "," + extract.MetaRobots(doc))
	a.noFollow = a.noFollow || tags["nofollow"] || tags["none"]
	a.noImages = a.noImages || tags["noimageindex"]
	if a.job.Mode == "images" && a.noImages {
		return false, errWithdrawn
	}
	if a.job.Mode == "auto" && len(primary) > 0 && primary[0].Fields["price"] != nil {
		return false, nil
	}
	shell := len(primary) == 0 || titleOnly(primary)
	if a.job.Mode == "auto" && !a.noImages && a.embedded(ctx, doc) {
		return true, nil
	}
	if a.job.Mode == "auto" && a.table(ctx, doc) {
		return true, nil
	}
	if !a.noImages && a.gallery(ctx, req.URL, doc, shell) {
		return true, nil
	}
	if a.noFollow {
		return false, nil
	}
	if ok, err := a.trySources(ctx, a.discover(req.URL, doc, page.Header)); ok || err != nil {
		return ok, err
	}
	if shell && !rendered && !a.stopped[frontier.Origin(req.URL)] && doc.Find(`script[src],script:not([type]),script[type="module"],script[type="text/javascript"]`).Length() > 0 {
		return a.dynamicPage(ctx, req, page, robots, primary)
	}
	return false, nil
}

// Render only public, otherwise empty documents. The browser receives the
// response already checked by the gateway, with no direct network access.
func (a *attempts) dynamicPage(ctx context.Context, req sdk.Request, page sdk.Response, robots string, primary []sdk.Record) (bool, error) {
	a.emit("attempt", "Trying the page with JavaScript", nil)
	child, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pool := render.New(child)
	defer pool.Close()
	snapshot, err := pool.HTML(child, req.URL, page, a.gateway.Fetch, "", 15*time.Second, 4<<20, false)
	if err != nil {
		if errors.Is(err, sdk.ErrBlocked) || errors.Is(err, sdk.ErrSoftBlocked) || errors.Is(err, sdk.ErrRateLimited) || errors.Is(err, sdk.ErrDataScope) {
			return false, err
		}
		a.emit("warn", "Could not load the rendered page.", nil)
		return false, ctx.Err()
	}
	page.Body = snapshot.DOM
	if err := a.gateway.InspectRendered(ctx, req.URL, page); err != nil {
		return false, err
	}
	if _, err := politeness.ValidatePublic(req, page); err != nil {
		return false, err
	}
	robots += "," + snapshot.Robots
	draft := spec.Spec{Seeds: []string{req.URL}}
	label, err := infer(&draft, a.job, page.Body, "text/html", robots)
	if err != nil {
		return false, err
	}
	x, err := extract.Compile(draft)
	if err != nil {
		return false, err
	}
	result, err := x.ExtractContext(ctx, req.URL, page.Body, "text/html", robots)
	if err != nil {
		return false, err
	}
	if result.Withdrawn {
		return false, errWithdrawn
	}
	if rows, why, ok := a.adaptHTML(ctx, req.URL, page.Body, result.Records, draft.Items, result.NoImages); ok {
		if a.brainSelector != "" {
			draft.Items = a.brainSelector
		}
		return a.sendRows(ctx, req.URL, "text/html", "JavaScript · "+why, draft.Items, rows), nil
	}
	if a.job.Mode == "images" || draft.Items == "" && (len(result.Records) == 0 || result.Records[0].Fields["price"] == nil) {
		if ok, err := a.alternateHTML(ctx, req, page, robots, result.Records, true); ok || err != nil || a.job.Mode == "images" {
			return ok, err
		}
	}
	if titleOnly(result.Records) && (len(primary) > 0 || len(a.gateway.Sitemaps(req.URL)) > 0 || a.publisher() != "") {
		return false, nil
	}
	return a.sendRows(ctx, req.URL, "text/html", "JavaScript · "+label, draft.Items, result.Records), nil
}
