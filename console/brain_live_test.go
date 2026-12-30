package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestBrainLive(t *testing.T) {
	if os.Getenv("BYTE_TEST_CODEX") != "1" {
		t.Skip("set BYTE_TEST_CODEX=1 to run a real model request")
	}
	b := newBrain(t.TempDir() + "/state")
	if b.codex == nil {
		t.Fatal("codex unavailable")
	}
	ctx, c := context.WithTimeout(context.Background(), 32*time.Second)
	defer c()
	r, e := b.codex(ctx, []byte(`{"goal":"Name and price only","groups":[{"label":"products","columns":["title","price","availability","image_url"],"types":["text","number","text","image"]}]}`), 1024)
	t.Logf("%+v %v", r, e)
	if e != nil || len(r.Plan.Fields) != 2 {
		t.Fail()
	}
}
