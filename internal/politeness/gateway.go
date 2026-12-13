// Package politeness mediates all origin traffic, including robots and browser resources.
package politeness

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/temoto/robotstxt"
	"stiletto/internal/datascope"
	"stiletto/internal/frontier"
	"stiletto/internal/guard"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type Ledger interface {
	Host(context.Context, string) (string, guard.Budget, error)
	SetHost(context.Context, string, string, guard.Budget) error
	Audit(context.Context, string, string, any) error
}
type host struct {
	mu        sync.Mutex
	group     *robotstxt.Group
	expires   time.Time
	policyErr error
}
type Gateway struct {
	s         spec.Spec
	scope     frontier.Scope
	send      sdk.Handler
	ledger    Ledger
	egress    string
	mu        sync.Mutex
	hosts     map[string]*host
	detectors []guard.Detector
}

func New(s spec.Spec, handler sdk.Handler, ledger Ledger, egress string, detectors ...guard.Detector) *Gateway {
	return &Gateway{s: s, scope: s.Allowed(), send: handler, ledger: ledger, egress: egress, hosts: map[string]*host{}, detectors: detectors}
}
func (g *Gateway) getHost(origin string) *host {
	g.mu.Lock()
	defer g.mu.Unlock()
	h := g.hosts[origin]
	if h == nil {
		h = &host{}
		g.hosts[origin] = h
	}
	return h
}
func Wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (g *Gateway) request(ctx context.Context, h *host, origin string, r sdk.Request) (sdk.Response, error) {
	stop, b, e := g.ledger.Host(ctx, origin)
	if e != nil {
		return sdk.Response{}, e
	}
	switch stop {
	case "rate-limit":
		return sdk.Response{}, sdk.ErrRateLimited
	case "soft-block":
		if time.Now().Before(b.Next) {
			return sdk.Response{}, sdk.ErrSoftBlocked
		}
		stop = ""
	case "":
	default:
		return sdk.Response{}, sdk.ErrBlocked
	}
	policy := g.s.Hosts[origin]
	target, _ := url.Parse(r.URL)
	next := b.Next
	var paths []string
	for prefix := range policy.PathDelays {
		if prefix == "/" || target.Path == prefix || strings.HasPrefix(target.Path, prefix+"/") {
			paths = append(paths, prefix)
			if b.PathNext[prefix].After(next) {
				next = b.PathNext[prefix]
			}
		}
	}
	if e = Wait(ctx, time.Until(next)); e != nil {
		return sdk.Response{}, e
	}
	gap := max(g.s.Limits.Delay, policy.Delay)
	if h.group != nil {
		gap = max(gap, h.group.CrawlDelay)
	}
	b.Park(time.Now().Add(gap))
	route, routed := g.s.Egress[origin]
	if routed && route.Requests > 0 && b.Dispatched >= int64(route.Requests) {
		return sdk.Response{}, fmt.Errorf("egress request budget exhausted for %s", route.ID)
	}
	if len(paths) > 0 && b.PathNext == nil {
		b.PathNext = map[string]time.Time{}
	}
	for _, key := range paths {
		b.PathNext[key] = time.Now().Add(policy.PathDelays[key])
	}
	b.Dispatched++
	if e = g.ledger.SetHost(ctx, origin, "", b); e != nil {
		return sdk.Response{}, e
	}
	res, fetchErr := g.send(ctx, r)
	signal := g.classify(res)
	if signal.Vendor == "" && policy.Vendor != "" {
		signal.Vendor = policy.Vendor
		signal.Evidence = append(signal.Evidence, "operator declaration")
	}
	if signal.Tier <= 2 {
		stop = signal.Kind
	}
	status := res.Status
	if fetchErr != nil {
		status = 503
	}
	b.Observe(time.Now(), status, res.Header, res.Duration, gap, policy.Margin)
	if signal.Tier == 2 {
		b.Gap = max(b.Gap, gap*4)
		b.Park(time.Now().Add(max(b.Gap, 5*time.Minute)))
	}
	if e = g.ledger.SetHost(ctx, origin, stop, b); e != nil {
		return res, e
	}
	details := map[string]any{"status": res.Status, "signal": signal, "kind": r.Kind, "egress": g.egress, "bytes": len(res.Body), "duration_ms": res.Duration.Milliseconds(), "gap_ms": b.Gap.Milliseconds(), "next": b.Next}
	if routed {
		details["egress"] = route.ID
		details["provider"] = route.Provider
		details["region"] = route.Region
		details["cost_micros"] = route.UnitMicros
	}
	if e = g.ledger.Audit(ctx, "request", r.URL, details); e != nil {
		return res, e
	}
	switch {
	case stop == "rate-limit":
		return res, sdk.ErrRateLimited
	case signal.Tier == 1:
		return res, sdk.ErrBlocked
	case signal.Tier == 2:
		return res, sdk.ErrSoftBlocked
	}
	if fetchErr != nil {
		return res, fetchErr
	}
	if res.Status == 408 || res.Status >= 500 {
		return res, fmt.Errorf("%w: HTTP %d", sdk.ErrTransient, res.Status)
	}
	return res, nil
}
func (g *Gateway) classify(res sdk.Response) guard.Signal {
	signal := guard.Detect(res.Status, res.Header, res.Body)
	for _, detector := range g.detectors {
		if alt, ok := detector.Detect(res.Status, res.Header, res.Body); ok && alt.Tier < signal.Tier {
			signal = alt
		}
	}
	return signal
}

// InspectRendered applies the same terminal host policy to a JS-generated DOM.
func (g *Gateway) InspectRendered(ctx context.Context, raw string, res sdk.Response) error {
	sig := g.classify(res)
	if sig.Tier > 2 {
		return nil
	}
	origin := frontier.Origin(raw)
	h := g.getHost(origin)
	h.mu.Lock()
	defer h.mu.Unlock()
	stop, b, e := g.ledger.Host(ctx, origin)
	if e != nil {
		return e
	}
	if stop == "" || stop == "soft-block" {
		stop = sig.Kind
	}
	if sig.Tier == 2 {
		b.Park(time.Now().Add(5 * time.Minute))
	}
	if e = g.ledger.SetHost(ctx, origin, stop, b); e != nil {
		return e
	}
	if e = g.ledger.Audit(ctx, "render_guard", raw, sig); e != nil {
		return e
	}
	if sig.Tier == 1 {
		return sdk.ErrBlocked
	}
	return sdk.ErrSoftBlocked
}

func (g *Gateway) robots(ctx context.Context, h *host, origin string) error {
	if time.Now().Before(h.expires) {
		return h.policyErr
	}
	h.group = nil
	h.policyErr = nil
	raw := origin + "/robots.txt"
	for hops := 0; hops <= 5; hops++ {
		res, e := g.request(ctx, h, origin, sdk.Request{Task: sdk.Task{URL: raw, Kind: "robots"}})
		if e != nil {
			return e
		}
		if res.Status == 404 || res.Status == 410 {
			h.expires = time.Now().Add(time.Hour)
			return nil
		}
		decision := datascope.Classify(res.Status, nil, res.Header, res.Body)
		if decision.Class == "SessionScoped" || decision.Class == "EntitlementGated" {
			h.policyErr = sdk.ErrRobotsDisallowed
			break
		}
		if Redirect(res.Status) {
			u, e := frontier.Normalize(raw, res.Header.Get("Location"))
			if e != nil || frontier.Origin(u) != origin {
				h.policyErr = sdk.ErrRobotsDisallowed
				break
			}
			raw = u
			continue
		}
		if res.Status != 200 || decision.Class != "Public" || strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "html") {
			h.policyErr = sdk.ErrRobotsDisallowed
			break
		}
		data, e := robotstxt.FromBytes(res.Body)
		if e != nil {
			h.policyErr = sdk.ErrRobotsDisallowed
			break
		}
		h.group = data.FindGroup("Stiletto")
		if h.group.CrawlDelay > 0 {
			stop, b, e := g.ledger.Host(ctx, origin)
			if e != nil {
				return e
			}
			b.Park(time.Now().Add(h.group.CrawlDelay))
			if e = g.ledger.SetHost(ctx, origin, stop, b); e != nil {
				return e
			}
		}
		h.expires = time.Now().Add(time.Hour)
		return nil
	}
	h.expires = time.Now().Add(time.Hour)
	h.policyErr = sdk.ErrRobotsDisallowed
	return h.policyErr
}
func Redirect(status int) bool {
	return status == 301 || status == 302 || status == 303 || status == 307 || status == 308
}
func (g *Gateway) Fetch(ctx context.Context, r sdk.Request) (sdk.Response, error) {
	raw, e := frontier.Normalize("", r.URL)
	if e != nil || !g.scope.Allows(raw) {
		return sdk.Response{}, sdk.ErrScope
	}
	r.URL = raw
	origin := frontier.Origin(raw)
	h := g.getHost(origin)
	h.mu.Lock()
	defer h.mu.Unlock()
	u, _ := url.Parse(raw)
	for attempt := 0; ; attempt++ {
		e = g.robots(ctx, h, origin)
		var res sdk.Response
		if e == nil {
			if h.group != nil && !h.group.Test(u.RequestURI()) {
				e = sdk.ErrRobotsDisallowed
			}
		}
		if ae := g.ledger.Audit(ctx, "robots", raw, map[string]any{"allowed": e == nil, "attempt": attempt + 1}); ae != nil {
			return res, ae
		}
		if e == nil {
			res, e = g.request(ctx, h, origin, r)
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if !errors.Is(e, sdk.ErrTransient) || attempt >= g.s.Limits.Retries {
			return res, e
		}
		// Rate and Retry-After waits are applied by request before each dispatch.
		delay := g.s.Limits.Delay * time.Duration(1<<attempt)
		jitter := time.Duration(rand.Float64() * float64(delay) / 4)
		if e = Wait(ctx, delay+jitter); e != nil {
			return res, e
		}
	}
}
func ValidatePublic(r sdk.Request, res sdk.Response) (datascope.Decision, error) {
	d := datascope.Classify(res.Status, r.Header, res.Header, res.Body)
	if d.Class != "Public" {
		return d, fmt.Errorf("%w: %s (%s)", sdk.ErrDataScope, d.Class, d.Reason)
	}
	return d, nil
}
