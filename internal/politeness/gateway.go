// Package politeness mediates all origin traffic, including robots and browser resources.
package politeness

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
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
	mu            sync.Mutex
	group         *robotstxt.Group
	sitemaps      []string
	expires       time.Time
	policyErr     error
	policyURL     string
	policyHeaders http.Header
}
type Gateway struct {
	s               spec.Spec
	scope           frontier.Scope
	send            sdk.Handler
	ledger          Ledger
	egress          string
	mu              sync.Mutex
	hosts           map[string]*host
	detectors       []guard.Detector
	statelessRobots bool
}

func New(s spec.Spec, handler sdk.Handler, ledger Ledger, egress string, detectors ...guard.Detector) *Gateway {
	return &Gateway{s: s, scope: s.Allowed(), send: handler, ledger: ledger, egress: egress, hosts: map[string]*host{}, detectors: detectors}
}

// NewWithStatelessRobots permits an unsolicited cookie on a public robots file
// only. The handler must never persist or send cookies. Pages remain subject
// to ValidatePublic and the gateway still inspects the full response for blocks.
func NewWithStatelessRobots(s spec.Spec, handler sdk.Handler, ledger Ledger, egress string) *Gateway {
	g := New(s, handler, ledger, egress)
	g.statelessRobots = true
	return g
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
func (g *Gateway) request(ctx context.Context, h *host, origin string, r sdk.Request, review bool) (sdk.Response, error) {
	stop, b, e := g.ledger.Host(ctx, origin)
	if e != nil {
		return sdk.Response{}, e
	}
	// A policy review keeps the persisted denial throughout dispatch and
	// parsing. It cannot send a page, subresource, or redirected request.
	held := ""
	if review {
		if !g.statelessRobots || stop != "deny" || r.Kind != "robots" || r.URL != origin+"/robots.txt" {
			return sdk.Response{}, sdk.ErrBlocked
		}
		until, err := g.policyReviewTime(ctx, origin, b.Next)
		if err != nil {
			return sdk.Response{}, err
		}
		if until.IsZero() || time.Now().Before(until) {
			return sdk.Response{}, sdk.ErrBlocked
		}
		held, stop = stop, ""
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
	if e = g.ledger.SetHost(ctx, origin, held, b); e != nil {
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
	persist := stop
	if review && stop != "challenge" {
		persist = held
	}
	if e = g.ledger.SetHost(ctx, origin, persist, b); e != nil {
		return res, e
	}
	details := map[string]any{"status": res.Status, "signal": signal, "kind": r.Kind, "egress": g.egress, "bytes": len(res.Body), "duration_ms": res.Duration.Milliseconds(), "gap_ms": b.Gap.Milliseconds(), "next": b.Next}
	if review {
		details["review"] = true
	}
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

func Redirect(status int) bool {
	return status == 301 || status == 302 || status == 303 || status == 307 || status == 308
}
func (g *Gateway) Fetch(ctx context.Context, r sdk.Request) (sdk.Response, error) {
	return g.fetch(ctx, r, false)
}

// ReviewPolicyAndFetch is for a new interactive run after an audited robots
// denial has cooled down. Only fresh, explicit rules can release the stop.
func (g *Gateway) ReviewPolicyAndFetch(ctx context.Context, r sdk.Request) (sdk.Response, error) {
	if !g.statelessRobots || r.Kind != "page" || len(g.s.Seeds) != 1 || r.URL != g.s.Seeds[0] {
		return sdk.Response{}, sdk.ErrScope
	}
	return g.fetch(ctx, r, true)
}

func (g *Gateway) fetch(ctx context.Context, r sdk.Request, review bool) (sdk.Response, error) {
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
		e = g.robots(ctx, h, origin, review)
		var res sdk.Response
		if e == nil {
			if h.group != nil && !h.group.Test(u.RequestURI()) {
				e = policyError(origin, 0, "disallowed", "The published crawl rules exclude this path", "Respect the current crawl policy.", sdk.ErrRobotsDisallowed)
			}
		}
		decision := map[string]any{"allowed": e == nil, "attempt": attempt + 1}
		var failure *PolicyError
		if errors.As(e, &failure) {
			// Cached policy errors may be reused. Attach attempts to a copy.
			issue := failure.Issue
			issue.Attempts = attempt + 1
			decision["issue"] = issue
			e = &PolicyError{Issue: issue, cause: failure.cause}
		}
		if ae := g.ledger.Audit(ctx, "robots", raw, decision); ae != nil {
			return res, ae
		}
		if e == nil {
			res, e = g.request(ctx, h, origin, r, false)
		}
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if review || !errors.Is(e, sdk.ErrTransient) || attempt >= g.s.Limits.Retries {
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

// Sitemaps returns published references from the policy already read for this origin.
func (g *Gateway) Sitemaps(raw string) []string {
	h := g.getHost(frontier.Origin(raw))
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sitemaps...)
}
