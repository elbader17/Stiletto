package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestCatalogRefreshBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, status, class string
		remaining           int
	}{
		{"limited", "blocked", "Rate-limited-only", 2}, {"cookie", "held", "Held", 0}, {"policy", "disallowed", "Disallowed", 0}, {"withdrawn", "withdrawn", "Withdrawn", 0},
		{"layout", "invalid", "Unprotected", 2}, {"duplicate", "invalid", "Unprotected", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var changed atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/robots.txt" {
					if tc.name == "policy" && changed.Load() {
						fmt.Fprint(w, "User-agent: *\nDisallow: /\n")
					} else {
						fmt.Fprint(w, "User-agent: *\nAllow: /\n")
					}
					return
				}
				w.Header().Set("Content-Type", "text/html")
				if changed.Load() {
					switch tc.name {
					case "limited":
						w.WriteHeader(429)
						return
					case "cookie":
						w.Header().Set("Set-Cookie", "session=fixture")
					case "policy":
						t.Error("requested disallowed page")
					case "withdrawn":
						w.Header().Set("X-Robots-Tag", "noindex")
					case "layout":
						fmt.Fprint(w, "<section>A</section>")
						return
					case "duplicate":
						fmt.Fprint(w, "<article>A</article><article>A</article>")
						return
					}
				}
				fmt.Fprint(w, "<article>A</article><article>B</article>")
			}))
			defer srv.Close()
			ctx := context.Background()
			s := spider(t, srv.URL)
			s.Name = t.Name()
			s.Items = "article"
			s.Key = []string{"sku"}
			s.Fields = map[string]spec.Field{"sku": {CSS: "article", Required: true}}
			db := state(t, s)
			if sum := run(t, ctx, s, db, Options{Fresh: true}); sum.Changed != 2 {
				t.Fatal(sum)
			}
			changed.Store(true)
			sum := run(t, ctx, s, db, Options{Fresh: true})
			if sum.Status == "success" || sum.Changed != 0 || sum.Counts[tc.status] != 1 {
				t.Fatal(sum)
			}
			var b bytes.Buffer
			if err := db.Records(ctx, &b); err != nil || strings.Count(b.String(), "\n") != tc.remaining || tc.remaining > 0 && !strings.Contains(b.String(), "unverified") {
				t.Fatal(err, b.String())
			}
			b.Reset()
			if err := db.Coverage(ctx, &b); err != nil || !strings.Contains(b.String(), tc.class) {
				t.Fatal(err, b.String())
			}
			b.Reset()
			if err := db.Events(ctx, []string{"change"}, &b); err != nil || strings.Contains(b.String(), "deleted") {
				t.Fatal(err, b.String())
			}
		})
	}
}

func TestCatalogResolutionAndQuarantine(t *testing.T) {
	var cycle atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprintln(w, "sku,price")
		if cycle.Load() == 2 {
			fmt.Fprintln(w, "X,")
			return
		}
		if r.URL.Path == "/z.csv" {
			fmt.Fprintln(w, "X,20")
		} else {
			fmt.Fprintln(w, "X,25")
		}
		if cycle.Load() < 3 && r.URL.Path == "/a.csv" {
			fmt.Fprintln(w, "Y,12")
		}
	}))
	defer srv.Close()
	s := spider(t, srv.URL)
	s.Name = t.Name()
	s.Seeds = nil
	s.CDNSources = []spec.CDNSource{{URL: srv.URL + "/z.csv", Format: "csv"}, {URL: srv.URL + "/a.csv", Format: "csv"}}
	s.Key = []string{"sku"}
	s.Fields = map[string]spec.Field{"sku": {JSONPath: "$.sku"}, "price": {JSONPath: "$.price", Type: "number"}}
	drop := 60.0
	s.Quality = &spec.Quality{MaxDropPercent: &drop, RequiredCoverage: map[string]float64{"price": 90}}
	ctx := context.Background()
	db := state(t, s)
	for i, want := range []int{2, 0, 0, 1} {
		cycle.Store(int32(i))
		sum := run(t, ctx, s, db, Options{Fresh: true})
		if sum.Changed != want || sum.Quality == nil || sum.Quality.Duplicates != 1 {
			t.Fatal(i, sum, sum.Quality)
		}
		if i == 2 {
			if sum.Status != "partial" || len(sum.Quality.Issues) == 0 {
				t.Fatal(sum)
			}
		} else if sum.Status != "success" || sum.Quality.Conflicts != 1 {
			t.Fatal(sum)
		}
		var b bytes.Buffer
		if err := db.Records(ctx, &b); err != nil || !strings.Contains(b.String(), `"price":20`) || strings.Contains(b.String(), `"price":25`) {
			t.Fatal(i, err, b.String())
		}
		if i < 3 && strings.Count(b.String(), "\n") != 2 {
			t.Fatal("quarantine lost rows", b.String())
		}
	}
	db.ChangesOnly(true)
	var delta bytes.Buffer
	if err := db.Records(ctx, &delta); err != nil {
		t.Fatal(err)
	}
	var r sdk.Record
	if err := json.Unmarshal(delta.Bytes(), &r); err != nil || r.Change != "deleted" || r.Key == "" || len(r.Fields) != 0 {
		t.Fatal(err, delta.String())
	}
}

func TestScheduledRefresh(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		fmt.Fprint(w, "<html><h1>One</h1></html>")
	}))
	defer server.Close()
	s := spider(t, server.URL)
	s.Name = t.Name()
	s.Freshness = map[string]string{"catalog": "1d", "title": "1ms"}
	ctx := context.Background()
	db := state(t, s)
	run(t, ctx, s, db, Options{Fresh: true})
	time.Sleep(4 * time.Millisecond)
	if sum := run(t, ctx, s, db, Options{}); hits.Load() != 2 || sum.Changed != 0 || sum.Processed != 1 {
		t.Fatal(sum)
	}
}
