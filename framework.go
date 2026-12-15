// Package stiletto runs declarative spiders and exposes the same middleware and
// passive response detectors used by the command-line runner.
package stiletto

import (
	"context"
	"gopkg.in/yaml.v3"
	"stiletto/internal/core"
	"stiletto/internal/extract"
	"stiletto/internal/guard"
	"stiletto/internal/spec"
	"stiletto/internal/store"
)

type Spider = spec.Spec
type CDNSource = spec.CDNSource
type Field = spec.Field
type Quality = spec.Quality
type Assets = spec.Assets
type Images = spec.Images
type Limits = spec.Limits
type RunOptions = core.Options
type RunSummary = core.Summary
type Detector = guard.Detector
type DetectorFunc = guard.DetectorFunc
type Signal = guard.Signal

// Parse compiles the selectors too, so an invalid spider fails before any network access.
func Parse(data []byte) (Spider, error) {
	s, e := spec.Parse(data)
	if e == nil {
		_, e = extract.Compile(s)
	}
	return s, e
}

// Run starts or resumes a named spider in a SQLite file or PostgreSQL database.
func Run(ctx context.Context, spider Spider, state string, options RunOptions) (RunSummary, error) {
	data, e := yaml.Marshal(spider)
	if e != nil {
		return RunSummary{}, e
	}
	spider, e = Parse(data)
	if e != nil {
		return RunSummary{}, e
	}
	db, e := store.Open(ctx, state, spider.Name)
	if e != nil {
		return RunSummary{}, e
	}
	defer db.Close()
	return core.Run(ctx, spider, db, options)
}
