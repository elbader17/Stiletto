package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

type searchProvider func(context.Context, string) ([]string, error)

// The M Plan search API returns published links, not an extraction plan.
// Never pass target paths, credentials, page content or user instructions.
// Search snippets and other cached content cannot become result rows.
func miniMaxSearchProvider(key string, client *http.Client) searchProvider {
	return func(ctx context.Context, domain string) ([]string, error) {
		query := "site:" + domain + " (filetype:csv OR filetype:json OR filetype:xml OR filetype:rss) (catalog OR products OR feed OR sitemap)"
		res, err := postModel(ctx, client, "https://api.minimax.io/v1/coding_plan/search", key, map[string]string{"q": query})
		if err != nil {
			return nil, errors.New("Could not connect to MiniMax search.")
		}
		defer res.Body.Close()
		var data struct {
			Organic []struct{ Link string }
			Base    struct {
				Code int `json:"status_code"`
			} `json:"base_resp"`
			Error json.RawMessage
		}
		decodeErr := json.NewDecoder(io.LimitReader(res.Body, 512<<10)).Decode(&data)
		switch {
		case res.StatusCode == 401 || res.StatusCode == 403 || data.Base.Code == 1004:
			return nil, errors.New("MiniMax web search is unavailable for this key. Check your M Plan access.")
		case res.StatusCode == 402 || data.Base.Code == 1008:
			return nil, errMiniMaxBalance
		case res.StatusCode == 429 || data.Base.Code == 1002 || data.Base.Code == 1045:
			return nil, errQuota
		case res.StatusCode != 200 || decodeErr != nil || data.Base.Code != 0 || (len(data.Error) > 0 && string(data.Error) != "null"):
			return nil, errors.New("MiniMax search returned an invalid response.")
		}
		var links []string
		for _, result := range data.Organic {
			if len(links) == 10 {
				break
			}
			if result.Link != "" && len(result.Link) <= 2048 {
				links = append(links, result.Link)
			}
		}
		return links, nil
	}
}

// Called only after the publisher and public index have yielded no records.
// The same per-job request budget and live source checks apply to every link.
func (a *attempts) searchMiniMax(ctx context.Context, domain string, cause error) (bool, error) {
	if !a.hasBrain() || a.job.Brain != "minimax" || a.searchAttempted || a.brainStopped || len(a.tried) >= sourceLimit || ctx.Err() != nil || domain == "" || a.publisher() != domain {
		return false, nil
	}
	a.searchAttempted = true
	if !a.job.MiniMaxSearch {
		a.emit("brain", "MiniMax web search is off. You can enable it in Settings if you have M Plan.", nil)
		return false, nil
	}
	if a.brainCalls >= a.brainLimit() {
		a.emit("warn", "This URL has reached its MiniMax request limit.", nil)
		return false, nil
	}
	m := &a.server.brain.mini
	m.mu.RLock()
	search := m.search
	m.mu.RUnlock()
	if search == nil {
		return false, nil
	}
	a.brainCalls++
	a.emit("attempt", fmt.Sprintf("MiniMax · looking for public catalogs on %s (%d/%d)", domain, a.brainCalls, a.brainLimit()), nil)
	child, cancel := context.WithTimeout(ctx, 12*time.Second)
	links, err := search(child, domain)
	cancel()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		a.emit("warn", err.Error(), nil)
		return false, nil
	}
	candidates := a.indexedCandidates(links, cause, false, "MiniMax web search")
	if len(candidates) == 0 {
		a.emit("warn", "MiniMax found no usable public catalogs for this URL.", nil)
		return false, nil
	}
	return a.trySources(ctx, candidates)
}
