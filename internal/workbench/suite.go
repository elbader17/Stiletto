package workbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

// Case assertions apply before reconciliation, in source order. Expected rows
// may name just the fields whose meaning the operator wants to protect.
type Case struct {
	Fixture
	ExpectCount *int             `json:"expect_count,omitempty" jsonschema:"Exact number of rows on this page, before cross-page deduplication."`
	Expect      []map[string]any `json:"expect,omitempty" jsonschema:"Expected rows in source order. Each object may assert a subset of fields. Length must equal the row count."`
	ExpectLinks []string         `json:"expect_links,omitempty" jsonschema:"Exact ordered list of unique eligible URLs, relative to this fixture or absolute. Use an empty array to assert the end of pagination."`
}

type Suite struct {
	Fixtures []Case `json:"fixtures" jsonschema:"One to 32 distinct pages of the same catalog, including their public URLs."`
	Previous int    `json:"previous,omitempty" jsonschema:"Prior published row count to test max_drop_percent. Zero skips the drop check."`
}

type Report struct {
	Passed   bool                `json:"passed"`
	SpecHash string              `json:"spec_hash"`
	Pages    []Page              `json:"pages"`
	Quality  store.QualityReport `json:"quality"`
}

func Verify(ctx context.Context, s spec.Spec, suite Suite) (Report, error) {
	report, _, err := evaluate(ctx, s, suite)
	return report, err
}

func assertions(p *Page, c Case, records []sdk.Record) {
	if c.ExpectCount != nil && len(records) != *c.ExpectCount {
		p.Issues = append(p.Issues, fmt.Sprintf("expected %d records, got %d", *c.ExpectCount, len(records)))
	}
	if c.ExpectLinks != nil {
		if p.EligibleLinks != len(c.ExpectLinks) {
			p.Issues = append(p.Issues, fmt.Sprintf("expected %d eligible links, got %d", len(c.ExpectLinks), p.EligibleLinks))
		} else {
			for i, url := range c.ExpectLinks {
				if p.targets[i] != url {
					p.Issues = append(p.Issues, fmt.Sprintf("eligible link %d differs from expected URL", i+1))
					break
				}
			}
		}
	}
	if c.Expect == nil {
		return
	}
	if len(records) != len(c.Expect) {
		p.Issues = append(p.Issues, fmt.Sprintf("expected %d rows of field assertions, got %d", len(c.Expect), len(records)))
		return
	}
	for i, want := range c.Expect {
		for _, name := range slices.Sorted(maps.Keys(want)) {
			v, ok := records[i].Fields[name]
			if !ok || !sameValue(v, want[name]) {
				p.Issues = append(p.Issues, fmt.Sprintf("row %d field %s differs from expected value", i+1, name))
				if len(p.Issues) >= 10 {
					return
				}
			}
		}
	}
}

func sameValue(a, b any) bool {
	if x, ok := number(a); ok {
		y, numeric := number(b)
		return numeric && compareNumbers(x, y) == 0
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// evaluate uses the same winner order as storage (entry priority, then URL).
// A rejected page never contributes a valid prefix of records.
func evaluate(ctx context.Context, s spec.Spec, suite Suite) (Report, map[string]sdk.Record, error) {
	var report Report
	if len(suite.Fixtures) == 0 || len(suite.Fixtures) > MaxFixtures || suite.Previous < 0 {
		return report, nil, fmt.Errorf("supply 1 to %d fixtures and a non-negative previous count", MaxFixtures)
	}
	x, err := extract.Compile(s)
	if err != nil {
		return report, nil, err
	}
	priority := map[string]int{}
	entries := s.EntryPoints()
	for i, t := range entries {
		if _, ok := priority[t.URL]; !ok {
			priority[t.URL] = i
		}
	}
	rank := func(raw string) int {
		if p, ok := priority[raw]; ok {
			return p
		}
		return len(entries)
	}
	cases := slices.Clone(suite.Fixtures)
	seen := map[string]bool{}
	for i, c := range cases {
		f, err := c.Resolve(s)
		if err != nil {
			return report, nil, fmt.Errorf("fixtures[%d]: %w", i, err)
		}
		if seen[f.URL] {
			return report, nil, fmt.Errorf("fixtures[%d]: duplicate URL, specify a distinct url for each page", i)
		}
		if c.ExpectCount != nil && *c.ExpectCount < 0 {
			return report, nil, fmt.Errorf("fixtures[%d]: negative expect_count", i)
		}
		if len(c.ExpectLinks) > MaxLinks {
			return report, nil, fmt.Errorf("fixtures[%d]: expect_links accepts up to %d links", i, MaxLinks)
		}
		cases[i].ExpectLinks = slices.Clone(c.ExpectLinks)
		for j, ref := range c.ExpectLinks {
			target, err := frontier.Normalize(f.URL, ref)
			if err != nil || strings.TrimSpace(ref) == "" || slices.Contains(cases[i].ExpectLinks[:j], target) {
				return report, nil, fmt.Errorf("fixtures[%d].expect_links[%d]: expected a distinct HTTP(S) URL or relative reference", i, j)
			}
			cases[i].ExpectLinks[j] = target
		}
		cases[i].Fixture = f
		seen[f.URL] = true
	}
	// Keep the report in input order even if the winner order differs.
	order := make([]int, len(cases))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := cases[order[i]].URL, cases[order[j]].URL
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		return a < b
	})
	report = Report{Passed: true, SpecHash: s.Hash(), Pages: make([]Page, len(cases))}
	q := &report.Quality
	q.Previous = suite.Previous
	winners := map[string]sdk.Record{}
	duplicates := map[string]bool{}
	conflicts := map[string]bool{}
	for _, index := range order {
		c := cases[index]
		p, records, err := readPage(ctx, s, x, c.Fixture)
		if ctx.Err() != nil {
			return Report{}, nil, ctx.Err()
		}
		if errors.Is(err, extract.ErrSampleLimit) {
			return Report{}, nil, err
		}
		if err != nil {
			p.Issues = append(p.Issues, err.Error())
		}
		if p.ExtractionOK {
			for _, r := range records {
				if prev, ok := winners[r.Key]; ok {
					duplicates[r.Key] = true
					if !sameValue(prev.Fields, r.Fields) {
						conflicts[r.Key] = true
					}
					continue
				}
				winners[r.Key] = r
			}
			assertions(&p, c, records)
		}
		if len(p.Issues) > 0 {
			report.Passed = false
		}
		report.Pages[index] = p
	}
	q.Records, q.Duplicates, q.Conflicts = len(winners), len(duplicates), len(conflicts)
	q.Coverage = map[string]float64{}
	for _, r := range winners {
		for field := range r.Fields {
			q.Coverage[field]++
		}
	}
	for name := range s.Fields {
		q.Coverage[name] = 100 * q.Coverage[name] / float64(max(1, q.Records))
	}
	q.Evaluate(s.Quality)
	report.Passed = report.Passed && len(q.Issues) == 0
	q.Quarantined = !report.Passed
	return report, winners, nil
}

type Change struct {
	Key    string   `json:"key"`
	Kind   string   `json:"kind"`
	Fields []string `json:"fields,omitempty"`
}

type Comparison struct {
	Baseline    Report   `json:"baseline"`
	Candidate   Report   `json:"candidate"`
	Comparable  bool     `json:"comparable"`
	Identity    string   `json:"identity"`
	Added       int      `json:"added"`
	Removed     int      `json:"removed"`
	Updated     int      `json:"updated"`
	Unchanged   int      `json:"unchanged"`
	Examples    []Change `json:"examples"`
	Regressions []string `json:"regressions"`
	Passed      bool     `json:"passed"`
}

func Compare(ctx context.Context, before, after spec.Spec, suite Suite) (Comparison, error) {
	result := Comparison{Examples: []Change{}, Regressions: []string{}, Identity: "key"}
	// Both selectors must see the same URLs, even if the candidate changes seeds.
	suite.Fixtures = slices.Clone(suite.Fixtures)
	for i, c := range suite.Fixtures {
		f, err := c.Resolve(before)
		if err != nil {
			return result, fmt.Errorf("fixtures[%d]: %w", i, err)
		}
		suite.Fixtures[i].Fixture = f
	}
	old, a, err := evaluate(ctx, before, suite)
	if err != nil {
		return result, fmt.Errorf("baseline: %w", err)
	}
	next, b, err := evaluate(ctx, after, suite)
	if err != nil {
		return result, fmt.Errorf("candidate: %w", err)
	}
	result.Baseline, result.Candidate = old, next
	if len(before.Key) == 0 {
		result.Identity = "url_and_position"
	}
	if !slices.Equal(before.Key, after.Key) {
		result.Identity = "changed"
		result.Regressions = append(result.Regressions, "identity fields changed, key comparison skipped")
	}
	for i, p := range old.Pages {
		page := next.Pages[i]
		if !p.ExtractionOK || !page.ExtractionOK {
			result.Regressions = append(result.Regressions, fmt.Sprintf("fixtures[%d] lacks usable extraction, key comparison skipped", i))
		} else if p.RecordCount > 0 && page.RecordCount == 0 && !page.EmptyConfirmed {
			// Navigation links can make an index page valid. They cannot
			// confirm that a previously populated listing is now empty.
			result.Regressions = append(result.Regressions, fmt.Sprintf("fixtures[%d] lost every row without an empty-page signal, key comparison skipped", i))
		}
	}
	// A failed extraction cannot establish deletions. A failed assertion on
	// valid rows still needs a diff to explain which keys or fields changed.
	if len(result.Regressions) > 0 {
		return result, nil
	}
	result.Comparable = true
	keys := slices.Collect(maps.Keys(a))
	for key := range b {
		if _, exists := a[key]; !exists {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return Comparison{}, err
		}
		prev, had := a[key]
		now, has := b[key]
		change := Change{Key: key}
		switch {
		case !had:
			result.Added++
			change.Kind = "added"
		case !has:
			result.Removed++
			change.Kind = "removed"
		case !sameValue(prev.Fields, now.Fields):
			result.Updated++
			change.Kind = "updated"
			if len(result.Examples) < 10 {
				for k, v := range prev.Fields {
					if !sameValue(v, now.Fields[k]) {
						change.Fields = append(change.Fields, k)
					}
				}
				for k := range now.Fields {
					if _, ok := prev.Fields[k]; !ok {
						change.Fields = append(change.Fields, k)
					}
				}
				slices.Sort(change.Fields)
			}
		default:
			result.Unchanged++
			continue
		}
		if len(result.Examples) < 10 {
			result.Examples = append(result.Examples, change)
		}
	}
	if result.Removed > 0 {
		result.Regressions = append(result.Regressions, "candidate lost record keys")
	}
	for _, name := range before.Names() {
		if _, ok := after.Fields[name]; !ok {
			result.Regressions = append(result.Regressions, "removed field "+name)
		} else if next.Quality.Coverage[name] < old.Quality.Coverage[name] {
			result.Regressions = append(result.Regressions, "lower coverage for "+name)
		}
	}
	result.Passed = next.Passed && len(result.Regressions) == 0
	return result, nil
}
