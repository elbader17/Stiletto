package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

func TestSnapshotBindsRowsAndHashInOneTransaction(t *testing.T) {
	ctx := context.Background()
	location := os.Getenv("STILETTO_TEST_POSTGRES")
	if location == "" {
		location = filepath.Join(t.TempDir(), "catalog.sqlite")
	}
	s := spec.Spec{Version: 1, Name: t.Name(), Seeds: []string{"https://example.invalid/books"}, Fields: map[string]spec.Field{"id": {JSONPath: "$.id"}}}
	db, err := Open(ctx, location, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Start(ctx, s.Hash(), s.EntryPoints(), false); err != nil {
		t.Fatal(err)
	}
	old, err := OpenSnapshot(ctx, location, s)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	id := json.Number("9007199254740993")
	row := sdk.Record{Key: "book", URL: s.Seeds[0], Fields: map[string]any{"id": id}}
	if _, err = db.Commit(ctx, Outcome{Task: s.EntryPoints()[0], Status: "done", Records: []sdk.Record{row}}); err != nil {
		t.Fatal(err)
	}
	if err = old.EachRecord(ctx, func(sdk.Record) error { t.Error("reader observed a later commit"); return nil }); err != nil {
		t.Fatal(err)
	}
	current, err := OpenSnapshot(ctx, location, s)
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	count := 0
	err = current.EachRecord(ctx, func(got sdk.Record) error {
		count++
		if got.Fields["id"] != id {
			t.Errorf("identifier changed: %v", got.Fields)
		}
		return nil
	})
	if count != 1 || err != nil {
		t.Fatal(count, err)
	}
	s.JSONNext = "$.next"
	if stale, err := OpenSnapshot(ctx, location, s); err == nil {
		stale.Close()
		t.Fatal("opened a mismatched snapshot")
	}
}
