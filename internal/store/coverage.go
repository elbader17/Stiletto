package store

import (
	"context"
	"encoding/json"
	"io"

	"stiletto/internal/guard"
	"stiletto/pkg/sdk"
)

type Observation struct {
	Reason            string           `json:"reason,omitempty"`
	Policy            *sdk.RobotsIssue `json:"robots_issue,omitempty"`
	Outcome           string           `json:"outcome,omitempty"`
	Records           int              `json:"records"`
	URL               string           `json:"url"`
	At                string           `json:"observed_at"`
	Egress            string           `json:"egress"`
	Status            int              `json:"status"`
	Classification    string           `json:"classification"`
	Signal            guard.Signal     `json:"signal"`
	RecommendedAction string           `json:"recommended_action,omitempty"`
}

// Coverage reports the most recent measured response for each visited page.
func (s *DB) Coverage(ctx context.Context, w io.Writer) error {
	enc := json.NewEncoder(w)
	return s.Observations(ctx, func(o Observation) error { return enc.Encode(o) })
}
func (s *DB) Observations(ctx context.Context, visit func(Observation) error) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT url,at,kind,details FROM events WHERE job=$1 AND kind IN ('request','render_guard','checkpoint','image') ORDER BY url,seq DESC", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	var checkpoint, imageDecision Observation
	last := ""
	var renderURL, renderTime string
	var rendered guard.Signal
	for rows.Next() {
		var obs Observation
		var kind, raw string
		if e = rows.Scan(&obs.URL, &obs.At, &kind, &raw); e != nil {
			return e
		}
		if obs.URL == last {
			continue
		}
		if kind == "image" {
			var d struct {
				Outcome, Reason string
				Status          int
				Issue           *sdk.RobotsIssue
			}
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				return err
			}
			obs.Outcome, obs.Status, obs.Reason, obs.Policy = d.Outcome, d.Status, d.Reason, d.Issue
			// A real HTTP response also has a request event. Keep its measured
			// route and guard evidence alongside the storage decision.
			if d.Status != 0 {
				imageDecision = obs
				continue
			}
			switch d.Outcome {
			case "downloaded", "cached":
				obs.Classification = "Public"
			case "blocked", "restricted":
				obs.Classification = "Restricted"
			default:
				obs.Classification = "Unknown"
			}
			if d.Issue != nil {
				obs.RecommendedAction = d.Issue.Action
			}
			last = obs.URL
			if err := visit(obs); err != nil {
				return err
			}
			continue
		}
		if kind == "checkpoint" {
			if checkpoint.URL == obs.URL {
				continue
			}
			var d struct {
				Status, Egress string
				Issue          *sdk.RobotsIssue
				Records        int
			}
			if err := json.Unmarshal([]byte(raw), &d); err != nil {
				return err
			}
			obs.Outcome = d.Status
			obs.Records = d.Records
			obs.Egress = d.Egress
			checkpoint = obs
			if d.Status == "disallowed" || d.Issue != nil {
				obs.Classification = "Disallowed"
				obs.RecommendedAction = "Respect the current crawl policy."
				if d.Issue != nil {
					obs.Policy = d.Issue
					obs.Reason = d.Issue.Reason
					obs.RecommendedAction = d.Issue.Action
					if d.Issue.Kind != "disallowed" {
						obs.Classification = "Policy unavailable"
					}
				}
				last = obs.URL
				if err := visit(obs); err != nil {
					return err
				}
			}
			continue
		}
		if kind == "render_guard" {
			if renderURL != obs.URL {
				rendered = guard.Signal{}
				if e = json.Unmarshal([]byte(raw), &rendered); e != nil {
					return e
				}
				renderURL, renderTime = obs.URL, obs.At
			}
			continue
		}
		var detail struct {
			Kind, Egress string
			Signal       guard.Signal
			Status       int
		}
		if e = json.Unmarshal([]byte(raw), &detail); e != nil {
			return e
		}
		if detail.Kind == "robots" {
			continue
		}
		last = obs.URL
		obs.Status = detail.Status
		obs.Signal = detail.Signal
		if renderURL == obs.URL {
			obs.Signal, obs.At = rendered, renderTime
		}
		obs.Egress = detail.Egress
		switch {
		case obs.Signal.Kind == "rate-limit":
			obs.Classification = "Rate-limited-only"
			obs.RecommendedAction = "Review the published quota and the recorded wait before scheduling another crawl."
		case obs.Signal.Tier == 1:
			obs.Classification = "Protected"
			obs.RecommendedAction = "Contact the site owner for an approved feed, API or access agreement."
		case obs.Signal.Tier == 2 || obs.Signal.Vendor != "":
			obs.Classification = "Soft-protected"
			if obs.Signal.Tier == 2 {
				obs.RecommendedAction = "Review the evidence and the origin's quarantine in the audit log."
			}
		case detail.Status >= 200 && detail.Status < 300:
			obs.Classification = "Unprotected"
		default:
			obs.Classification = "Unknown"
		}
		if imageDecision.URL == obs.URL {
			obs.Outcome = imageDecision.Outcome
			obs.Reason = imageDecision.Reason
			if obs.Outcome == "restricted" {
				obs.Classification = "Restricted"
			}
		} else if checkpoint.URL == obs.URL {
			obs.Outcome = checkpoint.Outcome
			obs.Records = checkpoint.Records
			switch checkpoint.Outcome {
			case "withdrawn":
				obs.Classification = "Withdrawn"
				obs.RecommendedAction = "Respect the publisher’s content directives."
			case "held":
				obs.Classification = "Held"
				obs.RecommendedAction = "Review the access decision in the scope report."
			case "blocked", "quarantined", "failed", "retry":
				if obs.Classification == "Unprotected" {
					obs.Classification = "Unknown"
				}
			}
		}
		if e = visit(obs); e != nil {
			return e
		}
	}
	return rows.Err()
}
