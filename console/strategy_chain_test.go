package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestIndexDiscoversLiveAlternatives(t *testing.T) {
	const seed = "https://www.example.org/"
	const files = "https://files.example.org/"
	app, _ := testServer(t)
	app.index = &publicIndex{}
	// A fresh denial and a second job in the cooldown must both be able to
	// discover a live publication, without fetching the denied origin again.
	for _, sku := range []string{"chair", "lamp"} {
		var calls, attempts []string
		var rows []map[string]any
		var plan map[string]any
		emit := func(kind, msg string, data any) {
			switch kind {
			case "attempt":
				attempts = append(attempts, msg)
			case "row":
				rows = append(rows, data.(map[string]any)["fields"].(map[string]any))
			case "plan":
				plan = data.(map[string]any)
			}
		}
		request := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Fatal(r.Header)
			}
			calls = append(calls, r.Kind)
			switch r.URL {
			case seed + "robots.txt":
				return sdk.Response{Status: 403}, nil
			case collectionsURL:
				return response("application/json", `[{"id":"CC-MAIN-2026-01","cdx-api":"https://unrelated.org/"}]`), nil
			case files + "robots.txt":
				return plainRules(allowAll), nil
			case files + "products.csv":
				return response("text/csv", "sku,price\n"), nil
			case files + "feed.atom":
				return response("application/atom+xml", `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>`+sku+`</title><link rel="alternate" href="/articles/1"/><summary>Live</summary></entry></feed>`), nil
			}
			u, err := url.Parse(r.URL)
			if err != nil || r.Kind != "index" || u.Host != "index.commoncrawl.org" || u.Path != "/CC-MAIN-2026-01-index" || u.Query().Get("url") != "example.org" || u.Query().Get("fl") != "url" {
				t.Fatal(r.URL)
			}
			return response("text/plain", `{"url":"https://www.example.org/products.json"}
{"url":"https://sub.example.org.other.net/catalog.csv"}
{"url":"https://files.example.org/private.txt"}
{"url":"https://files.example.org/products.json?token=private"}
{"url":"https://files.example.org/products.csv","sku":"old"}
{"url":"https://files.example.org/feed.atom"}`), nil
		}
		app.index.next = time.Time{}
		err := app.crawl(context.Background(), job{URL: seed, Mode: "auto", Pages: 1, accessKey: "secret"}, emit, spec.Spec{Seeds: []string{seed}}, request)
		want := []string{"index", "robots", "listing", "listing"}
		if sku == "chair" {
			want = append([]string{"robots", "index"}, want...)
		}
		if err != nil || !slices.Equal(calls, want) || len(rows) != 1 || rows[0]["title"] != sku || rows[0]["href"] != files+"articles/1" || plan["url"] != files+"feed.atom" || len(attempts) != 3 {
			t.Fatal(err, calls, attempts, rows, plan)
		}
	}
}

func TestIndexPrivacy(t *testing.T) {
	s := &server{index: &publicIndex{}}
	a := &attempts{server: s, job: job{Mode: "auto"}}
	for _, target := range []string{"https://127.0.0.1/", "https://dev.local/", "https://private.example.org/", "https://example.org/?q=private", "https://example.org:9443/", "https://name:pw@example.org/", "https://shop.github.io/", "http://example.org/"} {
		a.target = target
		if a.publisher() != "" {
			t.Error(target)
		}
	}
	a.target = "https://www.example.co.uk/special/path"
	if got := a.publisher(); got != "example.co.uk" {
		t.Fatal(got)
	}
	for _, j := range []job{{Mode: "auto", SameOriginOnly: true}, {Mode: "auto", PublishedOnly: true}, {Mode: "css"}, {Mode: "links"}} {
		a.job = j
		if a.publisher() != "" {
			t.Fatal(j)
		}
	}
}

func TestHTMLAndFeedFallback(t *testing.T) {
	const seed = "https://shop.example.org/"
	for _, tc := range []struct{ name, ct, body, field, value string }{
		{"table", "text/html", `<title>Sales</title><table><tr><th>SKU</th><th>Price</th></tr><tr><td>Spring</td><td>10</td></tr></table>`, "SKU", "Spring"},
		{"rss", "application/rss+xml", `<rss><channel><item><title>News</title><link>/news</link><enclosure type="image/png" url="/photo.png"/></item></channel></rss>`, "image_url", seed + "photo.png"},
		{"atom", "application/xml", `<feed><entry><title>Reports</title><link href="/v1"/></entry></feed>`, "href", seed + "v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := simulate(t, job{URL: seed, Mode: "auto", Pages: 1}, map[string]sdk.Response{
				seed + "robots.txt": plainRules(allowAll), seed: response(tc.ct, tc.body),
			})
			if log.err != nil || len(log.rows) != 1 || log.rows[0][tc.field] != tc.value {
				t.Fatal(log)
			}
		})
	}
}

func TestDeclaredFeedAfterBrokenSource(t *testing.T) {
	home := response("text/html", `<link rel="alternate" type="application/json" href="broken"><link rel="alternate" type="application/rss+xml" href="latest">`)
	log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
		storeURL + "robots.txt": plainRules(allowAll), storeURL: home,
		storeURL + "broken": {Status: 404},
		storeURL + "latest": response("application/rss+xml", `<rss><channel><item><title>Fresh</title><link>/new</link></item></channel></rss>`),
	})
	if log.err != nil || len(log.rows) != 1 || log.rows[0]["title"] != "Fresh" || len(log.attempts) != 2 || !strings.Contains(log.attempts[1], "Feed") {
		t.Fatal(log)
	}
}

func TestIndexDoesNotIgnoreContentDirectives(t *testing.T) {
	const seed = "https://www.example.org/"
	for _, tag := range []string{"nofollow", "noindex", "none"} {
		app, _ := testServer(t)
		app.index = &publicIndex{}
		send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
			switch r.URL {
			case seed + "robots.txt":
				return plainRules(allowAll), nil
			case seed:
				return sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"text/html"}, "X-Robots-Tag": {tag}}}, nil
			default:
				t.Fatalf("unexpected %v", r)
			}
			return sdk.Response{}, sdk.ErrScope
		}
		_ = app.crawl(context.Background(), job{URL: seed, Mode: "auto", Pages: 1}, func(string, string, any) {}, spec.Spec{Seeds: []string{seed}}, send)
	}
}

func TestUnusablePrimaryDataStillFollowsPublication(t *testing.T) {
	for _, body := range []string{`{"error":"unavailable"}`, `{"items":`, `[]`} {
		page := response("application/json", body)
		page.Header.Set("Link", `</feed.xml>; rel="alternate"; type="application/rss+xml"`)
		log := simulate(t, job{URL: storeURL, Mode: "auto", Pages: 1}, map[string]sdk.Response{
			storeURL + "robots.txt": plainRules(allowAll), storeURL: page,
			storeURL + "feed.xml": response("text/csv", "name,stock\nPillow,5\n"),
		})
		if log.err != nil || len(log.attempts) != 1 || len(log.rows) != 1 || log.rows[0]["name"] != "Pillow" {
			t.Fatal(log)
		}
	}
}

func TestImageFallbackVerifiesLiveBytes(t *testing.T) {
	const seed = "https://www.example.org/"
	const cdn = "https://media.example.org/"
	app, _ := testServer(t)
	app.index = &publicIndex{id: "CC-MAIN-2026-01", expires: time.Now().Add(time.Hour)}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 440, 320))); err != nil {
		t.Fatal(err)
	}
	var calls []string
	send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
		calls = append(calls, r.Kind)
		switch r.URL {
		case seed + "robots.txt":
			return sdk.Response{Status: 403}, nil
		case cdn + "robots.txt":
			return plainRules(allowAll), nil
		case cdn + "expired.jpg":
			return response("image/jpeg", "invalid"), nil
		case cdn + "private.png":
			return sdk.Response{Status: 200, Header: http.Header{"Content-Type": {"image/png"}, "X-Robots-Tag": {"noimageindex"}}, Body: img.Bytes()}, nil
		case cdn + "chair.png", cdn + "lamp.png":
			return response("image/png", img.String()), nil
		}
		u, _ := url.Parse(r.URL)
		if r.Kind != "index" || u.Query().Get("pageSize") != "1" {
			t.Fatal(r.URL)
		}
		if !strings.Contains(strings.Join(u.Query()["filter"], " "), "mime:image") {
			return sdk.Response{Status: 504}, nil
		}
		return response("text/plain", `{"url":"https://www.example.org/denied.png"}
{"url":"https://media.example.org/expired.jpg"}
{"url":"https://media.example.org/private.png"}
{"url":"https://media.example.org/entry.csv"}
{"url":"https://media.example.org/other.png?session=private"}
{"url":"https://media.example.org/chair.png"}
{"url":"https://media.example.org/lamp.png"}`), nil
	}
	var rows []string
	emit := func(kind, msg string, data any) {
		if kind == "row" {
			f := data.(map[string]any)["fields"].(map[string]any)
			if f["width"] != "440" || f["height"] != "320" || f["format"] != "png" {
				t.Fatal(f)
			}
			rows = append(rows, f["image_url"].(string))
		}
	}
	err := app.crawl(context.Background(), job{URL: seed, Mode: "auto", Pages: 1}, emit, spec.Spec{Seeds: []string{seed}}, send)
	if err != nil || !slices.Equal(rows, []string{cdn + "chair.png", cdn + "lamp.png"}) || !slices.Equal(calls, []string{"robots", "index", "index", "robots", "image", "image", "image", "image"}) {
		t.Fatal(err, rows, calls)
	}
}
