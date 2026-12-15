package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"stiletto/pkg/sdk"
)

type Change struct {
	URL    string `json:"url"`
	At     string `json:"at"`
	Key    string `json:"key"`
	Action string `json:"action"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

func (s *DB) ChangesOnly(enabled bool) { s.changesOnly = enabled }
func (s *DB) Changes(ctx context.Context) ([]Change, error) {
	rows, err := s.reader().QueryContext(ctx, "SELECT url,at,details FROM events WHERE job=$1 AND kind IN ('change','withdrawal') AND seq>COALESCE((SELECT MAX(seq) FROM events WHERE job=$1 AND kind='traversal'),0) ORDER BY seq", s.job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := []Change{}
	for rows.Next() {
		var c Change
		var raw string
		if err = rows.Scan(&c.URL, &c.At, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &c); err != nil {
			return nil, err
		}
		if c.Action == "" {
			c.Action = "updated"
			if c.Before == "" {
				c.Action = "added"
			}
		}
		changes = append(changes, c)
	}
	return changes, rows.Err()
}
func (s *DB) deltas(ctx context.Context, visit func(sdk.Record) error) error {
	events, err := s.Changes(ctx)
	if err != nil {
		return err
	}
	latest := map[string]Change{}
	for _, c := range events {
		latest[c.Key] = c
	}
	err = s.each(ctx, func(r sdk.Record) error {
		c, ok := latest[r.Key]
		if !ok {
			return nil
		}
		delete(latest, r.Key)
		r.Change = c.Action
		return visit(r)
	})
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c := latest[k]
		if c.Action != "deleted" && c.Action != "withdrawn" {
			continue
		}
		if err = visit(sdk.Record{Spider: s.job, URL: c.URL, Key: k, Status: c.Action, Change: c.Action}); err != nil {
			return err
		}
	}
	return nil
}

func (s *DB) LastQuality(ctx context.Context) (*QualityReport, error) {
	var raw string
	err := s.reader().QueryRowContext(ctx, "SELECT details FROM events WHERE job=$1 AND kind='quality' AND seq>COALESCE((SELECT MAX(seq) FROM events WHERE job=$1 AND kind='traversal'),0) ORDER BY seq DESC LIMIT 1", s.job).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var q QualityReport
	return &q, json.Unmarshal([]byte(raw), &q)
}

// RobotsIssues keeps the final decision per target in the current traversal.
// Intermediate transport errors disappear after a successful retry. Identical
// origin-wide problems appear once, with individual targets retained in audit.
func (s *DB) RobotsIssues(ctx context.Context) ([]sdk.RobotsIssue, error) {
	rows, err := s.reader().QueryContext(ctx, "SELECT url,details FROM events WHERE job=$1 AND kind='robots' AND seq>COALESCE((SELECT MAX(seq) FROM events WHERE job=$1 AND kind='traversal'),0) ORDER BY url,seq DESC", s.job)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var issues []sdk.RobotsIssue
	seen := map[string]bool{}
	last := ""
	for rows.Next() {
		var u, raw string
		if err = rows.Scan(&u, &raw); err != nil {
			return nil, err
		}
		if u == last {
			continue
		}
		last = u
		var log struct{ Issue *sdk.RobotsIssue }
		if err = json.Unmarshal([]byte(raw), &log); err != nil {
			return nil, err
		}
		if log.Issue == nil {
			continue
		}
		k := log.Issue.PolicyURL + " " + log.Issue.Kind
		if seen[k] {
			continue
		}
		seen[k] = true
		issues = append(issues, *log.Issue)
	}
	return issues, rows.Err()
}
