package politeness

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/temoto/robotstxt"
	"stiletto/internal/datascope"
	"stiletto/internal/frontier"
	"stiletto/pkg/sdk"
)

// Keep only public policy cache metadata. A 304 can update these fields individually.
func policyHeaders(previous, response http.Header) http.Header {
	h := make(http.Header)
	for _, key := range []string{"ETag", "Last-Modified", "Cache-Control", "Expires"} {
		if values := response.Values(key); len(values) > 0 {
			h[http.CanonicalHeaderKey(key)] = values
		} else if values := previous.Values(key); len(values) > 0 {
			h[http.CanonicalHeaderKey(key)] = values
		}
	}
	for _, key := range []string{"Date", "Age"} {
		if value := response.Get(key); value != "" {
			h.Set(key, value)
		}
	}
	return h
}

// robotsFreshness uses a one-hour default and the 24-hour limit from RFC 9309.
// A zero lifetime requires a network check before using the policy again.
func robotsFreshness(h http.Header, now time.Time) (time.Duration, bool) {
	lifetime := time.Hour
	date, err := http.ParseTime(h.Get("Date"))
	if err != nil {
		date = now
	}
	if raw := h.Get("Expires"); raw != "" {
		end, err := http.ParseTime(raw)
		lifetime = 0
		if err == nil {
			lifetime = end.Sub(date)
		}
	}
	var noCache, hasMaxAge bool
	for _, line := range h.Values("Cache-Control") {
		for line != "" {
			var item string
			item, line = cutDirective(line)
			name, raw, _ := strings.Cut(strings.TrimSpace(item), "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "no-store":
				return 0, false
			case "no-cache":
				noCache = true
			case "max-age":
				raw = strings.TrimSpace(raw)
				if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
					raw = raw[1 : len(raw)-1]
				}
				n, err := strconv.ParseUint(raw, 10, 31)
				if err != nil || hasMaxAge {
					noCache = true
				} else {
					lifetime = time.Duration(n) * time.Second
				}
				hasMaxAge = true
			}
		}
	}
	if noCache {
		return 0, true
	}
	age := max(time.Duration(0), now.Sub(date))
	if n, err := strconv.ParseUint(strings.TrimSpace(h.Get("Age")), 10, 63); err == nil {
		age = max(age, time.Duration(min(n, uint64(1<<31)))*time.Second)
	}
	return max(time.Duration(0), min(lifetime, 24*time.Hour)-age), true
}

// Extension directives can contain quoted commas and escaped quotes.
func cutDirective(line string) (string, string) {
	quoted := false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			quoted = !quoted
		case '\\':
			if quoted {
				i++
			}
		case ',':
			if !quoted {
				return line[:i], line[i+1:]
			}
		}
	}
	return line, ""
}

// Only consider cookie-bearing text with an explicit group for this crawler.
// The robots parser also accepts arbitrary text as a file without restrictions.
var policyAgent = regexp.MustCompile(`(?im)^[ \t]*user-agent[ \t]*:[ \t]*(\*|stiletto)[ \t]*(#[^\r\n]*)?\r?$`)

// Only a measured robots 403 is reviewable. A deadline set by the
// publisher always takes precedence over the local minimum wait.
const policyReviewDelay = 15 * time.Minute

func (g *Gateway) policyReviewTime(ctx context.Context, origin string, next time.Time) (time.Time, error) {
	log, ok := g.ledger.(interface {
		RobotsDenial(context.Context, string, time.Time) (time.Time, error)
	})
	if !ok || !g.statelessRobots {
		return time.Time{}, nil
	}
	at, err := log.RobotsDenial(ctx, origin, next)
	if err != nil || at.IsZero() {
		return time.Time{}, err
	}
	until := at.Add(policyReviewDelay)
	if next.After(until) {
		until = next
	}
	return until, nil
}

// PolicyReviewTime returns zero for a stop that cannot be reviewed.
func (g *Gateway) PolicyReviewTime(ctx context.Context, origin string) (time.Time, error) {
	stop, b, err := g.ledger.Host(ctx, origin)
	if err != nil || stop != "deny" {
		return time.Time{}, err
	}
	return g.policyReviewTime(ctx, origin, b.Next)
}

func (g *Gateway) robots(ctx context.Context, h *host, origin string, review bool) error {
	if !review && time.Now().Before(h.expires) {
		return h.policyErr
	}
	raw := origin + "/robots.txt"
	// The shortest lifetime in the redirect chain limits reuse of the final policy.
	ttl := 24 * time.Hour
	reject := func(status int, kind, reason string) error {
		h.group, h.sitemaps, h.policyHeaders, h.policyURL = nil, nil, nil, ""
		h.expires = time.Now().Add(min(time.Hour, ttl))
		h.policyErr = policyError(origin, status, kind, reason, "Review the published policy or contact the site owner.", sdk.ErrRobotsDisallowed)
		return h.policyErr
	}
	for hops := 0; hops <= 5; hops++ {
		req := sdk.Request{Task: sdk.Task{URL: raw, Kind: "robots"}}
		if !review && raw == h.policyURL {
			req.Header = make(http.Header)
			if etag := h.policyHeaders.Get("ETag"); etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
			if modified := h.policyHeaders.Get("Last-Modified"); modified != "" {
				req.Header.Set("If-Modified-Since", modified)
			}
		}
		res, err := g.request(ctx, h, origin, req, review)
		if err != nil {
			// An existing origin stop prevents dispatch, including the policy
			// request. Preserve the original stop and its last measured evidence.
			if res.Status == 0 && (errors.Is(err, sdk.ErrBlocked) || errors.Is(err, sdk.ErrRateLimited) || errors.Is(err, sdk.ErrSoftBlocked)) {
				return err
			}
			return policyRequestError(origin, res.Status, err)
		}
		if review && (res.Status != http.StatusOK || !policyAgent.Match(res.Body)) {
			return reject(res.Status, "unusable_response", "Policy review requires explicit rules for this crawler")
		}
		now := time.Now()
		meta := policyHeaders(nil, res.Header)
		headers := res.Header
		// A cookie offered alongside rules is never accepted by a stateless
		// client. Keep all other privacy checks, including Vary and private.
		if g.statelessRobots && res.Status == http.StatusOK && len(headers.Values("Set-Cookie")) > 0 && policyAgent.Match(res.Body) {
			headers = headers.Clone()
			headers.Del("Set-Cookie")
		}
		d := datascope.Classify(res.Status, req.Header, headers, res.Body)
		if d.Class != "Public" && !(d.Class == "Unknown" && d.Reason == "non-success status") {
			return reject(res.Status, "unusable_response", "Policy response withheld due to "+d.Reason)
		}
		if res.Status == http.StatusNotModified {
			if len(req.Header) == 0 || h.group == nil {
				return reject(res.Status, "invalid_validator", "No matching cached rules for this response")
			}
			if etag := res.Header.Get("ETag"); etag != "" && req.Header.Get("If-None-Match") != "" &&
				strings.TrimPrefix(etag, "W/") != strings.TrimPrefix(req.Header.Get("If-None-Match"), "W/") {
				return reject(res.Status, "invalid_validator", "The policy ETag changed during revalidation")
			}
			meta = policyHeaders(h.policyHeaders, res.Header)
		}
		fresh, store := robotsFreshness(meta, now)
		ttl = min(ttl, fresh)
		if Redirect(res.Status) {
			location := res.Header.Get("Location")
			u, err := frontier.Normalize(raw, location)
			if location == "" || err != nil || frontier.Origin(u) != origin {
				return reject(res.Status, "redirect", "The policy redirect is invalid or leaves the origin")
			}
			raw = u
			continue
		}
		switch res.Status {
		case http.StatusNotFound, http.StatusGone:
			h.group = nil
			h.sitemaps = nil
		case http.StatusNotModified:
			// The validators refer to the parsed rules for this exact URL.
		case http.StatusOK:
			media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
			if err != nil || media != "text/plain" || d.Class != "Public" {
				return reject(res.Status, "content_type", "Expected a public text/plain robots.txt response")
			}
			data, err := robotstxt.FromBytes(res.Body)
			if err != nil {
				return reject(res.Status, "parse", "The published crawl policy could not be parsed")
			}
			h.group = data.FindGroup("Stiletto")
			h.sitemaps = data.Sitemaps
		default:
			return reject(res.Status, "http", "Unexpected response from the policy endpoint")
		}
		h.policyURL, h.policyHeaders = "", nil
		if store && h.group != nil {
			h.policyURL, h.policyHeaders = raw, meta
		}
		h.policyErr = nil
		h.expires = now.Add(ttl)
		if review || h.group != nil && h.group.CrawlDelay > 0 {
			stop, budget, err := g.ledger.Host(ctx, origin)
			if err != nil {
				return err
			}
			if review {
				if stop != "deny" || h.group == nil {
					return sdk.ErrBlocked
				}
				stop = ""
			}
			if h.group != nil && h.group.CrawlDelay > 0 {
				budget.Park(now.Add(h.group.CrawlDelay))
			}
			return g.ledger.SetHost(ctx, origin, stop, budget)
		}
		return nil
	}
	return reject(0, "redirect", "The policy redirect limit was exceeded")
}
