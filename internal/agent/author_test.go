package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type recording struct{ calls int }

func (r *recording) Propose(context.Context, string) (string, error) {
	r.calls++
	if r.calls == 1 {
		return `{"seeds":["https://example.invalid/expanded"]}`, nil
	}
	return `{"fields":{"name":{"css":"h1","required":true}}}`, nil
}
func TestAuthorRepairsAndApproves(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spider")
	var out bytes.Buffer
	r := &recording{}
	o := Options{Seed: "https://example.invalid/", Name: "fixture", Contact: "team@example.invalid", Description: "headline", Directory: dir, Fixture: []byte("<h1>Public headline</h1>"), Media: "text/html", Input: strings.NewReader("n\n"), Preview: &out}
	if e := Author(context.Background(), r, o); e == nil {
		t.Fatal("unapproved spec saved")
	}
	if _, e := os.Stat(dir); !os.IsNotExist(e) {
		t.Fatal(e)
	}
	r.calls = 0
	o.Input = strings.NewReader("yes\n")
	if e := Author(context.Background(), r, o); e != nil {
		t.Fatal(e)
	}
	if r.calls != 2 {
		t.Fatal("repair did not run")
	}
	for _, n := range []string{"spider.yaml", "fixture.html", "expected.json", "authoring.json"} {
		if _, e := os.Stat(filepath.Join(dir, n)); e != nil {
			t.Fatal(e)
		}
	}
}

func TestRecordedAuthoringIsReproducible(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	o := Options{Name: "public", Seed: "https://example.invalid/", Contact: "team@example.invalid", Description: "title", Media: "text/html", Fixture: []byte("<h1>Example</h1>"), Preview: &out, Approve: true, Directory: filepath.Join(dir, "one")}
	if e := Author(context.Background(), &recording{}, o); e != nil {
		t.Fatal(e)
	}
	record, e := LoadRecording(filepath.Join(o.Directory, "authoring.json"))
	if e != nil {
		t.Fatal(e)
	}
	o.Directory = filepath.Join(dir, "two")
	if e = Author(context.Background(), record, o); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"spider.yaml", "expected.json"} {
		a, _ := os.ReadFile(filepath.Join(dir, "one", name))
		b, _ := os.ReadFile(filepath.Join(dir, "two", name))
		if !bytes.Equal(a, b) {
			t.Fatal(name)
		}
	}
}
