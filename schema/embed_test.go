package schema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"

	"stiletto/internal/extract"
	"stiletto/internal/spec"
)

func TestExamplesMatchPublishedSchemaAndEngine(t *testing.T) {
	var contract jsonschema.Schema
	if err := json.Unmarshal([]byte(Spider), &contract); err != nil {
		t.Fatal(err)
	}
	check, err := contract.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("../examples/*.yaml")
	if err != nil || len(paths) == 0 {
		t.Fatal("no example spiders", err)
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var input map[string]any
			if err := yaml.Unmarshal(b, &input); err != nil {
				t.Fatal(err)
			}
			if err := check.Validate(input); err != nil {
				t.Fatal(err)
			}
			s, err := spec.Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := extract.Compile(s); err != nil {
				t.Fatal(err)
			}
		})
	}
	const prefix = "version: 1\nname: invalid\ncontact: test@example.invalid\nseeds: [https://example.invalid/]\n"
	for _, extra := range []string{
		"fields: {x: {jsonpath: $.x, attr: href}}",
		"fields: {x: {sources: [{regex: abc, attr: href}]}}",
		"fields: {x: {css: a}}\nscreenshot: true",
		"fields: {x: {css: a}}\nwait_for: h1\nrender: false",
		"fields: {x: {css: a}}\nitems: p\njson_items: $.items",
	} {
		b := []byte(prefix + extra)
		var input map[string]any
		if err := yaml.Unmarshal(b, &input); err != nil {
			t.Fatal(err)
		}
		if err := check.Validate(input); err == nil {
			t.Fatal("schema accepted", extra)
		}
		s, err := spec.Parse(b)
		if err == nil {
			_, err = extract.Compile(s)
		}
		if err == nil {
			t.Fatal("engine accepted", extra)
		}
	}
}
