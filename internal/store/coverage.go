package store

import (
	"context"
	"encoding/json"
	"io"
	"stiletto/internal/guard"
)

type Observation struct {
	URL            string       `json:"url"`
	At             string       `json:"observed_at"`
	Egress         string       `json:"egress"`
	Status         int          `json:"status"`
	Classification string       `json:"classification"`
	Signal         guard.Signal `json:"signal"`
}

// Coverage reports the most recent measured response for each visited page.
func (s *DB) Coverage(ctx context.Context, w io.Writer) error {
	rows, e := s.reader().QueryContext(ctx, "SELECT url,at,details FROM events WHERE job=$1 AND kind='request' ORDER BY url,seq DESC", s.job)
	if e != nil {
		return e
	}
	defer rows.Close()
	enc := json.NewEncoder(w)
	last := ""
	for rows.Next() {
		var obs Observation
		var raw string
		if e = rows.Scan(&obs.URL, &obs.At, &raw); e != nil {
			return e
		}
		if obs.URL == last {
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
		obs.Egress = detail.Egress
		switch {
		case detail.Signal.Kind == "rate-limit":
			obs.Classification = "Rate-limited-only"
		case detail.Signal.Tier == 1:
			obs.Classification = "Protected"
		case detail.Signal.Tier == 2 || detail.Signal.Vendor != "":
			obs.Classification = "Soft-protected"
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
