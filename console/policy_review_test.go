package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

func TestInteractiveReviewOfPolicy403(t *testing.T) {
	const origin = "https://catalog.example.org"
	const page = origin + "/chairs"
	for _, tc := range []struct {
		name     string
		review   sdk.Response
		requests []string
		stop     string
	}{
		{"rules allow", plainRules(allowAll), []string{"robots", "page"}, ""},
		{"rules exclude path", plainRules("User-agent: *\nDisallow: /chairs"), []string{"robots"}, ""},
		{"still denied", sdk.Response{Status: 403}, []string{"robots"}, "deny"},
		{"new challenge", sdk.Response{Status: 403, Header: http.Header{"Cf-Mitigated": {"challenge"}}}, []string{"robots"}, "challenge"},
		{"unavailable", sdk.Response{Status: 503}, []string{"robots"}, "deny"},
		{"rate limit", sdk.Response{Status: 429, Header: http.Header{"Retry-After": {"7200"}}}, []string{"robots"}, "deny"},
		{"not found", sdk.Response{Status: 404}, []string{"robots"}, "deny"},
		{"redirect", sdk.Response{Status: 301, Header: http.Header{"Location": {"/elsewhere"}}}, []string{"robots"}, "deny"},
		{"not rules", plainRules("Access denied"), []string{"robots"}, "deny"},
		{"private", sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"text/plain"}, "Vary": {"Cookie"}}, Body: []byte(allowAll)}, []string{"robots"}, "deny"},
		{"retry after", sdk.Response{}, nil, "deny"},
		{"page denied", sdk.Response{}, nil, "deny"},
		{"auth required", sdk.Response{}, nil, "deny"},
		{"challenge", sdk.Response{}, nil, "challenge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			file := filepath.Join(t.TempDir(), "review.sqlite")
			db, err := store.Open(ctx, file, "test")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s := &server{db: db}
			sp := spec.Spec{Seeds: []string{page}, Limits: spec.Limits{Pages: 1, Bytes: 4 << 20}}
			var calls, events []string
			var rows int
			emit := func(kind, msg string, _ any) {
				events = append(events, msg)
				if kind == "row" {
					rows++
				}
			}
			initial := true
			send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				calls = append(calls, r.Kind)
				if initial {
					if tc.name == "page denied" && r.Kind == "robots" {
						return plainRules(allowAll), nil
					}
					deny := sdk.Response{Status: 403, Header: http.Header{}}
					switch tc.name {
					case "challenge":
						deny.Header.Set("Cf-Mitigated", "challenge")
					case "auth required":
						deny.Status = 401
					case "retry after":
						deny.Header.Set("Retry-After", "7200")
					}
					return deny, nil
				}
				if r.Kind == "robots" {
					stop, _, err := db.Host(ctx, origin)
					if err != nil || stop != "deny" || r.URL != origin+"/robots.txt" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
						t.Fatalf("bad review, stop=%q %v, request=%v", stop, err, r)
					}
					return tc.review, nil
				}
				if r.URL != page {
					t.Fatal(r.URL)
				}
				return response("text/html", "<h1>Chair</h1><p>Oak</p>"), nil
			}
			run := func() error {
				calls, events = nil, nil
				return s.crawl(ctx, job{URL: page, Mode: "auto", Pages: 1}, emit, sp, send)
			}
			if err := run(); !errors.Is(err, sdk.ErrBlocked) {
				t.Fatal(err)
			}
			initial = false
			err = run()
			if !errors.Is(err, sdk.ErrBlocked) || len(calls) > 0 || strings.Contains(strings.Join(events, " "), "No other public sources") {
				t.Fatalf("cooldown %v %v %v", err, calls, events)
			}
			if tc.name == "rules allow" {
				msg, category := explain(err)
				if category != "policy_wait" || !strings.Contains(msg, "403") || !strings.Contains(msg, "robots.txt") || !strings.Contains(msg, "again after") {
					t.Fatal(msg, category)
				}
			}
			// Age only the fixture's request event, leaving the real host budget intact.
			clock, err := sql.Open("sqlite", file)
			if err != nil {
				t.Fatal(err)
			}
			defer clock.Close()
			if _, err = clock.Exec("UPDATE events SET at=? WHERE kind='request'", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			g := politeness.NewWithStatelessRobots(sp, send, db, "direct")
			if _, err := g.Fetch(ctx, sdk.Request{Task: sdk.Task{URL: page, Kind: "page"}}); !errors.Is(err, sdk.ErrBlocked) || len(calls) > 0 {
				t.Fatal("non-interactive request released a stop", err, calls)
			}
			err = run()
			wantRows := 0
			if tc.name == "rules allow" {
				wantRows = 1
			}
			if !slices.Equal(calls, tc.requests) || rows != wantRows || (err == nil) != (wantRows > 0) {
				t.Fatalf("calls %v events %v rows %d err %v", calls, events, rows, err)
			}
			stop, _, e := db.Host(ctx, origin)
			if e != nil || stop != tc.stop {
				t.Fatal(stop, e)
			}
			if tc.stop != "" {
				if err := run(); err == nil || len(calls) != 0 {
					t.Fatalf("second review %v %v", calls, err)
				}
			}
		})
	}
}
