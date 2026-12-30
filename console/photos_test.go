package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestPhotoAPI(t *testing.T) {
	const key = "fake_access_key"
	const photo = `{"id":"Dwu85P9SOIk","description":"Coffee","width":2448,"height":3264,"likes":0,"user":{"name":"Alex","username":"alex"},"urls":{"regular":"https://images.unsplash.com/img?ixid=123"},"exif":{"make":"Canon","iso":100},"tags":[{"title":"cup"}]}`
	for _, tc := range []struct{ name, seed, path, result string }{
		{"home", "es", "/photos?page=1&per_page=30", "[" + photo + "," + photo + "]"},
		{"search", "es/s/fotos/cafe-frio", "/search/photos?page=1&per_page=30&query=cafe+frio", `{"results":[` + photo + `],"total_pages":1}`},
		{"photo", "photos/coffee-Dwu85P9SOIk", "/photos/Dwu85P9SOIk", photo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := testServer(t)
			s.unsplash = &unsplashClient{key: key}
			var calls, rows int
			send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				calls++
				if r.URL != unsplashAPI+tc.path || r.Header.Get("Authorization") != "Client-ID "+key || r.Kind != "api" {
					t.Fatalf("unexpected endpoint %s", r.URL)
				}
				return response("application/json", tc.result), nil
			}
			emit := func(kind, msg string, data any) {
				b, _ := json.Marshal(data)
				if strings.Contains(msg+string(b), key) {
					t.Error("leaked key")
				}
				if kind == "row" {
					rows++
					f := data.(map[string]any)["fields"].(map[string]any)
					if f["likes"] != "0" || f["exif_iso"] != "100" || f["user_name"] != "Alex" || f["tags"] != "cup" || f["image_url"] != "https://images.unsplash.com/img?ixid=123" {
						t.Fatal(f)
					}
				}
			}
			seed := photoSite + tc.seed
			if e := s.crawl(context.Background(), job{URL: seed, Mode: "unsplash-api", Pages: 2}, emit, spec.Spec{Seeds: []string{seed}}, send); e != nil || calls != 1 || rows != 1 {
				t.Fatal(e, calls, rows)
			}
		})
	}
}

// Build a real ZIP whose photo member lies outside the end-of-file block.
func testArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, e := z.Create("photos.tsv000")
	if e != nil {
		t.Fatal(e)
	}
	_, e = w.Write([]byte("photo_id\tphoto_url\tphoto_image_url\tphoto_submitted_at\tphoto_description\tstats_downloads\n" +
		"A1234567890\thttps://unsplash.com/photos/A1234567890\thttps://images.unsplash.com/1\t2020-01-01\tSandy beach\t77\n" +
		"B1234567890\thttps://unsplash.com/photos/B1234567890\thttps://images.unsplash.com/2\t2024-09-21\t\"Nature and \"\"trees\"\"\"\t0\n"))
	if e != nil {
		t.Fatal(e)
	}
	padding, e := z.CreateHeader(&zip.FileHeader{Name: "other.tsv", Method: zip.Store})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = padding.Write(make([]byte, 2*directorySize)); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	return buf.Bytes()
}

func archiveReply(t *testing.T, data []byte, r sdk.Request) sdk.Response {
	t.Helper()
	if r.URL != liteArchive || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		t.Fatal("invalid dataset request")
	}
	start, end := len(data)-directorySize, len(data)-1
	if interval := r.Header.Get("Range"); interval != "bytes=-65536" {
		if n, _ := fmt.Sscanf(interval, "bytes=%d-%d", &start, &end); n != 2 || r.Header.Get("If-Match") != "v1" {
			t.Fatal("bad range or validator", interval)
		}
	}
	if end-start+1 > int(r.MaxBytes) {
		t.Fatal("range exceeded")
	}
	return sdk.Response{Status: 206, Body: data[start : end+1], Header: http.Header{
		"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", start, end, len(data))},
		"Etag":          {"v1"}, "Last-Modified": {"Thu, 25 Jun 2026 22:29:53 GMT"},
	}}
}

func TestManualImportsAreIndependent(t *testing.T) {
	s, _ := testServer(t)
	s.unsplash = &unsplashClient{}
	seed := photoSite + "es/s/fotos/naturaleza"
	replies := photosPage(seed)
	replies[photoMaps+"robots.txt"] = sdk.Response{Status: 403}
	archive := testArchive(t)
	calls, ranges, rows := 0, 0, 0
	send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
		calls++
		if r.Kind == "api" {
			if calls != 1 || r.Header.Get("Authorization") != "Client-ID test_key" {
				t.Fatal("API call")
			}
			return sdk.Response{Status: 429, Header: http.Header{"Retry-After": {"120"}}}, nil
		}
		if r.Header.Get("Authorization") != "" {
			t.Error("key escaped API")
		}
		if res, ok := replies[r.URL]; ok {
			return res, nil
		}
		ranges++
		return archiveReply(t, archive, r), nil
	}
	emit := func(kind, msg string, data any) {
		if kind == "row" {
			rows++
			f := data.(map[string]any)["fields"].(map[string]any)
			if f["photo_id"] != "B1234567890" || f["downloads"] != "0" || f["source"] != "Unsplash Lite" || f["dataset_date"] != "2026-06-25" || f["description"] != `Nature and "trees"` {
				t.Fatal(f)
			}
		}
	}
	err := s.crawl(context.Background(), job{URL: seed, Mode: "unsplash-api", Pages: 1, accessKey: "test_key"}, emit, spec.Spec{Seeds: []string{seed}}, send)
	if err != nil || rows != 0 || ranges != 0 || calls != 1 || !s.unsplash.resume.After(time.Now()) {
		t.Fatal(err, rows, ranges, calls)
	}
	err = s.crawl(context.Background(), job{URL: seed, Mode: "unsplash-lite", Pages: 1}, emit, spec.Spec{Seeds: []string{seed}}, send)
	if err != nil || rows != 1 || ranges != 2 || calls != 3 {
		t.Fatal(err, rows, ranges, calls)
	}
	fresh := attempts{server: s, emit: emit, job: job{Mode: "auto"}, request: send}
	if err := fresh.unsplashLite(context.Background(), photoQuery{id: "B1234567890"}); err != nil || rows != 2 || ranges != 4 {
		t.Fatal(err, rows, ranges)
	}
}

func TestArchiveIdentity(t *testing.T) {
	archive := testArchive(t)
	for _, kind := range []string{"changed", "ignored range", "redirect", "wrong bytes"} {
		t.Run(kind, func(t *testing.T) {
			_, err := readPhotoTable(context.Background(), func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				res := archiveReply(t, archive, r)
				switch kind {
				case "changed":
					if r.Header.Get("If-Match") != "" {
						res.Header.Set("ETag", "v2")
					}
				case "ignored range":
					res.Status = 200
				case "redirect":
					res.Status = 302
					res.Header.Set("Location", "https://example.com")
				case "wrong bytes":
					res.Header.Set("Content-Range", "bytes 10-20/100")
				}
				return res, nil
			})
			if err == nil {
				t.Fatal("accepted invalid ZIP")
			}
		})
	}
}

func TestPhotoHTML(t *testing.T) {
	const page = "https://example.org/"
	for _, tc := range []struct{ name, mode, html, field, value string }{
		{"structured", "auto", `<script type="application/ld+json">{"@graph":[{"@type":"ImageObject","creator":{"name":"Sara"},"license":"https://example.org/license","contentUrl":"/cat.jpg","height":{"value":800}}]}</script>`, "user_name", "Sara"},
		{"srcset", "images", `<figure><picture><source srcset="/a.jpg 60w, /b.jpg 900w"><img src="data:placeholder" alt="B"></picture><figcaption>Caption</figcaption></figure><img src="/b.jpg">`, "image_url", page + "b.jpg"},
		{"lazy", "images", `<script type="application/ld+json">{invalid}</script><img data-src="/bird.jpg" src="data:image/png;base64,i"><img src="javascript:void(0)">`, "image_url", page + "bird.jpg"},
		{"social", "images", `<meta property="og:image" content="/photo.jpg"><meta property="og:image:width" content="800">`, "width", "800"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := simulate(t, job{URL: page, Mode: tc.mode, Pages: 1}, map[string]sdk.Response{page + "robots.txt": plainRules("User-agent: *\nAllow: /"), page: response("text/html", tc.html)})
			if result.err != nil || len(result.rows) != 1 || result.rows[0][tc.field] != tc.value || len(result.requests) != 2 {
				t.Fatalf("%+v", result)
			}
		})
	}
}

func TestAutoDoesNotUseManualImports(t *testing.T) {
	for _, seed := range []string{photoSite + "es", "https://unsplash.com.example.org/es"} {
		t.Run(seed, func(t *testing.T) {
			s, _ := testServer(t)
			s.unsplash = &unsplashClient{}
			var rows int
			job := job{URL: seed, Mode: "auto", Pages: 1}
			job.accessKey = "only_for_unsplash"
			s.unsplash.key = "server_key"
			err := s.crawl(context.Background(), job, func(kind, msg string, data any) {
				if kind == "row" {
					rows++
				}
			}, spec.Spec{Seeds: []string{seed}}, func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
				if r.Header.Get("Authorization") != "" || r.Kind == "dataset" || r.Kind == "api" {
					t.Fatal("unexpected source or credential")
				}
				if r.Kind == "robots" {
					return plainRules("User-agent: *\nAllow: /"), nil
				}
				return sdk.Response{Status: 307, Header: http.Header{"Location": {"/.within.website"}}}, nil
			})
			if rows != 0 || err != errVerification {
				t.Fatal(rows, err)
			}
		})
	}
}
