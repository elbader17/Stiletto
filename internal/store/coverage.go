package store

import (
	"context"
	"encoding/json"
	"io"

	"stiletto/internal/guard"
)

type Observation struct {
	URL               string       `json:"url"`
	At                string       `json:"observed_at"`
	Egress            string       `json:"egress"`
	Status            int          `json:"status"`
	Classification    string       `json:"classification"`
	Signal            guard.Signal `json:"signal"`
	RecommendedAction string       `json:"recommended_action,omitempty"`
}

// Coverage reports the most recent measured response for each visited page.
func (s *DB) Coverage(ctx context.Context, w io.Writer) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT url,at,kind,details FROM events WHERE job=$1 AND kind IN ('request','render_guard') ORDER BY url,seq DESC", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	enc := json.NewEncoder(w)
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
		if e = enc.Encode(obs); e != nil {
			return e
		}
	}
	return rows.Err()
}
