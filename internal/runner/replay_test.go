package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

func TestParallelReplayOrderAndStop(t *testing.T) {
	ctx := context.Background()
	const base = "https://example.invalid"
	s := spec.Spec{
		Name: t.Name(), Seeds: []string{base + "/"}, Scope: map[string][]string{base: {"/public"}},
		Limits: spec.Limits{Workers: 1, Bytes: 1 << 20},
		Fields: map[string]spec.Field{"title": {CSS: "h1", Required: true}},
	}
	path := filepath.Join(t.TempDir(), "state.sqlite")
	db, err := store.Open(ctx, path, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Start(ctx, s.Hash(), nil, false); err != nil {
		t.Fatal(err)
	}
	for i := 17; i >= 0; i-- {
		url := fmt.Sprintf("%s/public/%02d", base, i)
		if i == 17 {
			url = base + "/outside"
		}
		body := []byte(fmt.Sprintf("<h1>%d</h1>", i))
		p := &store.Page{URL: url, Body: body, Media: "text/html", Egress: "fixture"}
		if _, err = db.Commit(ctx, store.Outcome{Task: sdk.Task{URL: url}, Status: "done", Page: p}); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := store.OpenReader(ctx, path, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var serial, parallel bytes.Buffer
	if err = Replay(ctx, s, reader, &serial); err != nil {
		t.Fatal(err)
	}
	s.Limits.Workers = 4
	if err = Replay(ctx, s, reader, &parallel); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(serial.Bytes(), parallel.Bytes()) || bytes.Count(parallel.Bytes(), []byte("\n")) != 17 {
		t.Fatal("replay order or scope changed")
	}
	stop := errors.New("writer stopped")
	n := 0
	err = replayRecords(ctx, s, reader, func(r sdk.Record) error {
		if r.Fields["title"] != fmt.Sprint(n) || r.Egress != "fixture" || r.BodyHash == "" {
			t.Fatal(r)
		}
		n++
		if n == 3 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || n != 3 {
		t.Fatal(n, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	n = 0
	err = replayRecords(canceled, s, reader, func(r sdk.Record) error {
		n++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || n != 1 {
		t.Fatal(n, err)
	}
}
