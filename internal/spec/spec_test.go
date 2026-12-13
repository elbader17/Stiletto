package spec

import (
	"strings"
	"testing"
)

const minimal = "version: 1\nname: test\ncontact: owner@example.invalid\nseeds: [https://example.invalid/a]\nfields: {x: {css: h1}}\n"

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
