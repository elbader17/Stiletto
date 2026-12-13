package store

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"stiletto/internal/guard"
)

func TestCoverageUsesLatestRenderedEvidence(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, filepath.Join(t.TempDir(), "state.sqlite"), "coverage")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const url = "https://example.invalid/catalog"
	request := map[string]any{"kind": "page", "status": 200, "egress": "direct", "signal": guard.Signal{Tier: 3, Kind: "clean"}}
	audit := func(kind string, details any) {
		t.Helper()
		if err := db.Audit(ctx, kind, url, details); err != nil {
			t.Fatal(err)
		}
	}
	read := func() Observation {
		t.Helper()
		var output bytes.Buffer
		if err := db.Coverage(ctx, &output); err != nil {
			t.Fatal(err)
		}
		var obs Observation
		if err := json.Unmarshal(output.Bytes(), &obs); err != nil {
			t.Fatal(err)
		}
		return obs
	}
	audit("request", request)
	audit("render_guard", guard.Signal{Tier: 1, Kind: "challenge", Evidence: []string{"human verification"}})
	if obs := read(); obs.Classification != "Protected" || obs.Status != 200 || obs.Egress != "direct" || obs.RecommendedAction == "" {
		t.Fatal(obs)
	}
	audit("request", request)
	if obs := read(); obs.Classification != "Unprotected" || obs.RecommendedAction != "" {
		t.Fatal(obs)
	}
}
