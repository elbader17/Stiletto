package politeness

import (
	"context"
	"mime"
	"net/http"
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

func (g *Gateway) robots(ctx context.Context, h *host, origin string) error {
	if time.Now().Before(h.expires) {
		return h.policyErr
	}
	raw := origin + "/robots.txt"
	// The shortest lifetime in the redirect chain limits reuse of the final policy.
	ttl := 24 * time.Hour
checkPolicy:
	for hops := 0; hops <= 5; hops++ {
		req := sdk.Request{Task: sdk.Task{URL: raw, Kind: "robots"}}
		if raw == h.policyURL {
			req.Header = make(http.Header)
			if etag := h.policyHeaders.Get("ETag"); etag != "" {
				req.Header.Set("If-None-Match", etag)
			}
			if modified := h.policyHeaders.Get("Last-Modified"); modified != "" {
				req.Header.Set("If-Modified-Since", modified)
			}
		}
		res, err := g.request(ctx, h, origin, req)
		if err != nil {
			return err
		}
		now := time.Now()
		meta := policyHeaders(nil, res.Header)
		d := datascope.Classify(res.Status, nil, res.Header, res.Body)
		if d.Class != "Public" && !(d.Class == "Unknown" && d.Reason == "non-success status") {
			break
		}
		if res.Status == http.StatusNotModified {
			if len(req.Header) == 0 || h.group == nil {
				break
			}
			if etag := res.Header.Get("ETag"); etag != "" && req.Header.Get("If-None-Match") != "" &&
				strings.TrimPrefix(etag, "W/") != strings.TrimPrefix(req.Header.Get("If-None-Match"), "W/") {
				break
			}
			meta = policyHeaders(h.policyHeaders, res.Header)
		}
		fresh, store := robotsFreshness(meta, now)
		ttl = min(ttl, fresh)
		if Redirect(res.Status) {
			location := res.Header.Get("Location")
			u, err := frontier.Normalize(raw, location)
			if location == "" || err != nil || frontier.Origin(u) != origin {
				break
			}
			raw = u
			continue
		}
		switch res.Status {
		case http.StatusNotFound, http.StatusGone:
			h.group = nil
		case http.StatusNotModified:
			// The validators refer to the parsed rules for this exact URL.
		case http.StatusOK:
			media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
			if err != nil || media != "text/plain" || d.Class != "Public" {
				break checkPolicy
			}
			data, err := robotstxt.FromBytes(res.Body)
			if err != nil {
				break checkPolicy
			}
			h.group = data.FindGroup("Stiletto")
		default:
			break checkPolicy
		}
		h.policyURL, h.policyHeaders = "", nil
		if store && h.group != nil {
			h.policyURL, h.policyHeaders = raw, meta
		}
		h.policyErr = nil
		h.expires = now.Add(ttl)
		if h.group != nil && h.group.CrawlDelay > 0 {
			stop, budget, err := g.ledger.Host(ctx, origin)
			if err != nil {
				return err
			}
			budget.Park(now.Add(h.group.CrawlDelay))
			return g.ledger.SetHost(ctx, origin, stop, budget)
		}
		return nil
	}
	h.group, h.policyHeaders, h.policyURL = nil, nil, ""
	h.expires = time.Now().Add(min(time.Hour, ttl))
	h.policyErr = sdk.ErrRobotsDisallowed
	return h.policyErr
}
