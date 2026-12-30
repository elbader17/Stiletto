package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

// No typed goal is required for MiniMax, even on already recognized listings.
// A rule learned by a different provider must not suppress a MiniMax request.
func TestMiniMaxAutomaticPatterns(t *testing.T) {
	for _, tc := range []struct{ kind, body string }{
		{"text/html", `<article><h2>Table</h2><span class="price">$10</span></article><article><h2>Chair</h2><span class="price">$20</span></article>`},
		{"application/json", `[{"title":"Table","price":10},{"title":"Chair","price":20}]`},
		{"text/csv", "title,price\nTable,10\nChair,20\n"},
		{"text/html", `<script type="application/json">{"page":{"items":[{"title":"Table","price":10},{"title":"Chair","price":20}]}}</script>`},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			b := &brain{}
			calls := 0
			b.mini.run = func(_ context.Context, input []byte, _ int) (modelReply, error) {
				calls++
				var data struct {
					Goal   string
					Groups []columnGroup
				}
				if json.Unmarshal(input, &data) != nil || data.Goal != "" || len(data.Groups) == 0 || strings.Contains(string(input), "Table") || strings.Contains(string(input), "Chair") {
					t.Fatal(string(input))
				}
				col := slices.Index(data.Groups[0].Columns, "title")
				return modelReply{Plan: extractionPlan{Where: -1, Fields: []columnRule{{col, "title", true}}}}, nil
			}
			j := job{Brain: "minimax", Mode: "auto"}
			for i := 1; i <= 3; i++ {
				j.RescanPatterns = i == 3
				log := brainRun(t, b, j, response(tc.kind, tc.body))
				if log.err != nil || len(log.rows) != 2 || log.rows[0]["title"] != "Table" || len(log.attempts) == 0 {
					t.Fatalf("run %d: %+v", i, log)
				}
				if i == 2 && (!strings.Contains(log.attempts[0], "Memory") || calls != 1) {
					t.Fatal(log.attempts, calls)
				}
				if i != 2 && !strings.Contains(log.attempts[0], "MiniMax · looking for patterns") {
					t.Fatal(log.attempts)
				}
			}
			if calls != 2 {
				t.Fatal(calls)
			}
		})
	}
}

func TestMiniMaxFindsPublicFeedAfterIndexFailure(t *testing.T) {
	const seed = "https://www.example.org/"
	const feed = "https://public.example.org/products.csv"
	for _, budget := range []int{1, 2} {
		app, _ := testServer(t)
		app.index = &publicIndex{}
		b := &brain{}
		app.brain = b
		var calls, events []string
		var rows []map[string]any
		client := modelClient()
		client.Transport = brainTransport(func(req *http.Request) (*http.Response, error) {
			calls = append(calls, "search")
			var data map[string]string
			if req.URL.String() != "https://api.minimax.io/v1/coding_plan/search" || req.Header.Get("Authorization") != "Bearer fixture" || json.NewDecoder(req.Body).Decode(&data) != nil || len(data) != 1 || !strings.HasPrefix(data["q"], "site:example.org ") || strings.Contains(data["q"], "fixture") {
				t.Fatal("invalid search request")
			}
			result := `{"organic":[{"link":"https://www.example.org/catalog.csv"},{"link":"https://other.example.net/products.json"},{"link":"https://public.example.org/products.csv?secret=1"},{"link":"https://public.example.org/products.csv","snippet":"archived"}],"base_resp":{"status_code":0}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(result))}, nil
		})
		b.mini.search = miniMaxSearchProvider("fixture", client)
		b.mini.run = func(_ context.Context, body []byte, _ int) (modelReply, error) {
			calls = append(calls, "patterns")
			if strings.Contains(string(body), "archived") || strings.Contains(string(body), "fresh") {
				t.Fatal("model received records")
			}
			return modelReply{Plan: extractionPlan{Where: -1, Fields: []columnRule{{1, "title", true}}}}, nil
		}
		send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
			calls = append(calls, r.Kind)
			if r.Header.Get("Authorization") != "" {
				t.Fatal("key sent with public request")
			}
			switch r.URL {
			case seed + "robots.txt":
				return sdk.Response{Status: 403}, nil
			case collectionsURL:
				return sdk.Response{}, fmt.Errorf("%w: %w", sdk.ErrTransient, io.ErrUnexpectedEOF)
			case "https://public.example.org/robots.txt":
				return plainRules(allowAll), nil
			case feed:
				return response("text/csv", "price,title\n15,fresh\n"), nil
			default:
				t.Fatalf("unexpected URL: %s", r.URL)
				return sdk.Response{}, sdk.ErrScope
			}
		}
		emit := func(kind, msg string, data any) {
			if kind == "row" {
				rows = append(rows, data.(map[string]any)["fields"].(map[string]any))
			}
			if kind != "info" {
				events = append(events, msg)
			}
		}
		j := job{URL: seed, Mode: "auto", Brain: "minimax", MiniMaxSearch: true, Calls: budget, Pages: 1}
		err := app.crawl(context.Background(), j, emit, spec.Spec{Seeds: []string{seed}}, send)
		want := []string{"robots", "index", "search", "robots", "listing"}
		if budget > 1 {
			want = append(want, "patterns")
		}
		if err != nil || !slices.Equal(calls, want) || len(rows) != 1 || rows[0]["title"] != "fresh" {
			t.Fatal(err, calls, rows, events)
		}
	}
}

func TestMiniMaxSearchScopeAndFeedback(t *testing.T) {
	const seed = "https://www.example.org/"
	app, _ := testServer(t)
	app.index = &publicIndex{}
	app.brain = &brain{}
	app.brain.mini.search = func(context.Context, string) ([]string, error) { t.Fatal("unexpected search"); return nil, nil }
	app.brain.mini.run = func(context.Context, []byte, int) (modelReply, error) {
		t.Fatal("model called without data")
		return modelReply{}, nil
	}
	for _, cfg := range []struct {
		suffix                   string
		enabled, same, published bool
	}{
		{"", false, false, false}, {"?private=1", true, false, false}, {"", true, true, false}, {"", true, false, true},
	} {
		var visible []string
		emit := func(kind, msg string, _ any) {
			if kind == "brain" {
				visible = append(visible, msg)
			}
		}
		send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
			if r.Kind == "robots" {
				return sdk.Response{Status: 403}, nil
			}
			if r.URL == collectionsURL {
				return sdk.Response{}, io.EOF
			}
			t.Fatal(r.URL)
			return sdk.Response{}, sdk.ErrScope
		}
		j := job{URL: seed + cfg.suffix, Mode: "auto", Brain: "minimax", Pages: 1, MiniMaxSearch: cfg.enabled, SameOriginOnly: cfg.same, PublishedOnly: cfg.published}
		err := app.crawl(context.Background(), j, emit, spec.Spec{Seeds: []string{j.URL}}, send)
		if !errors.Is(err, sdk.ErrBlocked) || !strings.Contains(strings.Join(visible, " "), "no public structure") {
			t.Fatal(err, visible)
		}
	}
}
