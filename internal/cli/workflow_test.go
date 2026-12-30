package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

func command(t *testing.T, code int, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	got, err := Main(context.Background(), args, strings.NewReader(""), &out, io.Discard, fstest.MapFS{"stiletto-logo.jpeg": {Data: []byte("logo")}})
	if err != nil || got != code {
		t.Fatalf("%v: code %d, %v, %s", args, got, err, out.String())
	}
	return out.String()
}
func file(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func contents(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDiscoverAndOfflineDiagnosis(t *testing.T) {
	dir := t.TempDir()
	sample := file(t, filepath.Join(dir, "fixture.html"), `<html><head><meta property="og:title" content="Book"><link rel="alternate" type="application/rss+xml" href="/news"></head><body><article><h2>Atlas</h2><span class="price-current">$42</span></article>
 <a href="https://cdn.example.invalid/books.csv">Download</a><a rel="nofollow" href="/ignore.csv">Other</a></body></html>`)
	dest := filepath.Join(dir, "discovery")
	report := command(t, 0, "discover", "https://example.invalid/", "--fixture", sample, "--contact", "team@example.invalid", "--out", dest)
	if !strings.Contains(report, "Open Graph") || !strings.Contains(report, "books.csv") || !strings.Contains(report, "RSS") || strings.Contains(report, "ignore.csv") {
		t.Fatal(report)
	}
	var draft struct {
		Spec string `json:"spec"`
	}
	if err := json.Unmarshal([]byte(report), &draft); err != nil || draft.Spec != contents(t, filepath.Join(dest, "spider.yaml")) {
		t.Fatal("expected reusable YAML in discovery report", err)
	}
	args, _ := json.Marshal(draft)
	invoke(t, "plan", string(args), 0)
	command(t, 0, "validate", filepath.Join(dest, "spider.yaml"))
	if !strings.Contains(contents(t, filepath.Join(dest, "sources.html")), "books.csv") {
		t.Fatal("missing reference")
	}
	orig := `version: 1
name: fixture
contact: team@example.invalid
seeds: [https://example.invalid/]
items: article
fields:
  title: {css: h2}
  price: {css: .product-price, required: true, type: currency}
`
	cfg := file(t, filepath.Join(dir, "spider.yaml"), orig)
	proposed := filepath.Join(dir, "suggestion.yaml")
	diagnosis := command(t, 0, "diagnose", cfg, "--fixture", sample, "--suggest", proposed)
	if !strings.Contains(diagnosis, "price-current") || contents(t, cfg) != orig {
		t.Fatal(diagnosis)
	}
	if got := command(t, 0, "dry-run", proposed, sample); !strings.Contains(got, `"price":42`) {
		t.Fatal(got)
	}
}

func TestModelProposalIsBoundedAndValidated(t *testing.T) {
	dir := t.TempDir()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("team@example.invalid")) {
			t.Error("operator identity in prompt")
		}
		answer := `{"explanation":"The title now uses a heading.","fields":{"title":{"css":"h2","type":"int"}}}`
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": answer}}}})
	}))
	defer provider.Close()
	t.Setenv("STILETTO_MODEL_URL", provider.URL)
	t.Setenv("STILETTO_MODEL", "fixture")
	t.Setenv("STILETTO_MODEL_API", "")
	t.Setenv("STILETTO_MODEL_KEY", "")
	sample := file(t, filepath.Join(dir, "fixture.html"), "<h2>Public title</h2>")
	cfg := file(t, filepath.Join(dir, "spider.yaml"), "version: 1\nname: test\ncontact: team@example.invalid\nseeds: [https://example.invalid/]\nfields: {title: {css: h1, required: true}}\n")
	proposed := filepath.Join(dir, "suggestion.yaml")
	got := command(t, 0, "diagnose", cfg, "--fixture", sample, "--ai", "--suggest", proposed)
	if !strings.Contains(got, "heading") || !strings.Contains(contents(t, proposed), "required: true") {
		t.Fatal(got)
	}
	command(t, 0, "validate", proposed)
}

func TestImageBundleAndBlockedOutput(t *testing.T) {
	t.Setenv("STILETTO_PROXY", "")
	t.Setenv("STILETTO_CONTACT", "")
	dir := t.TempDir()
	t.Setenv("STILETTO_STATE", filepath.Join(dir, "state.sqlite"))
	var requests atomic.Int32
	var limited atomic.Bool
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 12, 12))); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/robots.txt":
			fmt.Fprint(w, "User-agent: *\nDisallow: /private.png\n")
		case "/":
			if limited.Load() {
				w.WriteHeader(429)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"sku":"Lamp","images":["/a.png","/b.png","/wrong.png","/private.png","/cookie.png","/forbidden.png","/no-store.png","https://other.invalid/photo.png","/a.png","https://other.invalid/photo.png"]}`)
		case "/a.png", "/b.png", "/cookie.png", "/forbidden.png", "/no-store.png":
			if r.URL.Path == "/no-store.png" {
				w.Header().Set("Cache-Control", "public, no-store")
			}
			if r.URL.Path == "/cookie.png" {
				w.Header().Set("Set-Cookie", "private=fixture")
			}
			if r.URL.Path == "/forbidden.png" {
				w.Header().Set("X-Robots-Tag", "noarchive")
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(buf.Bytes())
		case "/wrong.png":
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(buf.Bytes())
		default:
			t.Error("unexpected request", r.URL)
		}
	}))
	defer srv.Close()
	cfg := file(t, filepath.Join(dir, "images.yaml"), fmt.Sprintf(`version: 1
name: assets
contact: team@example.invalid
seeds: [%s/]
fields:
  sku: {jsonpath: $.sku}
  images: {jsonpath: $.images, type: urls}
key: [sku]
limits: {delay: 1ms}
assets:
  images: {enabled: true, download: true, deduplicate: true, generate_thumbnails: true}
`, srv.URL))
	path := filepath.Join(dir, "catalog.csv")
	got := command(t, 0, "run", cfg, "--output", path)
	var summary struct {
		Images struct {
			Found, Downloaded, Restricted, Failed, Skipped int
			Reasons                                        map[string]int
		}
	}
	if err := json.Unmarshal([]byte(got), &summary); err != nil {
		t.Fatal(err)
	}
	stats := summary.Images
	if stats.Found != 8 || stats.Downloaded != 2 || stats.Restricted != 5 || stats.Failed != 1 || stats.Skipped != 6 || stats.Reasons["Cache-Control: no-store"] != 1 || stats.Reasons["X-Robots-Tag: noarchive"] != 1 || stats.Reasons["Outside spider scope"] != 1 {
		t.Fatal(got)
	}
	for _, folder := range []string{"images", "thumbnails"} {
		files, err := os.ReadDir(filepath.Join(dir, folder))
		if err != nil || len(files) != 1 {
			t.Fatal(files, err)
		}
	}
	before := contents(t, path)
	if strings.Contains(before, "wrong.png") || !strings.Contains(before, "./images/") {
		t.Fatal(before)
	}
	for _, suffix := range []string{".json", ".manifest.json"} {
		if !json.Valid([]byte(contents(t, filepath.Join(dir, "catalog"+suffix)))) {
			t.Fatal(suffix)
		}
	}
	coverage := command(t, 0, "coverage", cfg)
	if !strings.Contains(coverage, `"outcome":"restricted"`) || !strings.Contains(coverage, "Cache-Control: no-store") || !strings.Contains(coverage, `"egress":"direct"`) {
		t.Fatal(coverage)
	}
	n := requests.Load()
	command(t, 0, "export", cfg, "--output", path)
	for _, suffix := range []string{".manifest.json", ".html"} {
		report := contents(t, filepath.Join(dir, "catalog"+suffix))
		if !strings.Contains(report, `"restricted":5`) || !strings.Contains(report, "Cache-Control: no-store") {
			t.Fatal("missing image diagnostics", suffix)
		}
	}
	if requests.Load() != n {
		t.Fatal("export used the network")
	}
	originalHTML := contents(t, filepath.Join(dir, "catalog.html"))
	limited.Store(true)
	command(t, 3, "run", cfg, "--fresh", "--output", path)
	if contents(t, path) != before || contents(t, filepath.Join(dir, "catalog.html")) != originalHTML {
		t.Fatal("blocked crawl replaced export")
	}
	if got := command(t, 0, "export", cfg, "--changes-only"); got != "" {
		t.Fatal(got)
	}
}

func TestConfigValidation(t *testing.T) {
	prefix := "version: 1\nname: test\ncontact: team@example.invalid\nseeds: [https://example.invalid/]\nfields: {title: {css: h1}}\n"
	for _, extra := range []string{"quality: {required_coverage: {title: 101}}", "quality: {max_drop_percent: -1}", "quality: {empty_selector: '['}", "freshness: {prices: -4d}", "assets: {images: {directory: ../oops}}", "assets: {images: {formats: [svg]}}", "assets: {images: {max_size: 640MB}}"} {
		s, err := spec.Parse([]byte(prefix + extra))
		if err == nil {
			_, err = extract.Compile(s)
		}
		if err == nil {
			t.Fatal(extra)
		}
	}
}

func TestPolicyFailureDiagnosticsAndRecovery(t *testing.T) {
	t.Setenv("STILETTO_CONTACT", "")
	t.Setenv("STILETTO_PROXY", "")
	dir := t.TempDir()
	t.Setenv("STILETTO_STATE", filepath.Join(dir, "state.sqlite"))
	var policy, targets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			if policy.Add(1) <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			fmt.Fprintln(w, "User-agent: *\nAllow: /")
			return
		}
		targets.Add(1)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<h1>Catalog</h1>")
	}))
	defer srv.Close()
	cfg := file(t, filepath.Join(dir, "policy.yaml"), fmt.Sprintf(`version: 1
name: policy
contact: team@example.invalid
seeds: [%s/]
fields: {title: {css: h1}}
limits: {delay: 1ms, retries: 1}
`, srv.URL))
	first := command(t, 2, "run", cfg)
	if targets.Load() != 0 || policy.Load() != 2 {
		t.Fatal("dispatched without policy", first)
	}
	for _, report := range []string{first, command(t, 0, "diagnose", cfg), command(t, 0, "coverage", cfg)} {
		for _, want := range []string{`"kind":"http"`, `"http_status":503`, `"attempts":2`, `"recommended_action"`, srv.URL + "/robots.txt"} {
			if !strings.Contains(report, want) {
				t.Fatal(want, report)
			}
		}
	}
	resumed := command(t, 0, "run", cfg)
	if targets.Load() != 1 || strings.Contains(resumed, "robots_issues") || strings.Contains(command(t, 0, "diagnose", cfg), "robots_issues") {
		t.Fatal("stale policy failure", resumed)
	}
}
