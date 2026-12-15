// Package photo collects optional public images through the crawl gateway.
// Export is strictly offline, including after a download failed.
package photo

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/png"
	"mime"
	"slices"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"stiletto/internal/datascope"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/internal/store"
	"stiletto/pkg/sdk"
)

func Enabled(s spec.Spec) bool {
	return s.Assets != nil && s.Assets.Images.Enabled && s.Assets.Images.Download
}

type Stats = store.ImageStats

func fields(s spec.Spec) []string {
	if f := s.Assets.Images.Fields; len(f) > 0 {
		return f
	}
	var names []string
	for _, n := range s.Names() {
		v := strings.ToLower(n)
		if strings.Contains(v, "image") || strings.Contains(v, "photo") || strings.Contains(v, "thumbnail") || v == "picture" || v == "gallery" || v == "img" {
			names = append(names, n)
		}
	}
	return names
}

func urls(r sdk.Record, name string) []string {
	if r.Scope != "Public" || r.Status != "verified" {
		return nil
	}
	val := r.Fields[name]
	var list []any
	switch v := val.(type) {
	case []any:
		list = v
	case string:
		if !strings.HasPrefix(strings.TrimSpace(v), "[") || json.Unmarshal([]byte(v), &list) != nil {
			list = []any{v}
		}
	}
	var out []string
	for _, v := range list {
		if obj, ok := v.(map[string]any); ok {
			v = obj["url"]
		}
		if raw, ok := v.(string); ok && strings.TrimSpace(raw) != "" {
			if u, err := frontier.Normalize(r.URL, raw); err == nil {
				out = append(out, u)
			}
		}
	}
	return out
}

// Each distinct public image URL has one outcome per collection.
// Skipped remains the total of restricted, failed and over-limit URLs.
type decision struct {
	Outcome string           `json:"outcome"`
	Reason  string           `json:"reason,omitempty"`
	Status  int              `json:"status,omitempty"`
	Policy  *sdk.RobotsIssue `json:"issue,omitempty"`
}

func Collect(ctx context.Context, s spec.Spec, db *store.DB, g *politeness.Gateway, fresh bool) (Stats, error) {
	stats := Stats{Reasons: map[string]int{}}
	o := s.Assets.Images
	names := fields(s)
	allowed := s.Allowed()
	eligible := map[string]bool{}
	var urlsInOrder []string
	// Close the reader before gateway and audit writes on SQLite.
	err := db.EachRecord(ctx, func(r sdk.Record) error {
		for _, name := range names {
			for _, u := range urls(r, name) {
				if _, ok := eligible[u]; !ok {
					urlsInOrder = append(urlsInOrder, u)
				}
				eligible[u] = eligible[u] || !r.NoImages
			}
		}
		return nil
	})
	if err != nil {
		return stats, err
	}
	stats.Found = len(urlsInOrder)
	var mu sync.Mutex
	record := func(ctx context.Context, u string, d decision) error {
		if err := db.Audit(ctx, "image", u, d); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		switch d.Outcome {
		case "downloaded":
			stats.Downloaded++
		case "cached":
			stats.Cached++
		case "restricted":
			stats.Restricted++
		case "limited":
			stats.Limited++
		case "failed":
			stats.Failed++
		case "blocked":
			stats.Blocked = true
			stats.Restricted++
		}
		if d.Reason != "" {
			stats.Skipped++
			stats.Reasons[d.Reason]++
		}
		return nil
	}

	// Reserve the image limit in catalog order before any requests start.
	// Group by origin so a slow host cannot occupy every worker.
	byOrigin := map[string][]string{}
	var origins []string
	attempted := 0
	workers := imageWorkers(s)
	for _, u := range urlsInOrder {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		var d decision
		switch {
		case !eligible[u]:
			d = decision{Outcome: "restricted", Reason: "Page prohibits image indexing"}
		case !allowed.Allows(u):
			d = decision{Outcome: "restricted", Reason: "Outside spider scope"}
		case attempted >= o.Limit:
			d = decision{Outcome: "limited", Reason: "Image collection limit reached"}
		default:
			attempted++
			origin := ""
			if workers > 1 {
				origin = frontier.Origin(u)
			}
			if len(byOrigin[origin]) == 0 {
				origins = append(origins, origin)
			}
			byOrigin[origin] = append(byOrigin[origin], u)
			continue
		}
		if err := record(ctx, u, d); err != nil {
			return stats, err
		}
	}

	pixels := semaphore.NewWeighted(maxPixels)
	group, workCtx := errgroup.WithContext(ctx)
	group.SetLimit(workers)
	for _, origin := range origins {
		if workCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			for _, u := range byOrigin[origin] {
				if err := workCtx.Err(); err != nil {
					return err
				}
				d, err := collectOne(workCtx, s, db, g, u, fresh, pixels)
				if err != nil {
					return err
				}
				if err := record(workCtx, u, d); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return stats, err
	}
	return stats, db.Audit(ctx, "image_summary", "", stats)
}

const maxPixels = 24_000_000

// Budget the encoded responses separately from full-resolution decodes.
// One allowed image may exceed the target, in which case it runs alone.
func imageWorkers(s spec.Spec) int {
	perImage := min(s.Limits.Bytes, s.Assets.Images.ByteLimit())
	return max(1, min(s.Limits.Workers, int((32<<20)/max(1, perImage))))
}

func collectOne(ctx context.Context, s spec.Spec, db *store.DB, g *politeness.Gateway, u string, fresh bool, pixels *semaphore.Weighted) (decision, error) {
	cachedAt, e := db.PhotoTime(ctx, u)
	cached := e == nil
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return decision{}, e
	}
	ttl := s.TTL("images")
	if cached && ((ttl == 0 && !fresh) || (ttl > 0 && time.Since(time.UnixMilli(cachedAt)) < ttl)) {
		return decision{Outcome: "cached"}, nil
	}
	res, e := g.Fetch(ctx, sdk.Request{Task: sdk.Task{URL: u, Kind: "image"}, MaxBytes: s.Assets.Images.ByteLimit()})
	if ctx.Err() != nil {
		return decision{}, ctx.Err()
	}
	if errors.Is(e, store.ErrState) {
		return decision{}, e
	}
	var d decision
	var format string
	if e != nil {
		d = decision{Outcome: "failed", Reason: "Image request failed"}
		if errors.Is(e, sdk.ErrRobotsDisallowed) || errors.Is(e, sdk.ErrDataScope) || errors.Is(e, sdk.ErrScope) {
			d = decision{Outcome: "restricted", Reason: "Access restricted"}
		}
		if errors.Is(e, sdk.ErrBlocked) || errors.Is(e, sdk.ErrRateLimited) || errors.Is(e, sdk.ErrSoftBlocked) {
			d = decision{Outcome: "blocked", Reason: "Origin stopped by access policy"}
		}
		var policy *politeness.PolicyError
		if errors.As(e, &policy) {
			d.Policy = &policy.Issue
			d.Reason = policy.Issue.Reason
			if d.Outcome != "blocked" && policy.Issue.Kind != "disallowed" {
				d.Outcome = "failed"
			}
		} else if strings.Contains(e.Error(), "byte limit") {
			d.Reason = "Image exceeds byte limit"
		}
	} else {
		format, d = validate(ctx, res, s.Assets.Images, pixels)
		if err := ctx.Err(); err != nil {
			return decision{}, err
		}
	}
	d.Status = res.Status
	if d.Outcome != "downloaded" {
		if cached {
			return d, db.SavePhoto(ctx, u, "", nil)
		}
		return d, nil
	}
	return d, db.SavePhoto(ctx, u, format, res.Body)
}

func validate(ctx context.Context, res sdk.Response, o spec.Images, pixels *semaphore.Weighted) (string, decision) {
	d := datascope.Image(res.Status, res.Header, res.Body)
	if d.Class != "Public" {
		if d.Class == "Unknown" && d.Reason != "unspecified variation" {
			reason := "Unsupported image response"
			if res.Status != 200 {
				reason = fmt.Sprintf("Image request returned HTTP %d", res.Status)
			}
			return "", decision{Outcome: "failed", Reason: reason}
		}
		return "", decision{Outcome: "restricted", Reason: d.Reason}
	}
	tags := extract.Directives(strings.Join(res.Header.Values("X-Robots-Tag"), ","))
	for _, tag := range []string{"none", "noindex", "noarchive", "noimageindex"} {
		if tags[tag] {
			return "", decision{Outcome: "restricted", Reason: "X-Robots-Tag: " + tag}
		}
	}
	if strings.Contains(strings.ToLower(strings.Join(res.Header.Values("Cache-Control"), ",")), "no-store") {
		return "", decision{Outcome: "restricted", Reason: "Cache-Control: no-store"}
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	cfg, format, e := image.DecodeConfig(bytes.NewReader(res.Body))
	switch {
	case int64(len(res.Body)) > o.ByteLimit():
		return "", decision{Outcome: "failed", Reason: "Image exceeds byte limit"}
	case e != nil || ct != "image/"+format:
		return "", decision{Outcome: "failed", Reason: "Invalid image or mismatched media type"}
	case cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPixels/cfg.Height:
		return "", decision{Outcome: "failed", Reason: "Invalid image dimensions"}
	case !slices.Contains(o.Formats, format):
		return "", decision{Outcome: "failed", Reason: "Image format excluded by spider"}
	}
	size := int64(cfg.Width * cfg.Height)
	if err := pixels.Acquire(ctx, size); err != nil {
		return "", decision{Outcome: "failed", Reason: "Image validation canceled"}
	}
	defer pixels.Release(size)
	if _, _, e = image.Decode(bytes.NewReader(res.Body)); e != nil {
		return "", decision{Outcome: "failed", Reason: "Invalid image body"}
	}
	return format, decision{Outcome: "downloaded"}
}
