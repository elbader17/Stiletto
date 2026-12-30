package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type runLog struct {
	requests, attempts []string
	rows               []map[string]any
	plan               map[string]any
	err                error
}

func simulate(t *testing.T, j job, replies map[string]sdk.Response) runLog {
	t.Helper()
	return simulateWithBrain(t, j, replies, nil)
}

func simulateWithBrain(t *testing.T, j job, replies map[string]sdk.Response, b *brain) runLog {
	t.Helper()
	app, _ := testServer(t)
	app.brain = b
	s := spec.Spec{Seeds: []string{j.URL}, Limits: spec.Limits{Pages: j.Pages, Bytes: 4 << 20, Timeout: 15 * time.Second}}
	var log runLog
	onEvent := func(kind, msg string, data any) {
		switch kind {
		case "attempt":
			log.attempts = append(log.attempts, msg)
		case "plan":
			log.plan = data.(map[string]any)
		case "row":
			log.rows = append(log.rows, data.(map[string]any)["fields"].(map[string]any))
		}
	}
	send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
		log.requests = append(log.requests, r.URL)
		res, ok := replies[r.URL]
		if !ok {
			t.Errorf("unexpected request to %q", r.URL)
			return sdk.Response{}, sdk.ErrScope
		}
		return res, nil
	}
	log.err = app.crawl(context.Background(), j, onEvent, s, send)
	return log
}

func response(ct, text string) sdk.Response {
	return sdk.Response{Status: 200, Header: http.Header{"Content-Type": {ct}}, Body: []byte(text)}
}

const photoSite = "https://unsplash.com/"
const photoMaps = "https://sitemaps.unsplash.com/"
const photoIndex = photoMaps + "sitemaps/searchable/es/sitemap.xml"

func photosPage(seed string) map[string]sdk.Response {
	return map[string]sdk.Response{
		photoSite + "robots.txt": plainRules("User-agent: *\nAllow: /\nSitemap: " + photoIndex + "\n"),
		seed:                     {Status: 307, Header: http.Header{"Location": {"/.within.website?redir=private"}, "Cache-Control": {"private"}}},
	}
}

func TestFallbackPhotoMap(t *testing.T) {
	seed := photoSite + "es/s/fotos/montana"
	replies := photosPage(seed)
	replies[photoMaps+"robots.txt"] = plainRules("User-agent: *\nAllow: /")
	replies[photoIndex] = response("application/xml", `<sitemapindex><sitemap><loc>https://bad.example/escape</loc></sitemap><sitemap><loc>/wrong/path</loc></sitemap><sitemap><loc>1.xml.gz</loc></sitemap></sitemapindex>`)
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write([]byte(`<urlset xmlns:image="http://www.google.com/schemas/sitemap-image/1.1"><url><loc>https://unsplash.com/es/fotos/playa-11111111111</loc><image:image><image:loc>https://images.unsplash.com/beach</image:loc></image:image></url>
	<url><loc>https://unsplash.com/es/fotos/cumbre-22222222222</loc><lastmod>2026-03-01</lastmod><image:image><image:loc>https://images.unsplash.com/high?a=0&amp;b=1</image:loc><image:caption>Montaña alta</image:caption></image:image></url></urlset>`))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	child := photoMaps + "sitemaps/searchable/es/1.xml.gz"
	replies[child] = response("application/gzip", buf.String())
	log := simulate(t, job{URL: seed, Mode: "auto", Pages: 2}, replies)
	if log.err != nil || len(log.rows) != 1 || log.rows[0]["image_url"] != "https://images.unsplash.com/high?a=0&b=1" || log.rows[0]["photo_id"] != "22222222222" || len(log.attempts) != 1 {
		t.Fatalf("%+v", log)
	}
	if !slices.Equal(log.requests, []string{photoSite + "robots.txt", seed, photoMaps + "robots.txt", photoIndex, child}) {
		t.Fatal(log.requests)
	}
}

func TestFallbackNoOverride(t *testing.T) {
	seed := photoSite + "es"
	for _, kind := range []string{"noindex", "robots", "success"} {
		t.Run(kind, func(t *testing.T) {
			replies := photosPage(seed)
			replies[seed] = response("text/html", "<title>Photos</title><figure><img src='/photo.jpg' alt='Landscape'></figure>")
			switch kind {
			case "robots":
				replies[photoSite+"robots.txt"] = plainRules("User-Agent: *\nDisallow: /es")
			case "noindex":
				replies[seed].Header.Set("X-Robots-Tag", "noindex")
			}
			log := simulate(t, job{URL: seed, Mode: "auto", Pages: 1}, replies)
			if len(log.attempts) != 0 {
				t.Fatal(log.attempts)
			}
			if kind == "success" {
				if log.err != nil || len(log.rows) != 1 || log.rows[0]["image_url"] != "https://unsplash.com/photo.jpg" {
					t.Fatalf("%+v", log)
				}
			} else if log.err == nil || len(log.rows) > 0 {
				t.Fatalf("%+v", log)
			}
		})
	}
}

func TestAlternateListing(t *testing.T) {
	const base = "https://example.org/"
	replies := map[string]sdk.Response{
		base + "robots.txt": plainRules("User-agent: *\nDisallow: /secret"),
		base: response("text/html", `<title>News</title>
		<link rel="alternate" type="application/json" href="https://other.org/a">
		<link rel="alternate" type="application/json" href="/secret">
		<link rel="alternate" type="application/json" href="/empty">
		<link rel="alternate" type="text/csv" href="/products">`),
		base + "empty":    response("application/json", "[]"),
		base + "products": response("text/csv", "name,price\nHat,20\n"),
	}
	log := simulate(t, job{URL: base, Mode: "auto", Pages: 1}, replies)
	if log.err != nil || len(log.requests) != 4 || len(log.rows) != 1 || log.rows[0]["name"] != "Hat" || log.plan["url"] != base+"products" {
		t.Fatalf("%+v", log)
	}
}

func TestZaraListing(t *testing.T) {
	const base = "https://www.zara.com/"
	const seed = base + "us/en/woman-new-in-l1180.html?v1=2546081"
	replies := map[string]sdk.Response{
		base + "robots.txt":      plainRules("User-agent: *\nAllow: /"),
		seed:                     response("text/html", `<title>Catalog</title><link rel="alternate" type="application/json" href="/us/en/live.json">`),
		base + "us/en/live.json": response("application/json", `{"productGroups":[{"elements":[{"commercialComponents":[{"kind":"Marketing","id":2},{"name":"T-shirt","id":123,"price":1500,"detail":{"colors":[{"name":"Red","id":10,"price":1340},{"name":"Blue","id":12}]}}]}]}]}`),
	}
	log := simulate(t, job{URL: seed, Mode: "auto", Pages: 1}, replies)
	if log.err != nil || len(log.rows) != 2 || log.rows[0]["price"] != "13.40" || log.rows[1]["color"] != "Blue" || log.rows[1]["price"] != "15.00" {
		t.Fatalf("%+v", log)
	}
}

func TestBrowserDynamicPublicPage(t *testing.T) {
	requireBrowser(t)
	const base = "https://example.org/"
	replies := map[string]sdk.Response{
		base + "robots.txt": plainRules("User-agent: *\nAllow: /"),
		base:                response("text/html", `<title>App</title><body><script src="/data.js"></script></body>`),
		base + "data.js":    response("application/javascript", `document.body.innerHTML="<h1>Catalog</h1><p>Loaded by JS</p>"`),
	}
	log := simulate(t, job{URL: base, Mode: "auto", Pages: 1}, replies)
	if log.err != nil || len(log.rows) != 1 || log.rows[0]["description"] != "Loaded by JS" || !strings.Contains(log.plan["label"].(string), "JavaScript") {
		t.Fatalf("%+v", log)
	}
}

func TestPrivateMap(t *testing.T) {
	res := response("application/xml", "<urlset/>")
	res.Header.Set("Vary", "Cookie")
	if _, err := mapBody(sdk.Request{}, res); !errors.Is(err, sdk.ErrDataScope) {
		t.Fatal(err)
	}
}

func TestDeniedSitesNeverSwitchCatalog(t *testing.T) {
	for _, home := range []string{"https://www.electrolux.com/", "https://www.zarahome.com/", photoSite, "https://new.example/"} {
		log := simulate(t, job{URL: home, Mode: "auto", Pages: 2}, map[string]sdk.Response{
			home + "robots.txt": {Status: 403, Body: []byte("Sitemap: https://cdn.new.example/data.xml")},
		})
		if log.err == nil || len(log.rows) > 0 || len(log.attempts) > 0 || !slices.Equal(log.requests, []string{home + "robots.txt"}) {
			t.Fatalf("%+v", log)
		}
	}
}
