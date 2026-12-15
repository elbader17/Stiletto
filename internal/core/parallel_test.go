package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"stiletto/internal/spec"
)

func TestImageCollectionAcrossOrigins(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	var started, requests atomic.Int32
	ready := make(chan struct{})
	newHost := func() string {
		var active atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/robots.txt" {
				http.NotFound(w, r)
				return
			}
			if r.URL.Path == "/limit.png" {
				t.Error("image beyond the catalog limit was fetched")
			}
			if active.Add(1) != 1 {
				t.Error("overlapping requests to one origin")
			}
			defer active.Add(-1)
			requests.Add(1)
			if r.URL.Path == "/first.png" {
				if started.Add(1) == 2 {
					close(ready)
				}
				select {
				case <-ready:
				case <-ctx.Done():
					t.Error("independent image hosts did not overlap")
					return
				}
			}
			w.Header().Set("Content-Type", "image/png")
			w.Write(buf.Bytes())
		}))
		t.Cleanup(server.Close)
		return server.URL
	}
	a, b := newHost(), newHost()
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"images": []string{
			a + "/first.png", a + "/second.png", a + "/first.png", b + "/first.png", b + "/limit.png",
		}})
	}))
	defer catalog.Close()
	s := spider(t, catalog.URL)
	s.Name = t.Name()
	s.Limits.Workers = 2
	s.Scope = map[string][]string{catalog.URL: {"/"}, a: {"/"}, b: {"/"}}
	s.Fields = map[string]spec.Field{"images": {JSONPath: "$.images", Type: "urls"}}
	s.Assets = &spec.Assets{Images: spec.Images{Enabled: true, Download: true, MaxSize: "2MB", Limit: 3, Formats: []string{"png"}}}
	db := state(t, s)
	first := run(t, ctx, s, db, Options{Fresh: true})
	if first.Status != "success" || first.Images == nil || first.Images.Found != 4 || first.Images.Downloaded != 3 || first.Images.Limited != 1 {
		t.Fatal(first, first.Images)
	}
	second := run(t, ctx, s, db, Options{})
	if second.Images == nil || second.Images.Cached != 3 || second.Images.Limited != 1 || requests.Load() != 3 {
		t.Fatal(second.Images, requests.Load())
	}
}

func TestCatalogBatchesAndRefresh(t *testing.T) {
	const count = 517
	var updated atomic.Bool
	catalog := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/robots.txt" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/csv")
		fmt.Fprintln(w, "id,price")
		for i := 0; i < count; i++ {
			price := 10
			if updated.Load() && i%2 == 0 {
				price++
			}
			fmt.Fprintf(w, "%d,%d\n", i, price)
		}
	}))
	defer catalog.Close()
	s := spider(t, catalog.URL)
	s.Name = t.Name()
	s.Key = []string{"id"}
	s.Fields = map[string]spec.Field{"id": {JSONPath: "$.id", Type: "int"}, "price": {JSONPath: "$.price", Type: "number"}}
	ctx := context.Background()
	db := state(t, s)
	for _, expected := range []int{count, (count + 1) / 2, 0} {
		sum := run(t, ctx, s, db, Options{Fresh: true})
		if sum.Written != count || sum.Changed != expected || sum.Quality == nil || sum.Quality.Records != count || sum.Quality.Coverage["price"] != 100 {
			t.Fatal(sum, sum.Quality)
		}
		changes, err := db.Changes(ctx)
		if err != nil || len(changes) != expected {
			t.Fatal(err, len(changes), expected)
		}
		for i, c := range changes {
			if i > 0 && c.Key <= changes[i-1].Key {
				t.Fatal("change events out of key order")
			}
		}
		updated.Store(true)
	}
}
