package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/internal/store"
)

func spider(t *testing.T, urls ...string) spec.Spec {
	t.Helper()
	s, e := spec.Parse([]byte("version: 1\nname: fixture\ncontact: owner@example.invalid\nseeds: [" + strings.Join(urls, ", ") + "]\nfollow: a[href]\nfields: {title: {css: h1, required: true}}\nlimits: {delay: 1ms, timeout: 10s, retries: 0}"))
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func state(t *testing.T, s spec.Spec) *store.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	if d := os.Getenv("STILETTO_TEST_POSTGRES"); d != "" {
		path = d
	}
	db, e := store.Open(context.Background(), path, s.Name)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	return db
}
func run(t *testing.T, ctx context.Context, s spec.Spec, db *store.DB, o Options) Summary {
	t.Helper()
	sum, e := Run(ctx, s, db, o)
	if e != nil {
		t.Fatal(e)
	}
	return sum
}
func TestCrawlBoundariesResumeAndRefresh(t *testing.T) {
	var mu sync.Mutex
	hits := map[string]int{}
	var unexpected atomic.Int32
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { unexpected.Add(1) }))
	defer external.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		if !strings.Contains(r.UserAgent(), "Stiletto/") || !strings.Contains(r.UserAgent(), "owner@") {
			t.Errorf("invalid identity %s", r.UserAgent())
		}
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /forbidden\n")
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprintf(w, `<h1>Public listing</h1><a href="/private">p</a><a href="/forbidden">f</a><a href="/book#info">book</a><a href="/book">duplicate</a><a href="/redirect">redir</a><a href="%s">off-site</a>`, external.URL)
		case "/book":
			w.Header().Set("ETag", `"v1"`)
			if r.Header.Get("If-None-Match") == `"v1"` {
				w.WriteHeader(304)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, "<h1>Book</h1>")
		case "/private":
			w.Header().Set("Set-Cookie", "session=SECRET")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>SECRET</h1>")
		case "/redirect":
			http.Redirect(w, r, external.URL, 302)
		default:
			t.Errorf("unexpected request to %s", r.URL)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name = t.Name()
	db := state(t, s)
	ctx := context.Background()
	got := run(t, ctx, s, db, Options{Fresh: true, PageLimit: 1})
	if got.Processed != 1 || got.Counts["pending"] != 4 {
		t.Fatal(got)
	}
	got = run(t, ctx, s, db, Options{})
	if got.Counts["done"] != 2 || got.Counts["held"] != 1 || got.Counts["disallowed"] != 1 || got.Counts["failed"] != 1 {
		t.Fatal(got)
	}
	got = run(t, ctx, s, db, Options{})
	if got.Processed != 0 {
		t.Fatal(got)
	}
	var records bytes.Buffer
	if e := db.Records(ctx, &records); e != nil {
		t.Fatal(e)
	}
	if strings.Count(records.String(), "\n") != 2 || strings.Contains(records.String(), "SECRET") {
		t.Fatal(records.String())
	}
	if _, e := db.Cached(ctx, srv.URL+"/private"); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal("held page archived", e)
	}
	got = run(t, ctx, s, db, Options{Fresh: true})
	if got.Changed != 0 || got.Written != 2 {
		t.Fatal(got)
	}
	mu.Lock()
	defer mu.Unlock()
	if hits["/forbidden"] != 0 || hits["/book"] != 2 || unexpected.Load() != 0 {
		t.Fatal(hits, unexpected.Load())
	}
	s.Follow = "a.next"
	if _, e := Run(ctx, s, db, Options{}); e == nil {
		t.Fatal("resumed a changed spec")
	}
}
func TestTerminalBlocksAreDurableAndIsolated(t *testing.T) {
	var blocked, traffic atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traffic.Add(1)
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		blocked.Add(1)
		w.Header().Set("X-Amzn-Waf-Action", "challenge")
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, "<h1>Challenge page</h1>")
	}))
	defer a.Close()
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<h1>Other origin</h1>")
	}))
	defer b.Close()
	s := spider(t, a.URL+"/a", a.URL+"/b", b.URL)
	s.Name = t.Name()
	db := state(t, s)
	sum := run(t, context.Background(), s, db, Options{Fresh: true})
	if sum.Status != "blocked" || sum.Written != 1 || sum.Counts["blocked"] != 2 || blocked.Load() != 1 {
		t.Fatal(sum, blocked.Load())
	}
	for _, fresh := range []bool{false, true} {
		sum = run(t, context.Background(), s, db, Options{Fresh: fresh})
		if sum.Status != "blocked" || traffic.Load() != 2 {
			t.Fatalf("fresh=%t contacted a blocked origin: %+v, requests=%d", fresh, sum, traffic.Load())
		}
	}
	var coverage bytes.Buffer
	if err := db.Coverage(context.Background(), &coverage); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(coverage.String(), "AWS WAF") || !strings.Contains(coverage.String(), "recommended_action") {
		t.Fatal(coverage.String())
	}
}
func TestCancelLeavesPendingTask(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			cancel()
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<h1>Resumed</h1>")
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name = t.Name()
	db := state(t, s)
	if _, e := Run(ctx, s, db, Options{Fresh: true}); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	got := run(t, context.Background(), s, db, Options{})
	if got.Changed != 1 || got.Counts["done"] != 1 {
		t.Fatal(got)
	}
}
func TestBrowserResourcesUseSharedGateway(t *testing.T) {
	if os.Getenv("STILETTO_TEST_BROWSER") == "" {
		t.Skip("set STILETTO_TEST_BROWSER to exercise installed Chromium")
	}
	var calls atomic.Int32
	var pageTime, jsTime time.Time
	var lock sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			http.NotFound(w, r)
		case "/":
			lock.Lock()
			pageTime = time.Now()
			lock.Unlock()
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<html><body><script src="/app.js"></script><img src="/ignore"></body></html>`)
		case "/app.js":
			lock.Lock()
			jsTime = time.Now()
			lock.Unlock()
			calls.Add(1)
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, `document.body.insertAdjacentHTML('beforeend','<h1 id="ready">Rendered</h1>')`)
		default:
			t.Errorf("unexpected browser request %s", r.URL)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name = t.Name()
	s.Render = true
	s.Screenshot = true
	s.WaitFor = "#ready"
	s.Limits.Delay = 25 * time.Millisecond
	db := state(t, s)
	sum := run(t, context.Background(), s, db, Options{Fresh: true})
	if sum.Written != 1 || calls.Load() != 1 {
		var log bytes.Buffer
		db.Events(context.Background(), nil, &log)
		t.Fatalf("%+v\n%s", sum, log.String())
	}
	var png, raw bytes.Buffer
	if e := db.Artifact(context.Background(), srv.URL+"/", "screenshot", &png); e != nil || !bytes.HasPrefix(png.Bytes(), []byte("\x89PNG")) {
		t.Fatal("screenshot missing", e)
	}
	if e := db.Artifact(context.Background(), srv.URL+"/", "raw", &raw); e != nil || !strings.Contains(raw.String(), "app.js") || strings.Contains(raw.String(), "Rendered") {
		t.Fatal("raw response mismatch", e)
	}
	lock.Lock()
	defer lock.Unlock()
	if jsTime.Sub(pageTime) < s.Limits.Delay {
		t.Fatal("browser bypassed budget")
	}
}

func TestDeclaredAPICredentialStaysOnExactEndpoint(t *testing.T) {
	const token = "fixture-secret"
	t.Setenv("STILETTO_TEST_API_KEY", token)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/account" {
			if r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("missing API credential")
			}
		} else if r.Header.Get("Authorization") != "" {
			t.Error("credential forwarded")
		}
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"name":"own account"}`)
	}))
	defer srv.Close()
	s := spider(t, srv.URL+"/account", srv.URL+"/public")
	s.Name = t.Name()
	s.Fields = map[string]spec.Field{"name": {JSONPath: "$.name", Required: true}}
	s.API = map[string]spec.APIAccess{srv.URL + "/account": {BearerEnv: "STILETTO_TEST_API_KEY", Entitlement: "own account fixture"}}
	db := state(t, s)
	ctx := context.Background()
	sum := run(t, ctx, s, db, Options{Fresh: true})
	if sum.Written != 2 {
		t.Fatal(sum)
	}
	var b bytes.Buffer
	db.Records(ctx, &b)
	if !strings.Contains(b.String(), "OperatorEntitled") || !strings.Contains(b.String(), "Public") {
		t.Fatal(b.String())
	}
	if _, e := db.Cached(ctx, srv.URL+"/account"); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal("entitled response archived")
	}
	b.Reset()
	db.Events(ctx, nil, &b)
	if strings.Contains(b.String(), token) {
		t.Fatal("credential entered the audit log")
	}
}
func TestEgressBudgetAndProvenance(t *testing.T) {
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<h1>Listing</h1><a href="/next">next</a>`)
	}))
	defer proxy.Close()
	t.Setenv("STILETTO_TEST_PROXY", proxy.URL)
	s := spider(t, "https://example.invalid")
	s.Seeds = []string{"http://example.invalid/"}
	s.Name = t.Name()
	s.Egress = map[string]spec.Exit{"http://example.invalid": {ID: "test-exit", Provider: "fixture", ProxyEnv: "STILETTO_TEST_PROXY", Requests: 2, UnitMicros: 10}}
	db := state(t, s)
	sum := run(t, context.Background(), s, db, Options{Fresh: true})
	if calls.Load() != 2 || sum.Counts["failed"] != 1 {
		t.Fatal(sum, calls.Load())
	}
	var b bytes.Buffer
	db.Records(context.Background(), &b)
	if !strings.Contains(b.String(), `"egress":"test-exit"`) {
		t.Fatal(b.String())
	}
}

func TestRobotsRevalidationBeforeDispatch(t *testing.T) {
	var reads, pages atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/robots.txt" {
			if r.URL.Path == "/c" {
				t.Error("requested a newly disallowed page")
			}
			pages.Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>Catalog</h1>")
			return
		}
		switch reads.Add(1) {
		case 1:
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", `"one"`)
			fmt.Fprint(w, "User-agent: *\nAllow: /\n")
		case 2:
			if r.Header.Get("If-None-Match") != `"one"` {
				t.Error("missing policy validator")
			}
			w.WriteHeader(http.StatusNotModified)
		case 3:
			if r.Header.Get("If-None-Match") != `"one"` {
				t.Error("304 lost the previous policy validator")
			}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("ETag", `"two"`)
			fmt.Fprint(w, "User-agent: *\nDisallow: /c\n")
		case 4:
			if r.Header.Get("If-None-Match") != "" {
				t.Error("retained a no-store validator")
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL+"/a", srv.URL+"/b", srv.URL+"/c", srv.URL+"/d")
	s.Name = t.Name()
	s.Limits.Retries = 0
	got := run(t, context.Background(), s, state(t, s), Options{Fresh: true})
	if len(got.RobotsIssues) != 2 || got.RobotsIssues[0].Kind != "disallowed" || got.RobotsIssues[1].HTTPStatus != 503 {
		t.Fatal(got.RobotsIssues)
	}
	if got.Written != 2 || got.Counts["disallowed"] != 1 || got.Counts["retry"] != 1 || pages.Load() != 2 || reads.Load() != 4 {
		t.Fatal(got, reads.Load(), pages.Load())
	}
}

func TestPublishedFeedPagination(t *testing.T) {
	var second, articles, forbidden atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /off-limits\n")
		case "/news":
			w.Header().Set("Content-Type", "application/atom+xml")
			fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom" xml:base="/catalog/"><link rel="next" href="page2"/><entry><link href="book"/></entry></feed>`)
		case "/catalog/page2":
			second.Add(1)
			w.Header().Set("Content-Type", "application/rss+xml")
			fmt.Fprint(w, `<rss xmlns:atom="http://www.w3.org/2005/Atom"><channel><atom:link rel="next" href="/news"/><item><link>/catalog/book</link></item><item><link>/off-limits</link></item></channel></rss>`)
		case "/catalog/book":
			articles.Add(1)
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>Book</h1>")
		default:
			forbidden.Add(1)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL+"/news")
	s.Name = t.Name()
	s.Feeds, s.Seeds = s.Seeds, nil
	s.Limits.Depth = 4
	sum := run(t, context.Background(), s, state(t, s), Options{Fresh: true})
	if sum.Written != 1 || sum.Counts["disallowed"] != 1 || second.Load() != 1 || articles.Load() != 1 || forbidden.Load() != 0 {
		t.Fatal(sum, second.Load(), articles.Load(), forbidden.Load())
	}
}

func TestUnusableRobotsResponseStopsPage(t *testing.T) {
	for _, tt := range []struct {
		name          string
		status        int
		header, value string
	}{
		{"unexpected 304", http.StatusNotModified, "ETag", `"unknown"`},
		{"JSON status page", http.StatusOK, "Content-Type", "application/json"},
		{"cookie on missing policy", http.StatusNotFound, "Set-Cookie", "session=fixture"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var pages atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/robots.txt" {
					pages.Add(1)
					return
				}
				w.Header().Set(tt.header, tt.value)
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			s := spider(t, srv.URL)
			s.Name = strings.ReplaceAll(t.Name(), "/", "-")
			db := state(t, s)
			sum := run(t, context.Background(), s, db, Options{Fresh: true})
			if len(sum.RobotsIssues) != 1 || sum.RobotsIssues[0].Kind == "disallowed" || sum.RobotsIssues[0].HTTPStatus != tt.status {
				t.Fatal(sum.RobotsIssues)
			}
			var report bytes.Buffer
			if err := db.Coverage(context.Background(), &report); err != nil || !strings.Contains(report.String(), "Policy unavailable") || !strings.Contains(report.String(), "robots_issue") {
				t.Fatal(err, report.String())
			}
			if pages.Load() != 0 || sum.Counts["disallowed"] != 1 {
				t.Fatal(sum, pages.Load())
			}
		})
	}
}

func TestCDNSourceTypesAndScope(t *testing.T) {
	var unexpected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /pub/hidden")
		case "/pub/catalog":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"title":"Published JSON"}`)
		case "/pub/csv":
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			fmt.Fprint(w, "title\nPublished CSV\n")
		case "/pub/feed":
			w.Header().Set("Content-Type", "application/atom+xml")
			fmt.Fprint(w, `<feed><link rel="next" href="next"/><entry><link href="article"/></entry><entry><link href="hidden"/></entry><entry><link href="/neighbor/other"/></entry></feed>`)
		case "/pub/next", "/pub/html":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>Unexpected HTML</h1>")
		case "/pub/article":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>Published article</h1>")
		case "/pub/private":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "private")
			fmt.Fprint(w, `{"title":"Private data"}`)
		default:
			unexpected.Add(1)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name = t.Name()
	s.Seeds = nil
	s.CDNSources = []spec.CDNSource{
		{URL: srv.URL + "/pub/catalog", Format: "json"}, {URL: srv.URL + "/pub/csv", Format: "csv"},
		{URL: srv.URL + "/pub/feed", Format: "feed"}, {URL: srv.URL + "/pub/html", Format: "json"},
		{URL: srv.URL + "/pub/private", Format: "json"},
	}
	s.Fields = map[string]spec.Field{"title": {JSONPath: "$.title"}, "headline": {CSS: "h1"}}
	ctx := context.Background()
	db := state(t, s)
	sum := run(t, ctx, s, db, Options{Fresh: true})
	if sum.Written != 3 || sum.Counts["disallowed"] != 1 || sum.Counts["failed"] != 2 || sum.Counts["held"] != 1 || unexpected.Load() != 0 {
		t.Fatal(sum, unexpected.Load())
	}
	var records bytes.Buffer
	if err := db.Records(ctx, &records); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"Published JSON", "Published CSV", "Published article", srv.URL + "/pub/csv"} {
		if !strings.Contains(records.String(), v) {
			t.Fatal(records.String())
		}
	}
	if sum = run(t, ctx, s, db, Options{}); sum.Processed != 0 {
		t.Fatal(sum)
	}
}

func TestCDNChallengeStopsOrigin(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/a" {
			t.Errorf("unexpected CDN request %s", r.URL.Path)
		}
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Seeds = nil
	s.Name = t.Name()
	s.CDNSources = []spec.CDNSource{{URL: srv.URL + "/a", Format: "json"}, {URL: srv.URL + "/b", Format: "json"}}
	db := state(t, s)
	for _, fresh := range []bool{true, false, true} {
		sum := run(t, context.Background(), s, db, Options{Fresh: fresh})
		if sum.Status != "blocked" || sum.Written != 0 || requests.Load() != 2 {
			t.Fatal(sum, requests.Load())
		}
	}
}
