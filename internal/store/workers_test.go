package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"stiletto/pkg/sdk"
)

func TestPostgresOpenDuringWrite(t *testing.T) {
	dsn := os.Getenv("STILETTO_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires STILETTO_TEST_POSTGRES")
	}
	ctx := context.Background()
	writer, err := Open(ctx, dsn, t.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Keep the same relation locks as an in-progress catalog write. A second
	// job must be able to open an initialized schema before the writer commits.
	if _, err = tx.ExecContext(ctx, "LOCK TABLE tasks, records, candidates, events IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	other, err := OpenWorker(bounded, dsn, t.Name()+"-worker")
	if err != nil {
		t.Fatal(err)
	}
	other.Close()
}

func TestDistributedOriginLease(t *testing.T) {
	dsn := os.Getenv("STILETTO_TEST_POSTGRES")
	if dsn == "" {
		t.Skip("requires STILETTO_TEST_POSTGRES")
	}
	ctx := context.Background()
	a, e := OpenWorker(ctx, dsn, t.Name())
	if e != nil {
		t.Fatal(e)
	}
	defer a.Close()
	b, e := OpenWorker(ctx, dsn, t.Name())
	if e != nil {
		t.Fatal(e)
	}
	defer b.Close()
	if c, e := Open(ctx, dsn, t.Name()); e == nil {
		c.Close()
		t.Fatal("exclusive runner entered shared crawl")
	}
	seeds := []sdk.Task{{URL: "https://a.example/a"}, {URL: "https://a.example/b"}, {URL: "https://b.example/a"}}
	if e = a.Start(ctx, "test", seeds, false); e != nil {
		t.Fatal(e)
	}
	if e = b.Start(ctx, "drift", seeds, false); e == nil {
		t.Fatal("worker changed active spec")
	}
	one, release, e := a.Claim(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer release()
	two, releaseB, e := b.Claim(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer releaseB()
	if one.URL != seeds[0].URL || two.URL != seeds[2].URL {
		t.Fatal(one, two)
	}
	if _, _, e = b.Claim(ctx, nil); !errors.Is(e, sql.ErrNoRows) {
		t.Fatal(e)
	}
	release()
	again, releaseAgain, e := b.Claim(ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer releaseAgain()
	if again.URL != one.URL {
		t.Fatal("lost pending page")
	}
}

func TestConcurrentSnapshot(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	writer, e := Open(ctx, path, "job")
	if e != nil {
		t.Fatal(e)
	}
	defer writer.Close()
	a := sdk.Task{URL: "https://example.invalid/a"}
	if e = writer.Start(ctx, "v1", []sdk.Task{a}, false); e != nil {
		t.Fatal(e)
	}
	reader, e := OpenReader(ctx, path, "job")
	if e != nil {
		t.Fatal(e)
	}
	defer reader.Close()
	if _, e = writer.Commit(ctx, Outcome{Task: a, Status: "done", Records: []sdk.Record{{Key: "1", URL: a.URL}}}); e != nil {
		t.Fatal(e)
	}
	var b bytes.Buffer
	if e = reader.Records(ctx, &b); e != nil || b.Len() != 0 {
		t.Fatal(e, b.String())
	}
	latest, e := OpenReader(ctx, path, "job")
	if e != nil {
		t.Fatal(e)
	}
	defer latest.Close()
	if e = latest.Records(ctx, &b); e != nil || b.Len() == 0 {
		t.Fatal("committed record missing", e)
	}
}
