package spec

import (
	"strings"
	"testing"
)

const minimal = "version: 1\nname: test\ncontact: owner@example.invalid\nseeds: [https://example.invalid/a]\nfields: {x: {css: h1}}\n"

func TestLegacyCheckpointHash(t *testing.T) {
	// Captured from the v1 binary before JSON pagination was introduced.
	const prior = "28598987f7a75290ac7c41004712314f18599bcb94f805c7c199f1ba07d0ae40"
	s, err := Parse([]byte(minimal))
	if err != nil || s.Hash() != prior {
		t.Fatal("an unchanged v1 spider must resume its checkpoint", s.Hash(), err)
	}
	s.JSONNext = "$.links.next"
	if s.Hash() == prior {
		t.Fatal("new traversal behavior must change the checkpoint hash")
	}
}

func TestRejectInvalidSpecs(t *testing.T) {
	for _, tail := range []string{"unknown: value", "limits: {delay: 0s}", "limits: {workers: 0}", "key: [missing]", "scope: {'https://example.invalid': [/b]}", "---\nname: second", "api_access: {'https://example.invalid/private': {bearer_env: TOKEN, entitlement: x}}"} {
		if _, e := Parse([]byte(minimal + tail)); e == nil {
			t.Fatal(tail)
		}
	}
	s, e := Parse([]byte(minimal))
	if e != nil || !strings.Contains(s.Seeds[0], "example.invalid") || s.Limits.Delay <= 0 {
		t.Fatal(s, e)
	}
}

func TestTOML(t *testing.T) {
	s, e := Parse([]byte(`version = 1
name = "catalog"
contact = "operator@example.invalid"
seeds = ["https://example.invalid/"]
[fields.title]
css = "h1"
required = true
[limits]
delay = "2s"
`))
	if e != nil || s.Fields["title"].CSS != "h1" || s.Limits.Delay.String() != "2s" {
		t.Fatal(s, e)
	}
}

func TestCDNSources(t *testing.T) {
	const source = "https://cdn.example.invalid/public/catalog.csv"
	base := strings.Replace(minimal, "seeds: [https://example.invalid/a]", "", 1)
	s, err := Parse([]byte(base + "cdn_sources: [{url: " + source + "#part, format: csv}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	tasks := s.EntryPoints()
	if len(tasks) != 1 || tasks[0].URL != source || tasks[0].Kind != "cdn-csv" {
		t.Fatal(tasks)
	}
	if !s.Allowed().Allows(source) || s.Allowed().Allows("https://cdn.example.invalid/neighbor/catalog.csv") {
		t.Fatal(s.Allowed())
	}
	for _, extra := range []string{
		"cdn_sources: [{url: " + source + ", format: html}]",
		"cdn_sources: [{url: " + source + "}]",
		"cdn_sources: [{url: file:///catalog.csv, format: csv}]",
		"seeds: [" + source + "]\ncdn_sources: [{url: " + source + ", format: csv}]",
		"scope: {'https://cdn.example.invalid': [/other]}\ncdn_sources: [{url: " + source + ", format: csv}]",
	} {
		if _, err := Parse([]byte(base + extra)); err == nil {
			t.Fatalf("accepted %s", extra)
		}
	}
}
