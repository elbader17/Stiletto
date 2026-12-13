package fetch

import (
	"context"
	"net/http"
	"net/http/httptest"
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
