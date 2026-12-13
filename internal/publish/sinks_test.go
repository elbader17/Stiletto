package publish

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/parquet-go/parquet-go"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

func TestSnapshotAndDelivery(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(ctx, filepath.Join(t.TempDir(), "s.sqlite"), "job")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	task := sdk.Task{URL: "https://example.invalid/"}
	if e = db.Start(ctx, "hash", []sdk.Task{task}, false); e != nil {
		t.Fatal(e)
	}
	r := sdk.Record{Key: "1", URL: task.URL, Scope: "Public", Fields: map[string]any{"headline": "Two"}}
	if _, e = db.Commit(ctx, store.Outcome{Task: task, Status: "done", Records: []sdk.Record{r}}); e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	if e = Snapshot(ctx, db, &b, "parquet"); e != nil {
		t.Fatal(e)
	}
	records, e := parquet.Read[parquetRecord](bytes.NewReader(b.Bytes()), int64(b.Len()))
	if e != nil || len(records) != 1 || records[0].Fields != `{"headline":"Two"}` {
		t.Fatal(records, e)
	}
	var calls atomic.Int32
	var id atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" {
			t.Error("missing key")
		}
		if calls.Add(1) == 1 {
			id.Store(key)
			http.Error(w, "unavailable", 503)
			return
		}
		if id.Load() != key {
			t.Error("key changed")
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	if e = Changes(ctx, db, srv.URL); e == nil {
		t.Fatal("unacknowledged delivery advanced checkpoint")
	}
	for i := 0; i < 2; i++ {
		if e = Changes(ctx, db, srv.URL); e != nil {
			t.Fatal(e)
		}
	}
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
}

func TestS3CompatibleUpload(t *testing.T) {
	ctx := context.Background()
	db, e := store.Open(ctx, filepath.Join(t.TempDir(), "state.sqlite"), "upload")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	task := sdk.Task{URL: "https://example.invalid/"}
	if e = db.Start(ctx, "v1", []sdk.Task{task}, false); e != nil {
		t.Fatal(e)
	}
	rec := sdk.Record{Key: "a", Fields: map[string]any{"title": "Fixture"}, URL: task.URL, Scope: "Public"}
	if _, e = db.Commit(ctx, store.Outcome{Task: task, Status: "done", Records: []sdk.Record{rec}}); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "PUT" || r.URL.Path != "/fixtures/books.jsonl" || r.Header.Get("Authorization") == "" {
			t.Errorf("unexpected S3 request %s %s", r.Method, r.URL)
		}
		body, e := io.ReadAll(r.Body)
		if e != nil || !bytes.Contains(body, []byte("Fixture")) {
			t.Error("snapshot missing", e)
		}
	}))
	defer srv.Close()
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ENDPOINT_URL_S3", srv.URL)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	if e = Object(ctx, db, "s3://fixtures/books.jsonl", "jsonl"); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}
