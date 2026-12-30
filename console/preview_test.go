package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"stiletto/pkg/sdk"
)

func previewRequest(raw string) *http.Request {
	req := httptest.NewRequest("GET", "/api/preview?url="+url.QueryEscape(raw), nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Dest", "image")
	return req
}

func TestImagePreview(t *testing.T) {
	const raw = "https://static.example.org/item.jpg?w=400&auth=a%2Fb+c"
	const jpg = "\xff\xd8\xff\xe0photo"
	for _, tt := range []struct {
		body         string
		status, want int
	}{
		{jpg, 200, 200},
		{"<h1>oops</h1>", 200, 415},
		{"<svg></svg>", 200, 415},
		{jpg, 302, 502},
		{jpg, 403, 502},
	} {
		h := servePreview(func(_ context.Context, r sdk.Request) (sdk.Response, error) {
			if r.URL != raw || len(r.Header) != 0 {
				t.Fatal("URL rewritten or request headers forwarded")
			}
			return sdk.Response{Body: []byte(tt.body), Status: tt.status, Header: http.Header{"Content-Type": {"image/jpeg"}}}, nil
		})
		w := httptest.NewRecorder()
		r := previewRequest(raw)
		r.Header.Set("Cookie", "id=browser")
		h(w, r)
		if w.Code != tt.want {
			t.Errorf("%q: got %d, want %d", tt.body, w.Code, tt.want)
		}
		if w.Code == 200 && (w.Body.String() != jpg || w.Header().Get("Content-Type") != "image/jpeg") {
			t.Fatal("lost image")
		}
	}
}

func TestPreviewBoundaries(t *testing.T) {
	h := servePreview(func(context.Context, sdk.Request) (sdk.Response, error) {
		t.Fatal("unexpected request")
		return sdk.Response{}, nil
	})
	for _, raw := range []string{"file:///x", "javascript:x", "https://u:p@example.com/image", "https://example.org:8080/x", "/relative"} {
		w := httptest.NewRecorder()
		h(w, previewRequest(raw))
		if w.Code != 400 {
			t.Fatal(raw, w.Code)
		}
	}
	for _, header := range []string{"Sec-Fetch-Site", "Sec-Fetch-Dest"} {
		w := httptest.NewRecorder()
		r := previewRequest("https://example.org/item.jpg")
		r.Header.Del(header)
		h(w, r)
		if w.Code != 403 {
			t.Fatal(header, w.Code)
		}
	}
	// Even the local app and its demo must not be reachable by the image fetcher.
	for _, address := range []string{"127.0.0.1:7331", "[::1]:80", "10.0.0.1:443", "169.254.169.254:80"} {
		if checkPublicAddress("tcp", address, nil) == nil {
			t.Fatal(address)
		}
	}
}
