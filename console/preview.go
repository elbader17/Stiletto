package main

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"time"

	"stiletto/internal/fetch"
	"stiletto/pkg/sdk"
)

// Other sites may use arbitrary CDNs. Keep them outside the browser's CSP,
// and apply the same address checks as the scraper, without the demo exception.
func previewHandler(contact string) http.HandlerFunc {
	client, err := fetch.NewWithDialer(contact, "", 10*time.Second, 8<<20, &net.Dialer{Control: checkPublicAddress})
	if err != nil {
		panic(err)
	}
	return servePreview(client.Fetch)
}

func servePreview(get sdk.Handler) http.HandlerFunc {
	slots := make(chan struct{}, 4)
	return func(w http.ResponseWriter, r *http.Request) {
		// Only the local console may embed previews. Never forward the browser's
		// cookies, referrer, credentials or other headers to the image host.
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" || r.Header.Get("Sec-Fetch-Dest") != "image" {
			http.Error(w, "Origin not allowed", http.StatusForbidden)
			return
		}
		raw := r.URL.Query().Get("url")
		u, err := url.Parse(raw)
		if err != nil || len(raw) > 8192 || u.Hostname() == "" || u.User != nil ||
			(u.Scheme != "https" && u.Scheme != "http") ||
			(u.Port() != "" && u.Port() != "443" && u.Port() != "80") {
			http.Error(w, "Invalid image URL", http.StatusBadRequest)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-r.Context().Done():
			return
		}
		// Use one hop and preserve the signed query string verbatim.
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		res, err := get(ctx, sdk.Request{Task: sdk.Task{URL: raw, Kind: "preview"}})
		if err != nil || res.Status != http.StatusOK || excluded(res.Header.Get("X-Robots-Tag")) {
			http.Error(w, "Image unavailable", http.StatusBadGateway)
			return
		}
		// Never serve markup from scraped URLs on the console's origin.
		kind := http.DetectContentType(res.Body)
		switch kind {
		case "image/jpeg", "image/png", "image/gif", "image/webp", "image/bmp":
		default:
			if len(res.Body) < 12 || string(res.Body[4:12]) != "ftypavif" {
				http.Error(w, "Unsupported format", http.StatusUnsupportedMediaType)
				return
			}
			kind = "image/avif"
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Write(res.Body)
	}
}
