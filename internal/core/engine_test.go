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
	var blocked atomic.Int32
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		blocked.Add(1)
		w.Header().Set("cf-mitigated", "challenge")
		w.WriteHeader(403)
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
