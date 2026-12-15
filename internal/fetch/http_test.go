package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"stiletto/pkg/sdk"
)

func TestDeclaredChallengeClosesBeforeBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Amzn-Waf-Action", "captcha")
		w.WriteHeader(http.StatusMethodNotAllowed)
		w.(http.Flusher).Flush()
		// A slow interstitial should not keep the crawler waiting for content.
		<-r.Context().Done()
	}))
	defer srv.Close()
	client, err := New("owner@example.invalid", "", 2*time.Second, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	res, err := client.Fetch(context.Background(), sdk.Request{Task: sdk.Task{URL: srv.URL}})
	if err != nil || res.Status != http.StatusMethodNotAllowed || len(res.Body) != 0 {
		t.Fatalf("challenge response: %+v, %v", res, err)
	}
}

func TestBodyLimitWithAndWithoutLength(t *testing.T) {
	data := strings.Repeat("a", 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.(http.Flusher).Flush()
		} else {
			w.Header().Set("Content-Length", "1024")
		}
		w.Write([]byte(data))
	}))
	defer srv.Close()
	client, err := New("owner@example.invalid", "", 2*time.Second, 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, path := range []string{"/known", "/stream"} {
		req := sdk.Request{Task: sdk.Task{URL: srv.URL + path}, MaxBytes: 1024}
		res, err := client.Fetch(context.Background(), req)
		if err != nil || string(res.Body) != data {
			t.Fatal(path, len(res.Body), err)
		}
		req.MaxBytes--
		if _, err = client.Fetch(context.Background(), req); err == nil || !strings.Contains(err.Error(), "exceeds byte limit") {
			t.Fatal(path, err)
		}
	}
}
