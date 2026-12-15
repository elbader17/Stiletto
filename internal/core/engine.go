package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/net/html/charset"
	"os"
	"stiletto/internal/datascope"
	"stiletto/internal/egress"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/guard"
	"stiletto/internal/observe"
	"stiletto/internal/photo"
	"stiletto/internal/politeness"
	"stiletto/internal/render"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

type Options struct {
	Contact    string
	Fresh      bool
	Proxy      string
	PageLimit  int
	Middleware []sdk.Middleware
	Detectors  []guard.Detector
}
type Summary struct {
	RobotsIssues []sdk.RobotsIssue    `json:"robots_issues,omitempty"`
	Images       *photo.Stats         `json:"images,omitempty"`
	Quality      *store.QualityReport `json:"quality,omitempty"`
	Spider       string               `json:"spider"`
	SpecHash     string               `json:"spec_hash"`
	Processed    int                  `json:"pages_processed"`
	Written      int                  `json:"records_written"`
	Changed      int                  `json:"changed"`
	Counts       map[string]int       `json:"checkpoint"`
	Status       string               `json:"status"`
}
type Engine struct {
	tracer  trace.Tracer
	s       spec.Spec
	db      *store.DB
	x       *extract.Extractor
	scope   frontier.Scope
	gateway *politeness.Gateway
	routes  *egress.Routes
	browser *render.Pool
}

func Run(ctx context.Context, s spec.Spec, db *store.DB, opts Options) (Summary, error) {
	sum := Summary{Spider: s.Name, SpecHash: s.Hash(), Status: "failed"}
	if opts.Contact != "" {
		if e := spec.ValidateContact(opts.Contact); e != nil {
			return sum, e
		}
		s.Contact = opts.Contact
	}
	x, e := extract.Compile(s)
	if e != nil {
		return sum, e
	}
	client, e := egress.New(s, opts.Proxy)
	if e != nil {
		return sum, e
	}
	defer client.Close()
	tracer, shutdown, e := observe.Tracer(ctx)
	if e != nil {
		return sum, e
	}
	defer shutdown()
	ctx, runSpan := tracer.Start(ctx, "crawl", trace.WithAttributes(attribute.String("spider", s.Name)))
	defer runSpan.End()
	engine := Engine{tracer: tracer, s: s, db: db, x: x, scope: s.Allowed(), routes: client, browser: render.New(ctx)}
	defer engine.browser.Close()
	engine.gateway = politeness.New(s, sdk.Chain(client.Fetch, opts.Middleware...), db, client.ID(""), opts.Detectors...)
	for _, decl := range s.API {
		if os.Getenv(decl.BearerEnv) == "" {
			return sum, fmt.Errorf("missing API token environment variable %s", decl.BearerEnv)
		}
	}
	db.Configure(s)
	if db.Shared() && photo.Enabled(s) {
		return sum, fmt.Errorf("image collection needs an exclusive runner")
	}
	if e = db.Start(ctx, sum.SpecHash, s.EntryPoints(), opts.Fresh); e != nil {
		return sum, e
	}
	limit := s.Limits.Pages
	if opts.PageLimit > 0 {
		limit = min(limit, opts.PageLimit)
	}
	if e = engine.crawl(ctx, limit, &sum); e != nil {
		return sum, e
	}
	sum.Counts, e = db.Counts(ctx)
	if e != nil {
		return sum, e
	}
	switch {
	case sum.Counts["blocked"] > 0:
		sum.Status = "blocked"
	case sum.Counts["withdrawn"]+sum.Counts["disallowed"]+sum.Counts["invalid"]+sum.Counts["retry"]+sum.Counts["pending"]+sum.Counts["failed"]+sum.Counts["quarantined"]+sum.Counts["held"] > 0:
		sum.Status = "partial"
	default:
		sum.Status = "success"
	}
	if sum.Counts["pending"] == 0 {
		n, report, err := db.Finalize(ctx, sum.Status == "success")
		if err != nil {
			return sum, err
		}
		sum.Changed += n
		sum.Quality = report
		if report != nil && len(report.Issues) > 0 && sum.Status == "success" {
			sum.Status = "partial"
		}
	}
	if sum.Status == "success" && photo.Enabled(s) {
		stats, err := photo.Collect(ctx, s, db, engine.gateway, opts.Fresh)
		if err != nil {
			return sum, err
		}
		sum.Images = &stats
		if stats.Blocked {
			sum.Status = "blocked"
		}
	}
	sum.RobotsIssues, e = db.RobotsIssues(ctx)
	return sum, e
}

// crawl grants one slot per origin. Only the coordinator extends the frontier.
func (en *Engine) crawl(parent context.Context, limit int, sum *Summary) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	type result struct {
		o      store.Outcome
		err    error
		origin string
	}
	capacity := min(en.s.Limits.Workers, len(en.scope), limit)
	ready := make(chan result, capacity)
	busy := map[string]bool{}
	leases := map[string]func(){}
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
		for _, release := range leases {
			release()
		}
	}()
	for {
		for len(busy) < capacity && sum.Processed+len(busy) < limit {
			t, release, err := en.db.Claim(ctx, busy)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			origin := frontier.Origin(t.URL)
			leases[origin] = release
			busy[origin] = true
			workers.Add(1)
			go func() {
				defer workers.Done()
				o, err := en.process(ctx, t)
				ready <- result{o, err, origin}
			}()
		}
		if len(busy) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case r := <-ready:
			if r.err != nil {
				return r.err
			}
			writeCtx, span := en.tracer.Start(ctx, "checkpoint")
			changes, err := en.db.Checkpoint(writeCtx, &r.o)
			span.End()
			if err != nil {
				return err
			}
			leases[r.origin]()
			delete(leases, r.origin)
			delete(busy, r.origin)
			sum.Processed++
			sum.Written += len(r.o.Records)
			sum.Changed += changes
		}
	}
}

func (en *Engine) process(ctx context.Context, t sdk.Task) (store.Outcome, error) {
	ctx, span := en.tracer.Start(ctx, "page", trace.WithAttributes(attribute.String("origin", frontier.Origin(t.URL)), attribute.Int("depth", t.Depth)))
	defer span.End()
	o := store.Outcome{Task: t, Egress: en.routes.ID(t.URL)}
	r := sdk.Request{Task: t, Header: make(http.Header)}
	access, entitled := en.s.API[t.URL]
	if entitled {
		r.Header.Set("Authorization", "Bearer "+os.Getenv(access.BearerEnv))
	}
	conditional := false
	if !en.s.Render && !entitled {
		etag, modified, err := en.db.Validators(ctx, t.URL)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return o, err
		}
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
			conditional = true
		}
		if modified != "" {
			r.Header.Set("If-Modified-Since", modified)
			conditional = true
		}
	}
	fetchCtx, fetchSpan := en.tracer.Start(ctx, "fetch")
	res, e := en.gateway.Fetch(fetchCtx, r)
	fetchSpan.End()
	if e != nil {
		if res.Status == 401 || res.Status == 403 || res.Status == 402 {
			if ue := en.db.Audit(ctx, "scope", t.URL, datascope.Classify(res.Status, r.Header, res.Header, nil)); ue != nil {
				return o, ue
			}
		}
		if errors.Is(e, store.ErrState) {
			return o, e
		}
		return outcomeError(o, e), ctx.Err()
	}
	d, e := politeness.ValidatePublic(r, res)
	if politeness.Redirect(res.Status) && d.Class == "Unknown" && d.Reason == "non-success status" {
		next := res.Header.Get("Location")
		u, err := frontier.Normalize(t.URL, next)
		if next == "" || err != nil || u == t.URL || !en.scope.Allows(u) || t.Hops >= 8 {
			return outcomeError(o, fmt.Errorf("invalid or out-of-scope redirect")), nil
		}
		o.Status = "redirect"
		o.Links = []sdk.Task{{URL: u, Depth: t.Depth, Parent: t.URL, Kind: t.Kind, Hops: t.Hops + 1}}
		return o, nil
	}
	priorRawHash, priorHash := "", ""
	if res.Status == 304 && conditional && d.Class == "Unknown" && d.Reason == "non-success status" {
		cached, err := en.db.Cached(ctx, t.URL)
		if err != nil {
			return o, err
		}
		priorRawHash, priorHash = cached.RawHash, cached.Hash
		res.Body = cached.Body
		res.Status = 200
		res.Header.Set("Content-Type", cached.Media)
		if res.Header.Get("X-Robots-Tag") == "" {
			res.Header.Set("X-Robots-Tag", cached.Robots)
		}
		if res.Header.Get("ETag") == "" {
			res.Header.Set("ETag", cached.Etag)
		}
		if res.Header.Get("Last-Modified") == "" {
			res.Header.Set("Last-Modified", cached.Modified)
		}
		d, e = politeness.ValidatePublic(r, res)
	}
	// An entitlement applies only to this exact declared JSON API. Never traverse
	// or archive its private representation, or forward its credential to a redirect.
	if entitled && d.Class == "SessionScoped" && d.Reason == "credential-bearing request" && res.Status >= 200 && res.Status < 300 && strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "json") && json.Valid(res.Body) {
		d = datascope.Decision{Class: "OperatorEntitled", Reason: access.Entitlement}
		e = nil
	}
	if err := en.db.Audit(ctx, "scope", t.URL, d); err != nil {
		return o, err
	}
	if e != nil {
		return outcomeError(o, e), nil
	}
	media := strings.ToLower(res.Header.Get("Content-Type"))
	ct, _, _ := mime.ParseMediaType(media)
	kind, cdn := strings.CutPrefix(t.Kind, "cdn-")
	if cdn && !matchesCDNFormat(kind, ct) {
		return outcomeError(o, fmt.Errorf("CDN source expects %s, received %q", kind, ct)), nil
	}
	robots := strings.Join(res.Header.Values("X-Robots-Tag"), ",")
	o.Status = "done"
	o.Detail = d
	if kind == "sitemap" || kind == "feed" {
		if rules := extract.Directives(robots); rules["nofollow"] || rules["none"] {
			return o, nil
		}
		links, e := extract.Sources(kind, t.URL, res.Body)
		if e != nil {
			return outcomeError(o, e), nil
		}
		for i := range links {
			if links[i].Kind == "feed" {
				links[i].Kind = t.Kind
			}
		}
		o.Links = en.children(t, links)
		return o, nil
	}
	var screenshot []byte
	rawBody := res.Body
	if ct == "text/html" || ct == "application/xhtml+xml" {
		// A valid UTF-8 document can be parsed and archived from the
		// transport buffer. Other encodings still need bounded decoding.
		_, encoding, _ := charset.DetermineEncoding(res.Body, media)
		if encoding != "utf-8" || !utf8.Valid(res.Body) || len(res.Body) == 0 {
			reader, err := charset.NewReader(bytes.NewReader(res.Body), media)
			if err != nil {
				return outcomeError(o, err), nil
			}
			res.Body, err = io.ReadAll(io.LimitReader(reader, en.s.Limits.Bytes+1))
			if err != nil {
				return outcomeError(o, err), nil
			}
		}
		if int64(len(res.Body)) > en.s.Limits.Bytes {
			return outcomeError(o, fmt.Errorf("decoded document exceeds byte limit")), nil
		}
		media = "text/html; charset=utf-8"
		res.Header.Set("Content-Type", media)
		if !bytes.Equal(rawBody, res.Body) {
			if decoded, err := politeness.ValidatePublic(r, res); err != nil {
				if e = en.db.Audit(ctx, "scope", t.URL, decoded); e != nil {
					return o, e
				}
				return outcomeError(o, err), nil
			}
		}
		if en.s.Render {
			snap, err := en.browser.HTML(ctx, t.URL, res, en.gateway.Fetch, en.s.WaitFor, en.s.Limits.Timeout, en.s.Limits.Bytes, en.s.Screenshot)
			e = err
			res.Body = snap.DOM
			screenshot = snap.PNG
			robots += "," + snap.Robots
			if snap.NoArchive {
				robots += ",noarchive"
			}
			if e != nil {
				if errors.Is(e, store.ErrState) {
					return o, e
				}
				return outcomeError(o, e), ctx.Err()
			}
			if err := en.gateway.InspectRendered(ctx, t.URL, res); err != nil {
				if errors.Is(err, store.ErrState) {
					return o, err
				}
				return outcomeError(o, err), ctx.Err()
			}
			d, e = politeness.ValidatePublic(r, res)
			if e != nil {
				if ae := en.db.Audit(ctx, "scope", t.URL, d); ae != nil {
					return o, ae
				}
				return outcomeError(o, e), nil
			}
		}
	}
	_, extractSpan := en.tracer.Start(ctx, "extract")
	result, e := en.x.ExtractContext(ctx, t.URL, res.Body, media, robots)
	extractSpan.End()
	if ctx.Err() != nil {
		return o, ctx.Err()
	}
	if e != nil && cdn {
		return outcomeError(o, e), nil
	}
	hash := store.Hash(res.Body)
	contentDirectives := extract.Directives(robots)
	if !entitled && !contentDirectives["none"] && !contentDirectives["noindex"] && !contentDirectives["noarchive"] && !result.NoArchive && !strings.Contains(strings.ToLower(res.Header.Get("Cache-Control")), "no-store") {
		o.Page = &store.Page{URL: t.URL, Media: media, Body: res.Body, Robots: robots, Etag: res.Header.Get("ETag"), Modified: res.Header.Get("Last-Modified"), Egress: o.Egress, Hash: hash, Raw: rawBody, RawHash: priorRawHash, Revalidated: priorHash == hash, Screenshot: screenshot}
	}
	if e != nil {
		o.Status = "invalid"
		var policy *politeness.PolicyError
		if errors.As(e, &policy) {
			o.Policy = &policy.Issue
		}
		o.Detail = e.Error()
		return o, nil
	}
	o.Listing = true
	o.Withdraw = result.Withdrawn
	if o.Withdraw {
		o.Status = "withdrawn"
	}
	o.EmptyOK = result.EmptyOK
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for i := range result.Records {
		result.Records[i].NoImages = result.NoImages || entitled
		for k, v := range result.Records[i].Provenance {
			v.ObservedAt = now
			result.Records[i].Provenance[k] = v
		}
		result.Records[i].Status = "verified"
		result.Records[i].Scope = d.Class
		result.Records[i].BodyHash = hash
		result.Records[i].Egress = o.Egress
	}
	o.Records = result.Records
	if entitled {
		return o, nil
	}
	var links []sdk.Task
	for _, u := range result.Links {
		links = append(links, sdk.Task{URL: u, Kind: "page"})
	}
	o.Links = en.children(t, links)
	return o, nil
}
func matchesCDNFormat(format, media string) bool {
	switch format {
	case "json":
		return media == "application/json" || strings.HasSuffix(media, "+json")
	case "csv":
		return media == "text/csv"
	case "feed":
		return media == "application/xml" || media == "text/xml" || media == "application/rss+xml" || media == "application/atom+xml" || media == "application/rdf+xml"
	}
	return false
}
func (en *Engine) children(t sdk.Task, links []sdk.Task) []sdk.Task {
	if t.Depth >= en.s.Limits.Depth {
		return nil
	}
	var out []sdk.Task
	for _, link := range links {
		u, e := frontier.Normalize(t.URL, link.URL)
		if e != nil || !en.scope.Allows(u) {
			continue
		}
		link.URL = u
		link.Depth = t.Depth + 1
		link.Parent = t.URL
		out = append(out, link)
	}
	return out
}
func outcomeError(o store.Outcome, e error) store.Outcome {
	o.Status = "failed"
	switch {
	case errors.Is(e, sdk.ErrTransient):
		o.Status = "retry"
	case errors.Is(e, sdk.ErrSoftBlocked):
		o.Status = "quarantined"
	case errors.Is(e, sdk.ErrBlocked), errors.Is(e, sdk.ErrRateLimited):
		o.Status = "blocked"
	case errors.Is(e, sdk.ErrRobotsDisallowed):
		o.Status = "disallowed"
	case errors.Is(e, sdk.ErrDataScope):
		o.Status = "held"
	}
	limited := errors.Is(e, sdk.ErrRateLimited)
	o.Withdraw = o.Status == "held" || o.Status == "disallowed" || o.Status == "blocked" && !limited
	var policy *politeness.PolicyError
	if errors.As(e, &policy) {
		o.Policy = &policy.Issue
	}
	o.Detail = e.Error()
	return o
}
