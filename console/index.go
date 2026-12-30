package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
	"stiletto/internal/frontier"
	"stiletto/internal/guard"
	"stiletto/internal/politeness"
	"stiletto/pkg/sdk"
)

// The CDX API is a directory, never a record source. Only the current index
// identifier and the API's next allowed request time survive a job.
const indexOrigin = "https://index.commoncrawl.org"
const collectionsURL = indexOrigin + "/collinfo.json"
const catalogFile = `(catalog|catalogo|catalogue|products|productos|feed|rss|atom|sitemap)([-_.][a-z0-9_.-]{1,64})?[.](csv|json|rss|atom|xml|xml[.]gz)`

var errIndexNetwork = errors.New("Lost connection to the public index.")
var errIndexTimeout = errors.New("Public index search timed out.")
var indexID = regexp.MustCompile(`^CC-MAIN-[0-9]{4}-[0-9]{2}$`)
var imageName = regexp.MustCompile(`(?i)[.](jpe?g|webp|png)$`)
var fileName = regexp.MustCompile("^" + catalogFile + "$")
var publisherName = regexp.MustCompile(`^[a-z0-9-]+([.][a-z0-9-]+)+$`)

type publicIndex struct {
	id            string
	expires, next time.Time
}

// Send the registrable publisher name only. Never disclose a page path,
// query, port, private suffix, arbitrary subdomain, or credentials.
func (a *attempts) publisher() string {
	if a.server.index == nil || a.job.PublishedOnly || a.job.SameOriginOnly || (a.job.Mode != "auto" && a.job.Mode != "images") || a.noFollow || a.noImages {
		return ""
	}
	u, err := url.Parse(a.target)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.RawQuery != "" || !publisherName.MatchString(u.Hostname()) {
		return ""
	}
	host := u.Hostname()
	domain, err := publicsuffix.EffectiveTLDPlusOne(host)
	_, known := publicsuffix.PublicSuffix(host)
	if err != nil || !known || host != domain && host != "www."+domain || domain == "commoncrawl.org" {
		return ""
	}
	return domain
}

// Both calls use the public API, with no credentials, cookies or redirects.
// All discovered files, including CDN files, go through their own gateways.
func (idx *publicIndex) call(ctx context.Context, send sdk.Handler, raw string) ([]byte, error) {
	if time.Until(idx.next) > 2*time.Second {
		return nil, errors.New("The public index requested a pause.")
	}
	if err := politeness.Wait(ctx, time.Until(idx.next)); err != nil {
		return nil, err
	}
	req := sdk.Request{Task: sdk.Task{Kind: "index", URL: raw}, MaxBytes: 512 << 10}
	res, err := send(ctx, req)
	now := time.Now()
	idx.next = now.Add(max(time.Second, guard.RetryAfter(res.Header.Get("Retry-After"), now)))
	if res.Status == http.StatusTooManyRequests || guard.Detect(res.Status, res.Header, res.Body).Tier <= 2 {
		idx.next = now.Add(max(time.Hour, idx.next.Sub(now)))
		return nil, errors.New("The public index restricted this request.")
	}
	if err != nil {
		if errors.Is(err, errPrivate) {
			return nil, errPrivate
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errIndexTimeout
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("Common Crawl · %w", errIndexNetwork)
		}
		if errors.Is(err, sdk.ErrTransient) && res.Header.Get("Retry-After") == "" {
			return nil, errIndexNetwork
		}
		return nil, errors.New("Could not read the public index.")
	}
	if res.Status == http.StatusNotFound && raw != collectionsURL {
		return nil, nil
	}
	if res.Status == http.StatusGatewayTimeout && raw != collectionsURL && res.Header.Get("Retry-After") == "" {
		return nil, errIndexTimeout
	}
	if res.Status != http.StatusOK {
		return nil, fmt.Errorf("The public index returned HTTP %d.", res.Status)
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct != "application/json" && ct != "text/plain" && ct != "application/x-ndjson" {
		return nil, errors.New("Unknown index format.")
	}
	if ct == "application/x-ndjson" {
		res.Header = res.Header.Clone()
		res.Header.Set("Content-Type", "application/json")
	}
	if _, err := politeness.ValidatePublic(req, res); err != nil {
		return nil, err
	}
	return res.Body, nil
}

func (idx *publicIndex) lookup(ctx context.Context, send sdk.Handler, domain string, photos bool) ([]string, error) {
	if idx.id == "" || time.Now().After(idx.expires) {
		data, err := idx.call(ctx, send, collectionsURL)
		if err != nil {
			return nil, err
		}
		var catalogs []struct{ ID string }
		if json.Unmarshal(data, &catalogs) != nil || len(catalogs) == 0 || !indexID.MatchString(catalogs[0].ID) {
			return nil, errors.New("The public index did not list a valid collection.")
		}
		idx.id, idx.expires = catalogs[0].ID, time.Now().Add(time.Hour)
	}
	// Request only URLs of narrowly defined public publication formats.
	// Never request archived bodies, general pages or an inventory of hosts.
	q := url.Values{
		"url": {domain}, "matchType": {"domain"}, "output": {"json"}, "fl": {"url"}, "limit": {"30"},
		"pageSize": {"1"},
		"filter":   {"=status:200", "~url:https://[^/]+/(.*/)?" + catalogFile + "$"},
	}
	if photos {
		q["filter"] = []string{"=status:200", "~mime:image/(jpeg|webp|png)$", "~url:https://[^/]+/[^?]+[.](jpg|jpeg|webp|png)$"}
	}
	body, err := idx.call(ctx, send, indexOrigin+"/"+idx.id+"-index?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var links []string
	dec := json.NewDecoder(bytes.NewReader(body))
	for len(links) < 30 {
		var item struct{ URL string }
		if err := dec.Decode(&item); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, errors.New("The index returned no valid links.")
		}
		links = append(links, item.URL)
	}
	return links, nil
}

func (a *attempts) indexedCandidates(links []string, cause error, photos bool, evidence string) []candidate {
	var out []candidate
	seed, _ := url.Parse(a.target)
	for _, link := range links {
		raw, err := frontier.Normalize("", link)
		if err != nil || raw == a.target || a.tried[raw] || !a.allowedSource(raw, false) || a.stopped[frontier.Origin(raw)] {
			continue
		}
		u, _ := url.Parse(raw)
		if u.Scheme != "https" || u.RawQuery != "" || u.Port() != "" || !publisherName.MatchString(u.Hostname()) {
			continue
		}
		if cause != nil && u.Hostname() == seed.Hostname() {
			continue
		}
		kind := strings.ToUpper(strings.TrimPrefix(path.Ext(u.Path), "."))
		switch {
		case photos:
			if !matchesTarget(seed, raw) || !imageName.MatchString(u.Path) {
				continue
			}
			kind = "Image"
		case !fileName.MatchString(path.Base(u.Path)):
			continue
		case strings.HasPrefix(path.Base(u.Path), "sitemap") && (kind == "XML" || strings.HasSuffix(u.Path, ".xml.gz")):
			kind = "XML"
		case seed.Path != "/" && !matchesTarget(seed, raw):
			continue
		case kind == "XML" || kind == "RSS" || kind == "ATOM":
			kind = "Feed"
		case kind != "CSV" && kind != "JSON":
			continue
		}
		out = append(out, candidate{raw, kind, evidence, 0})
	}
	return out
}

func (a *attempts) recoverData(ctx context.Context, cause error) error {
	err := a.tryPublishedMaps(ctx, cause)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if a.hasResults() {
		return err
	}
	if errors.Is(cause, sdk.ErrRateLimited) || errors.Is(cause, sdk.ErrDataScope) || a.noFollow || len(a.tried) >= sourceLimit {
		return cause
	}
	domain := a.publisher()
	if domain == "" {
		if cause == nil && len(a.tried) == 0 {
			a.emit("warn", "No other public sources are listed for this URL.", nil)
		}
		return cause
	}
	if cause != nil {
		a.emit("info", attemptReason(cause), nil)
	}
	// A feed gives richer rows than a standalone image, so prefer it
	// unless the user asked specifically for photos.
	for _, photos := range []bool{false, true} {
		if !photos && a.job.Mode == "images" {
			continue
		}
		if len(a.tried) >= sourceLimit {
			break
		}
		search := "feeds and catalogs"
		if photos {
			search = "published images"
		}
		a.emit("attempt", "Common Crawl · searching for "+search+" · "+domain, nil)
		a.emit("info", "Common Crawl link index", nil)
		child, cancel := context.WithTimeout(ctx, 15*time.Second)
		lookup := func(ctx context.Context, req sdk.Request) (sdk.Response, error) {
			res, e := a.request(ctx, req)
			if e == nil {
				a.emit("http", fmt.Sprintf("Index · HTTP %d · %d ms", res.Status, res.Duration.Milliseconds()), nil)
			}
			return res, e
		}
		links, err := a.server.index.lookup(child, lookup, domain, photos)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			a.emit("warn", err.Error(), nil)
			if !photos && a.server.index.id != "" && time.Now().Before(a.server.index.expires) && (errors.Is(err, errIndexTimeout) || errors.Is(err, errIndexNetwork)) {
				continue
			}
			break
		}
		candidates := a.indexedCandidates(links, cause, photos, "public index · "+a.server.index.id)
		if len(candidates) == 0 {
			a.emit("warn", "No usable links for "+search+".", nil)
			continue
		}
		if ok, err := a.trySources(ctx, candidates); ok || err != nil {
			return err
		}
	}
	if ok, err := a.searchMiniMax(ctx, domain, cause); ok || err != nil {
		return err
	}
	return cause
}
