// Package render runs stock Chromium against responses supplied by the crawl gateway.
package render

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/chromedp/cdproto/cdp"
	cfetch "github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"stiletto/internal/extract"
	"stiletto/internal/frontier"
	"stiletto/internal/politeness"
	"stiletto/pkg/sdk"
)

// Pool owns one Chromium process per job and creates an isolated browser
// context for each page. The engine bounds active tabs via its worker limit.
type Pool struct {
	parent  context.Context
	once    sync.Once
	browser context.Context
	close   func()
	err     error
}

func New(parent context.Context) *Pool { return &Pool{parent: parent} }
func (p *Pool) Close() {
	if p.close != nil {
		p.close()
	}
}
func (p *Pool) start() {
	p.once.Do(func() {
		opts := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
		if path := os.Getenv("CHROME_BIN"); path != "" {
			opts = append(opts, chromedp.ExecPath(path))
		}
		opts = append(opts, chromedp.ProxyServer("http://127.0.0.1:1"), chromedp.Flag("proxy-bypass-list", "<-loopback>"), chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"), chromedp.Flag("disable-quic", true))
		alloc, stop := chromedp.NewExecAllocator(p.parent, opts...)
		browser, end := chromedp.NewContext(alloc)
		p.browser = browser
		p.close = func() { end(); stop() }
		p.err = chromedp.Run(browser)
	})
}

type Snapshot struct {
	Robots    string
	DOM, PNG  []byte
	NoArchive bool
}

// HTML renders a public document. The tab has no direct route to a target.
// Script and data dependencies must appear as links in the supplied document.
func (pool *Pool) HTML(parent context.Context, url string, main sdk.Response, get sdk.Handler, wait string, timeout time.Duration, limit int64, screenshot bool) (Snapshot, error) {
	doc, e := goquery.NewDocumentFromReader(bytes.NewReader(main.Body))
	if e != nil {
		return Snapshot{}, e
	}
	allowed := map[string]bool{}
	base := url
	if href, ok := doc.Find("base[href]").First().Attr("href"); ok {
		if v, e := frontier.Normalize(url, href); e == nil {
			base = v
		}
	}
	doc.Find("script[src], link[href]").Each(func(_ int, s *goquery.Selection) {
		v := s.AttrOr("src", s.AttrOr("href", ""))
		if u, e := frontier.Normalize(base, v); e == nil && frontier.Origin(u) == frontier.Origin(url) {
			allowed[u] = true
		}
	})
	pool.start()
	if pool.err != nil {
		return Snapshot{}, pool.err
	}
	tab, closeTab := chromedp.NewContext(pool.browser, chromedp.WithNewBrowserContext())
	defer closeTab()
	ctx, cancel := context.WithTimeout(tab, timeout)
	defer cancel()
	stopInterrupt := context.AfterFunc(parent, cancel)
	defer stopInterrupt()
	if e = chromedp.Run(ctx); e != nil {
		return Snapshot{}, e
	}
	snap := Snapshot{Robots: extract.MetaRobots(doc)}
	target := cdp.WithExecutor(ctx, chromedp.FromContext(ctx).Target)
	var mu sync.Mutex
	var firstErr error
	var noArchive bool
	used := map[string]bool{}
	count := 0
	// Serialize resource loading so block decisions apply to the next request.
	chromedp.ListenTarget(ctx, func(event any) {
		p, ok := event.(*cfetch.EventRequestPaused)
		if !ok {
			return
		}
		go func() {
			mu.Lock()
			defer mu.Unlock()
			deny := func() { _ = cfetch.FailRequest(p.RequestID, network.ErrorReasonBlockedByClient).Do(target) }
			raw, err := frontier.Normalize("", p.Request.URL)
			if err != nil || p.Request.Method != "GET" || firstErr != nil {
				deny()
				return
			}
			var res sdk.Response
			if raw == url && p.ResourceType == network.ResourceTypeDocument && !used[url] {
				res = main
			} else {
				switch p.ResourceType {
				case network.ResourceTypeScript, network.ResourceTypeStylesheet, network.ResourceTypeXHR, network.ResourceTypeFetch:
				default:
					deny()
					return
				}
				if !allowed[raw] || used[raw] || count >= 32 {
					deny()
					return
				}
				count++
				r := sdk.Request{Task: sdk.Task{URL: raw, Parent: url, Kind: "resource"}}
				res, err = get(ctx, r)
				if err == nil {
					_, err = politeness.ValidatePublic(r, res)
					if strings.Contains(strings.ToLower(res.Header.Get("Cache-Control")), "no-store") || strings.Contains(strings.ToLower(res.Header.Get("X-Robots-Tag")), "noarchive") {
						noArchive = true
					}
				}
				if err != nil {
					firstErr = err
					deny()
					return
				}
			}
			used[raw] = true
			headers := []*cfetch.HeaderEntry{{Name: "Content-Type", Value: res.Header.Get("Content-Type")}}
			if p.ResourceType == network.ResourceTypeDocument {
				// The fixed proxy also denies traffic from new targets outside CDP interception.
				headers = append(headers, &cfetch.HeaderEntry{Name: "Content-Security-Policy", Value: "sandbox allow-scripts allow-same-origin; default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; connect-src 'self'; base-uri 'self'; form-action 'none'; worker-src 'none'; frame-src 'none'"})
				for _, v := range res.Header.Values("Content-Security-Policy") {
					headers = append(headers, &cfetch.HeaderEntry{Name: "Content-Security-Policy", Value: v})
				}
			}
			err = cfetch.FulfillRequest(p.RequestID, int64(res.Status)).WithResponseHeaders(headers).WithBody(base64.StdEncoding.EncodeToString(res.Body)).Do(target)
			if err != nil {
				firstErr = err
			}
		}()
	})
	actions := []chromedp.Action{cfetch.Enable(), chromedp.Navigate(url)}
	if wait != "" {
		actions = append(actions, chromedp.WaitReady(wait, chromedp.ByQuery))
	}
	var html, location string
	actions = append(actions, chromedp.Location(&location), chromedp.OuterHTML("html", &html, chromedp.ByQuery))
	if screenshot {
		actions = append(actions, chromedp.CaptureScreenshot(&snap.PNG))
	}
	err := chromedp.Run(ctx, actions...)
	mu.Lock()
	e = firstErr
	snap.NoArchive = noArchive
	mu.Unlock()
	if e != nil {
		return Snapshot{}, e
	}
	if err != nil {
		return Snapshot{}, err
	}
	if u, _ := frontier.Normalize("", location); u != url {
		return Snapshot{}, fmt.Errorf("unexpected browser navigation")
	}
	if int64(len(html)) > limit {
		return Snapshot{}, fmt.Errorf("rendered document exceeds byte limit")
	}
	snap.DOM = []byte(html)
	return snap, nil
}
