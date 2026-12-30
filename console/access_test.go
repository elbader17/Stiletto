package main

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestCanonicalHome(t *testing.T) {
	const home, alias = "https://example.org/", "https://www.example.org/"
	for _, tc := range []struct {
		page, location string
		status         int
		want           string
	}{
		{home, alias + "robots.txt", 301, alias},
		{alias, "//example.org/robots.txt", 308, home},
		{home, alias + "robots.txt", 302, ""},
		{home + "catalog", alias + "robots.txt", 301, ""},
		{home + "?q=private", alias + "robots.txt", 301, ""},
		{home, alias + "robots.txt?key=private", 301, ""},
		{home, alias + "other", 301, ""},
		{home, "https://www.example.org.evil.org/robots.txt", 301, ""},
		{home, "https://user@www.example.org/robots.txt", 301, ""},
		{home, "http://www.example.org/robots.txt", 301, ""},
		{home, "https://www.example.org:444/robots.txt", 301, ""},
		{"https://co.uk/", "https://www.co.uk/robots.txt", 301, ""},
		{"https://test.example.org/", "https://www.test.example.org/robots.txt", 301, ""},
	} {
		res := sdk.Response{Status: tc.status, Header: http.Header{"Location": {tc.location}}}
		if got := canonicalHome(tc.page, tc.page+"robots.txt", res); got != tc.want {
			t.Errorf("%s via %s: got %q, want %q", tc.page, tc.location, got, tc.want)
		}
	}
}

func TestConsoleRobotsRedirect(t *testing.T) {
	const home, alias = "https://example.org/", "https://www.example.org/"
	for _, tc := range []struct {
		name        string
		robots      sdk.Response
		wantMessage string
	}{
		{"public", plainRules("User-agent: *\nAllow: /"), ""},
		{"denied", plainRules("User-agent: *\nDisallow: /"), "disallows"},
		{"unavailable", sdk.Response{Status: 503}, "www.example.org/robots.txt (HTTP 503)"},
		{"loop", sdk.Response{Status: 301, Header: http.Header{"Location": {home + "robots.txt"}}}, "in a loop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := testServer(t)
			var requests, events []string
			job := job{URL: home, Mode: "auto", Pages: 1}
			err := app.crawl(context.Background(), job, func(kind, msg string, data any) {
				events = append(events, kind)
			}, spec.Spec{Seeds: []string{home}}, func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
				requests = append(requests, req.URL)
				switch req.URL {
				case home + "robots.txt":
					return sdk.Response{Status: 301, Header: http.Header{"Location": {alias + "robots.txt"}}}, nil
				case alias + "robots.txt":
					return tc.robots, nil
				case alias:
					return sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"text/html"}}, Body: []byte("<title>Test</title>")}, nil
				default:
					t.Fatalf("unexpected target %s", req.URL)
					return sdk.Response{}, nil
				}
			})
			want := []string{home + "robots.txt", alias + "robots.txt"}
			if tc.wantMessage == "" {
				want = append(want, alias)
				if err != nil || !slices.Contains(events, "row") {
					t.Fatalf("%v: %v", events, err)
				}
			} else {
				if err == nil {
					t.Fatal("expected policy failure")
				}
				message, category := explain(err)
				if category != "robots" || !strings.Contains(message, tc.wantMessage) {
					t.Fatal(category, message)
				}
			}
			if !slices.Equal(requests, want) || !slices.Contains(events, "redirect") {
				t.Fatal(requests, events)
			}
		})
	}
}

func plainRules(text string) sdk.Response {
	return sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"text/plain; charset=utf-8"}}, Body: []byte(text)}
}

func TestStatelessPolicy(t *testing.T) {
	const seed = "https://example.org/es"
	const rules = "# Published rules\r\nUser-Agent: *\r\nDisallow: /private\r\n"
	for _, tc := range []struct {
		name, body, header, value string
		status                    int
		want                      string
	}{
		{"anonymous", rules, "Vary", "Accept-Encoding", 200, ""},
		{"strict default", rules, "", "", 200, "unusable_response"},
		{"blocked path", "User-Agent: Stiletto\nDisallow: /es", "", "", 200, "disallowed"},
		{"session", rules, "Vary", "Accept-Encoding, Cookie", 200, "unusable_response"},
		{"private", rules, "Cache-Control", "private, max-age=120", 200, "unusable_response"},
		{"authentication", rules, "WWW-Authenticate", "Basic", 200, "unusable_response"},
		{"wrong format", rules, "Content-Type", "text/html", 200, "content_type"},
		{"missing", rules, "", "", 404, "unusable_response"},
		{"empty", "", "", "", 200, "unusable_response"},
		{"other", "Please log in", "", "", 200, "unusable_response"},
		{"challenge", rules, "Cf-Mitigated", "challenge", 200, "access_block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := testServer(t)
			res := plainRules(tc.body)
			res.Status = tc.status
			res.Header.Add("Set-Cookie", "session=private")
			if tc.header != "" {
				res.Header.Set(tc.header, tc.value)
			}
			s := spec.Spec{Seeds: []string{seed}}
			requested := false
			send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
					t.Fatal("credentials sent")
				}
				if r.Kind == "robots" {
					return res, nil
				}
				requested = true
				return sdk.Response{Status: 200}, nil
			}
			g := politeness.NewWithStatelessRobots(s, send, app.db, "direct")
			if tc.name == "strict default" {
				g = politeness.New(s, send, app.db, "direct")
			}
			_, err := g.Fetch(context.Background(), sdk.Request{Task: sdk.Task{URL: seed, Kind: "page"}})
			var policy *politeness.PolicyError
			if requested != (tc.want == "") || (err == nil) != (tc.want == "") || (err != nil && (!errors.As(err, &policy) || policy.Issue.Kind != tc.want)) {
				t.Fatalf("requested=%v err=%v", requested, err)
			}
			if res.Header.Get("Set-Cookie") == "" {
				t.Fatal("original headers mutated")
			}
		})
	}
}

func TestPageAccessAfterPolicy(t *testing.T) {
	const seed = "https://example.org/es"
	for _, tc := range []struct {
		name string
		page sdk.Response
		want string
	}{
		{"verification", sdk.Response{Status: 307, Header: http.Header{"Location": {"/.within.website?token=secret"}, "Cache-Control": {"private"}}}, "verification"},
		{"cookie page", sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"text/html"}, "Set-Cookie": {"s=secret"}}}, "session"},
		{"private redirect", sdk.Response{Status: 302, Header: http.Header{"Location": {"/login?token=secret"}, "Cache-Control": {"private"}}}, "session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := testServer(t)
			var pages int
			err := app.crawl(context.Background(), job{URL: seed, Mode: "auto", Pages: 1}, func(kind, msg string, data any) {
				if kind == "row" || strings.Contains(msg, "secret") {
					t.Fatal(kind, msg)
				}
			}, spec.Spec{Seeds: []string{seed}}, func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				if r.Kind == "robots" {
					res := plainRules("User-agent: *\nAllow: /")
					res.Header.Set("Set-Cookie", "s=secret")
					return res, nil
				}
				pages++
				if r.URL != seed || r.Header.Get("Cookie") != "" {
					t.Fatalf("unexpected request %v", r)
				}
				return tc.page, nil
			})
			if err == nil {
				t.Fatal("expected rejection")
			}
			msg, category := explain(err)
			if pages != 1 || category != tc.want || strings.Contains(msg, "secret") {
				t.Fatal(pages, msg, category)
			}
		})
	}
}
