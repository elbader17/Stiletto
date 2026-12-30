package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"golang.org/x/net/publicsuffix"
	"stiletto/internal/cli"
	"stiletto/internal/datascope"
	"stiletto/internal/extract"
	"stiletto/internal/fetch"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type emitFunc func(kind, message string, data any)

var errPriorBlock = fmt.Errorf("previous block: %w", sdk.ErrBlocked)
var errVerification = errors.New("The page redirected to an access check. Stiletto stopped.")

// A permanent robots redirect is not permission to fetch the original page.
// Only for a bare HTTPS homepage, start over at its exact www counterpart.
// Never forward a user-supplied path or query to another origin.
func canonicalHome(page, policy string, res sdk.Response) string {
	if res.Status != http.StatusMovedPermanently && res.Status != http.StatusPermanentRedirect {
		return ""
	}
	u, err := url.Parse(page)
	if err != nil || u.Scheme != "https" || u.Host != u.Hostname() || page != "https://"+u.Host+"/" || policy != page+"robots.txt" {
		return ""
	}
	base, err := publicsuffix.EffectiveTLDPlusOne(u.Host)
	if err != nil || (u.Host != base && u.Host != "www."+base) {
		return ""
	}
	alias := "https://" + base + "/"
	if u.Host == base {
		alias = "https://www." + base + "/"
	}
	target, err := frontier.Normalize(policy, res.Header.Get("Location"))
	if err != nil || target != alias+"robots.txt" {
		return ""
	}
	return alias
}

func (s *server) run(ctx context.Context, j job, emit emitFunc) error {
	raw, err := frontier.Normalize("", j.URL)
	if err != nil {
		return errors.New("Enter an HTTP or HTTPS URL without credentials.")
	}
	sp := spec.Spec{
		Version: 1, Name: "console", Contact: s.contact, Seeds: []string{raw},
		Limits: spec.Limits{Workers: 2, Pages: j.Pages, Delay: time.Second, Timeout: 15 * time.Second, Bytes: 4 << 20},
	}
	client, err := fetch.NewWithDialer(s.contact, "", sp.Limits.Timeout, maxSitemapBytes, &net.Dialer{Control: s.checkAddress})
	if err != nil {
		return err
	}
	defer client.Close()
	return s.crawl(ctx, j, emit, sp, client.Fetch)
}

func (s *server) resume(ctx context.Context, origin string) error {
	// An explicit new run may resume after the saved rate-limit wait.
	stop, budget, err := s.db.Host(ctx, origin)
	if err != nil {
		return err
	}
	if stop == "rate-limit" && !time.Now().Before(budget.Next) {
		return s.db.SetHost(ctx, origin, "", budget)
	}
	return nil
}

type policyPause struct {
	until    time.Time
	previous bool
}

func (p *policyPause) Error() string {
	reason := "robots.txt returned HTTP 403. Stiletto did not request the page."
	if p.previous {
		reason = "Still waiting after an HTTP 403 from robots.txt."
	}
	// Round up so a click exactly at the displayed second is eligible.
	when := p.until.Local().Add(time.Second - time.Nanosecond).Truncate(time.Second)
	return reason + " You can check the rules again after " + when.Format("Jan 2 at 15:04:05 MST") + "."
}

func (p *policyPause) Unwrap() error { return sdk.ErrBlocked }

// Only the submitted URL can initiate a review, never a discovered link.
func (a *attempts) firstPage(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	origin := frontier.Origin(req.URL)
	until, err := a.gateway.PolicyReviewTime(ctx, origin)
	if err != nil {
		return sdk.Response{}, err
	}
	var res sdk.Response
	switch {
	case until.IsZero():
		res, err = a.gateway.Fetch(ctx, req)
	case time.Now().Before(until):
		return res, &policyPause{until: until, previous: true}
	default:
		a.emit("attempt", "Checking robots.txt again", nil)
		res, err = a.gateway.ReviewPolicyAndFetch(ctx, req)
	}
	var policy *politeness.PolicyError
	if errors.As(err, &policy) && policy.Issue.HTTPStatus == http.StatusForbidden && policy.Issue.Kind == "access_block" {
		if next, e := a.gateway.PolicyReviewTime(ctx, origin); e == nil && !next.IsZero() {
			return res, &policyPause{until: next}
		}
	}
	return res, err
}

func (s *server) crawl(ctx context.Context, j job, emit emitFunc, sp spec.Spec, request sdk.Handler) error {
	a := &attempts{server: s, job: j, emit: emit, spec: sp, request: request, target: sp.Seeds[0]}
	// Explicit imports are independent actions. They never participate in discovery.
	if j.Mode == "unsplash-api" || j.Mode == "unsplash-lite" {
		u, _ := url.Parse(a.target)
		q, ok := photoTarget(u)
		if !ok || s.unsplash == nil {
			return sdk.ErrScope
		}
		a.job.Mode = "auto"
		a.job.Brain = "off"
		if j.Mode == "unsplash-lite" {
			return a.unsplashLite(ctx, q)
		}
		a.tryUnsplashAPI(ctx, q)
		return ctx.Err()
	}
	if a.hasBrain() {
		if j.Brain == "minimax" {
			emit("brain", "MiniMax selected · waiting for public data to analyze", nil)
		}
		defer func() {
			if a.patternCalls == 0 && !a.hasResults() && ctx.Err() == nil {
				emit("brain", a.brainName()+" · no public structure to analyze. No extraction plan was requested.", nil)
			}
		}()
	}
	err := a.pages(ctx)
	if a.hasResults() || ctx.Err() != nil || j.Mode == "css" || errors.Is(err, errPrivate) || errors.Is(err, errWithdrawn) {
		return err
	}
	var policy *politeness.PolicyError
	if errors.As(err, &policy) && policy.Issue.Kind == "disallowed" {
		return err
	}
	return a.recoverData(ctx, err)
}

func (a *attempts) pages(ctx context.Context) error {
	s, j, emit, sp := a.server, a.job, a.emit, a.spec
	raw := sp.Seeds[0]
	if err := s.resume(ctx, frontier.Origin(raw)); err != nil {
		return err
	}
	var alias string
	send := func(ctx context.Context, r sdk.Request) (sdk.Response, error) {
		if r.Kind == "robots" {
			emit("info", "Checking "+frontier.Origin(r.URL)+"/robots.txt", nil)
		} else if r.Kind == "page" {
			emit("access", "Rules verified · requesting page", nil)
			emit("info", "Downloading "+r.URL, nil)
		} else {
			emit("info", "Downloading "+r.URL, nil)
		}
		res, e := a.fetch(ctx, r)
		if e == nil {
			if r.Kind == "robots" {
				alias = canonicalHome(raw, r.URL, res)
			}
			emit("http", fmt.Sprintf("HTTP %d · %d bytes · %d ms", res.Status, len(res.Body), res.Duration.Milliseconds()), nil)
		}
		return res, e
	}
	a.gateway = politeness.NewWithStatelessRobots(sp, send, s.db, "direct")
	visited := map[string]bool{}
	for page := 1; page <= j.Pages; page++ {
		current, _ := url.Parse(raw)
		emit("page", fmt.Sprintf("Page %d · %s", page, current.Host), nil)
		req := sdk.Request{Task: sdk.Task{URL: raw, Kind: "page"}}
		var res sdk.Response
		var err error
		for hops := 0; ; hops++ {
			if visited[raw] || hops > 5 {
				return errors.New("The site repeated a page or redirected too many times.")
			}
			visited[raw] = true
			a.target = raw
			req.URL = raw
			alias = ""
			if page == 1 && hops == 0 {
				res, err = a.firstPage(ctx, req)
			} else {
				res, err = a.gateway.Fetch(ctx, req)
			}
			if err != nil {
				var pause *policyPause
				if errors.As(err, &pause) {
					return err
				}
				var policy *politeness.PolicyError
				if res.Status == 0 && errors.Is(err, sdk.ErrBlocked) && !errors.As(err, &policy) {
					return errPriorBlock
				}
				if !j.SameOriginOnly && page == 1 && hops == 0 && alias != "" && errors.As(err, &policy) && policy.Issue.Kind == "redirect" {
					raw = alias
					sp.Seeds = []string{raw}
					emit("redirect", "The site redirects its rules to "+strings.TrimPrefix(raw, "https://")+"robots.txt", nil)
					if err := s.resume(ctx, frontier.Origin(raw)); err != nil {
						return err
					}
					a.gateway = politeness.NewWithStatelessRobots(sp, send, s.db, "direct")
					continue
				}
				return err
			}
			if !politeness.Redirect(res.Status) {
				break
			}
			location := res.Header.Get("Location")
			raw, err = frontier.Normalize(raw, location)
			if location == "" || err != nil || !sp.Allowed().Allows(raw) {
				return errors.New("The redirect leaves the original site. Paste the final URL.")
			}
			u, _ := url.Parse(raw)
			if u.Path == "/.within.website" || strings.HasPrefix(u.Path, "/.within.website/") {
				return errVerification
			}
			if d := datascope.Classify(res.Status, req.Header, res.Header, res.Body); d.Class != "Unknown" || d.Reason != "non-success status" {
				return sdk.ErrDataScope
			}
			emit("info", "Same-origin redirect", nil)
		}
		if res.Status >= 400 {
			return fmt.Errorf("The site returned HTTP %d. Check the link.", res.Status)
		}
		if _, err = politeness.ValidatePublic(req, res); err != nil {
			return err
		}
		ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
		robots := strings.Join(res.Header.Values("X-Robots-Tag"), ",")
		emit("ok", "Public access · "+ct, nil)
		tags := extract.Directives(robots)
		a.noFollow = tags["nofollow"]
		a.noImages = tags["noimageindex"]
		if excluded(robots) {
			return errWithdrawn
		}
		if j.Mode == "auto" && !a.hasResults() && (isFeedMedia(ct) || dataKind(ct) != "") {
			err := a.consumeData(ctx, raw, res.Body, ct, robots)
			if !a.hasResults() && !a.noFollow && ctx.Err() == nil {
				if ok, e := a.trySources(ctx, a.discover(raw, nil, res.Header)); ok || e != nil {
					return e
				}
			}
			return err
		}
		draft := sp
		draft.Seeds = []string{raw}
		label, err := infer(&draft, j, res.Body, ct, robots)
		if err != nil {
			return err
		}
		x, err := extract.Compile(draft)
		if err != nil {
			return fmt.Errorf("Check the selector: %w", err)
		}
		result, err := x.ExtractContext(ctx, raw, res.Body, ct, robots)
		if err != nil {
			return fmt.Errorf("Could not extract the fields: %w", err)
		}
		if result.Withdrawn {
			return errWithdrawn
		}
		names := draft.Names()
		html := ct == "text/html" || ct == "application/xhtml+xml"
		adapted := false
		if html {
			if rows, why, ok := a.adaptHTML(ctx, raw, res.Body, result.Records, draft.Items, result.NoImages); ok {
				result.Records, label, names, adapted = rows, why, recordNames(rows), true
				if a.brainSelector != "" {
					draft.Items = a.brainSelector
				}
			}
		}
		if j.Mode == "links" && len(result.Records) == 0 {
			if doc, err := goquery.NewDocumentFromReader(bytes.NewReader(res.Body)); err == nil {
				a.noFollow = a.noFollow || extract.Directives(extract.MetaRobots(doc))["nofollow"]
			}
		}
		if !a.hasResults() && html && (j.Mode == "images" || j.Mode == "auto" && (draft.Items == "" || len(result.Records) == 0)) {
			if j.Mode == "images" {
				result.Records = nil
			}
			ok, err := a.alternateHTML(ctx, req, res, robots, result.Records, false)
			if err != nil {
				return err
			}
			if ok {
				return ctx.Err()
			}
		}
		if !a.hasResults() && j.Mode == "auto" && html && draft.Items == "" && titleOnly(result.Records) && (len(a.gateway.Sitemaps(raw)) > 0 || a.publisher() != "") {
			if err := a.recoverData(ctx, nil); err != nil || a.hasResults() {
				return err
			}
		}
		if !adapted && a.scanRecords() && len(result.Records) > 0 {
			if a.brainMatched {
				emit("warn", "The structure changed. Pagination stopped to avoid mixing results.", nil)
				return nil
			}
			emit("warn", "Using the fields Stiletto detected.", nil)
		}
		if len(result.Records) > 0 {
			a.plan(raw, ct, label, draft.Items+draft.JSONItems, draft.Follow, names)
		}
		count := 0
		for _, row := range result.Records {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if a.total >= maxRecords {
				emit("warn", "Reached the 1,000-record limit.", nil)
				return nil
			}
			if j.Mode == "css" {
				src := row.Provenance["value"]
				src.Selector = j.Selector
				row.Provenance["value"] = src
			}
			emit("row", "", map[string]any{"fields": row.Fields, "sources": row.Provenance, "url": row.URL})
			a.total++
			count++
		}
		emit("ok", fmt.Sprintf("Records extracted on this page: %d", count), nil)
		if len(result.Links) == 0 || visited[result.Links[0]] || !sp.Allowed().Allows(result.Links[0]) {
			break
		}
		raw = result.Links[0]
		if page == j.Pages {
			emit("next", "Another page is available", raw)
		} else {
			emit("info", "Next page · "+draft.Follow, nil)
		}
	}
	return nil
}

func infer(s *spec.Spec, j job, body []byte, ct, robots string) (string, error) {
	html := ct == "text/html" || ct == "application/xhtml+xml"
	if !html && ct != "text/csv" && ct != "application/json" && !strings.HasSuffix(ct, "+json") {
		return "", errors.New("This console supports HTML, CSV and JSON.")
	}
	if j.Mode != "auto" && !html {
		return "", errors.New("Choose Automatic for JSON or CSV.")
	}
	switch j.Mode {
	case "auto":
		if err := cli.Infer(s, body, ct, robots); err != nil {
			if strings.Contains(err.Error(), "content directives") {
				return "", errWithdrawn
			}
			return "", fmt.Errorf("Could not parse the page: %w", err)
		}
		switch {
		case ct == "text/csv":
			return "CSV · column headers", nil
		case !html:
			if s.JSONItems == "" {
				return "JSONPath · root object", nil
			}
			return "JSONPath · " + s.JSONItems, nil
		case s.Items != "":
			return "HTML listing · CSS " + s.Items, nil
		case linkDirectory(body):
			s.Items = directoryLinks
			s.Fields = map[string]spec.Field{"text": {CSS: "option"}, "href": {CSS: "option", Attr: "value"}}
			return "Directory · menu links", nil
		default:
			s.Fields["description"] = spec.Field{Sources: []spec.Field{{JSONLD: "$.description"}, {Meta: "og:description"}, {Meta: "description"}, {CSS: "p"}}}
			s.Fields["price"] = spec.Field{Sources: []spec.Field{{JSONLD: "$.offers.price"}, {Meta: "product:price:amount"}, {CSS: ".price"}}}
			return "HTML page · JSON-LD, metadata and CSS", nil
		}
	case "links":
		s.Items = "a[href]"
		s.Fields = map[string]spec.Field{"text": {CSS: "a"}, "href": {CSS: "a", Attr: "href"}}
		return "Links · CSS " + s.Items, nil
	case "images":
		s.Items = "img[src]"
		s.Fields = map[string]spec.Field{"image_url": {CSS: "img", Attr: "src"}, "alt": {CSS: "img", Attr: "alt"}}
		return "Images · CSS " + s.Items, nil
	case "css":
		if strings.TrimSpace(j.Selector) == "" || len(j.Selector) > 256 {
			return "", errors.New("Enter a CSS selector of up to 256 characters.")
		}
		s.Items = j.Selector
		s.Fields = map[string]spec.Field{"value": {CSS: "*", Attr: j.Attribute}}
		return "CSS · " + s.Items, nil
	default:
		return "", errors.New("Unknown strategy.")
	}
}

const directoryLinks = `select option[value^="https://"], select option[value^="http://"]`

// A single menu of destinations can be the main content of a country or
// language directory. Keep normal pages with incidental menus as metadata.
func linkDirectory(body []byte) bool {
	if !bytes.Contains(bytes.ToLower(body), []byte("<select")) {
		return false
	}
	d, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil || d.Find("select").Length() != 1 || d.Find("article").Length() != 0 {
		return false
	}
	links := d.Find(directoryLinks).Length()
	return links >= 3 && links > d.Find("a[href]").Length() && links*2 > d.Find("select option").Length()
}

func explain(err error) (message, category string) {
	var policy *politeness.PolicyError
	var pause *policyPause
	switch {
	case errors.As(err, &pause):
		return pause.Error(), "policy_wait"
	case errors.Is(err, errPrivate):
		return errPrivate.Error(), "private"
	case errors.Is(err, errVerification):
		return errVerification.Error(), "verification"
	case errors.Is(err, errPriorBlock):
		return "An earlier block is still in effect for this site. Stiletto did not retry.", "blocked"
	case errors.As(err, &policy) && policy.Issue.Kind == "access_block":
		return explainPolicy(policy.Issue), "blocked"
	case errors.Is(err, sdk.ErrBlocked), errors.Is(err, sdk.ErrSoftBlocked):
		return "The site restricted access to this source.", "blocked"
	case errors.Is(err, sdk.ErrRateLimited):
		return "The site requested a pause. Try again later.", "rate"
	case errors.As(err, &policy):
		return explainPolicy(policy.Issue), "robots"
	case errors.Is(err, context.DeadlineExceeded):
		return "The request timed out.", "network"
	case errors.Is(err, sdk.ErrDataScope):
		return "Stiletto skipped the response because it is private or requires a session.", "session"
	case errors.Is(err, sdk.ErrTransient):
		return "Could not download the page. Try again later.", "network"
	}
	return err.Error(), ""
}

func explainPolicy(issue sdk.RobotsIssue) string {
	endpoint := strings.TrimPrefix(strings.TrimPrefix(issue.PolicyURL, "https://"), "http://")
	if issue.HTTPStatus > 0 {
		endpoint += fmt.Sprintf(" (HTTP %d)", issue.HTTPStatus)
	}
	switch issue.Kind {
	case "access_block":
		return "Access restricted at " + endpoint + ". Stiletto did not request the page."
	case "disallowed":
		return "robots.txt disallows this path."
	case "redirect":
		return endpoint + " redirects off-site or in a loop. Paste the final page URL."
	case "http2":
		return "HTTP/2 connection failed while reading " + endpoint + ". Try again later."
	case "timeout":
		return "Timed out while reading " + endpoint + ". Try again later."
	case "dns":
		return "Could not resolve the domain for " + endpoint + ". Check the site name."
	case "tls":
		return "Secure connection failed for " + endpoint + "."
	case "unusable_response":
		switch {
		case strings.HasSuffix(issue.Reason, "cookie negotiation"):
			return endpoint + " offered cookies. Stiletto could not verify public rules for this site."
		case strings.HasSuffix(issue.Reason, "unrecognized content type"):
			return endpoint + " returned an unknown format. Expected plain text."
		}
		return endpoint + " requires a session to read the rules. Stiletto did not request the page."
	case "content_type", "parse":
		return endpoint + " did not return valid plain-text rules. Stiletto did not request the page."
	case "size_limit":
		return endpoint + " exceeds the 4 MiB limit."
	}
	return "Could not read " + endpoint + ". Stiletto did not request the page. Try again later."
}
