package core

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"stiletto/internal/spec"
)

func TestCatalogJSONPaginationAndLines(t *testing.T) {
	var broken atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /books/denied\n")
		case "/books/first", "/books/second":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/books/first" {
				fmt.Fprint(w, `{"id":1,"next":"second"}`)
			} else {
				fmt.Fprint(w, `{"id":2,"next":"/other/catalog"}`)
			}
		case "/books/more":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprintln(w, `{"id":3}`)
			if broken.Load() {
				fmt.Fprintln(w, "invalid")
			} else {
				fmt.Fprintln(w, `{"id":4}`)
			}
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name, s.Seeds, s.JSONNext = t.Name(), nil, "$.next"
	s.CDNSources = []spec.CDNSource{{URL: srv.URL + "/books/first", Format: "json"}, {URL: srv.URL + "/books/more", Format: "jsonl"}}
	s.Fields = map[string]spec.Field{"id": {JSONPath: "$.id", Type: "int", Required: true}}
	s.Key = []string{"id"}
	s.Quality = &spec.Quality{MinRecords: 4}
	ctx := context.Background()
	db := state(t, s)
	sum := run(t, ctx, s, db, Options{Fresh: true})
	if sum.Status != "success" || sum.Processed != 3 || sum.Written != 4 {
		t.Fatal(sum)
	}
	broken.Store(true)
	sum = run(t, ctx, s, db, Options{Fresh: true})
	if sum.Status != "partial" || sum.Written != 2 || sum.Quality == nil || !sum.Quality.Quarantined {
		t.Fatal(sum)
	}
	var out bytes.Buffer
	if err := db.Records(ctx, &out); err != nil || strings.Count(out.String(), "\n") != 4 || !strings.Contains(out.String(), `"id":4`) {
		t.Fatal("incomplete data replaced last good snapshot", out.String(), err)
	}
}

func TestJSONLinkBoundaries(t *testing.T) {
	t.Setenv("STILETTO_TEST_API_KEY", "test")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /denied\n")
		case "/wrong":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<h1>invalid</h1>")
		case "/lines":
			w.Header().Set("Content-Type", "application/x-ndjson")
			fmt.Fprintln(w, `{"id":1}`)
		case "/cdn", "/start", "/account", "/nofollow":
			links := map[string]string{"/cdn": "/wrong", "/start": "/denied", "/account": "/private-page", "/nofollow": "/filtered"}
			if r.URL.Path == "/nofollow" {
				w.Header().Set("X-Robots-Tag", "nofollow")
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":%q,"next":%q}`, r.URL.Path, links[r.URL.Path])
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL+"/account", srv.URL+"/start", srv.URL+"/nofollow", srv.URL+"/lines")
	s.Name, s.JSONNext = t.Name(), "$.next"
	s.Fields = map[string]spec.Field{"id": {JSONPath: "$.id"}}
	decl := spec.APIAccess{BearerEnv: "STILETTO_TEST_API_KEY", Entitlement: "test fixture"}
	s.API = map[string]spec.APIAccess{srv.URL + "/account": decl, srv.URL + "/lines": decl}
	s.CDNSources = []spec.CDNSource{{URL: srv.URL + "/cdn", Format: "json"}}
	sum := run(t, context.Background(), s, state(t, s), Options{Fresh: true})
	if sum.Written != 4 || sum.Counts["disallowed"] != 1 || sum.Counts["failed"] != 1 || sum.Counts["held"] != 1 {
		t.Fatal(sum)
	}
}
