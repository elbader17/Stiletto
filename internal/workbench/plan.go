// Package workbench analyzes supplied documents without fetching, rendering,
// reading credentials, opening a checkpoint or contacting a model.
package workbench

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/temoto/robotstxt"

	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type Origin struct {
	Origin        string            `json:"origin"`
	Paths         []string          `json:"paths"`
	MinDelay      string            `json:"min_delay"`
	PathDelays    map[string]string `json:"path_delays,omitempty"`
	Margin        float64           `json:"margin"`
	Route         string            `json:"route,omitempty"`
	RequestBudget int               `json:"request_budget,omitempty"`
}

type Plan struct {
	Name            string            `json:"name"`
	SpecHash        string            `json:"spec_hash"`
	EntryPoints     []sdk.Task        `json:"entry_points"`
	Origins         []Origin          `json:"origins"`
	RequiredEnv     []string          `json:"required_env"`
	Pages           int               `json:"pages"`
	Depth           int               `json:"depth"`
	Workers         int               `json:"workers"`
	ParallelOrigins int               `json:"parallel_origins"`
	Bytes           int64             `json:"bytes_per_response"`
	Timeout         string            `json:"timeout"`
	Retries         int               `json:"retries"`
	Render          bool              `json:"render"`
	Screenshot      bool              `json:"screenshot"`
	ImageLimit      int               `json:"image_download_limit"`
	Items           string            `json:"items,omitempty"`
	JSONItems       string            `json:"json_items,omitempty"`
	Follow          string            `json:"follow,omitempty"`
	JSONNext        string            `json:"json_next,omitempty"`
	Fields          []string          `json:"fields"`
	RequiredFields  []string          `json:"required_fields"`
	Key             []string          `json:"key"`
	Quality         *spec.Quality     `json:"quality,omitempty"`
	Freshness       map[string]string `json:"freshness,omitempty"`
	Warnings        []string          `json:"warnings"`
}

// Describe is a static plan. It deliberately does not read environment values,
// saved origin stops, robots.txt or the contents of any entry point.
func Describe(s spec.Spec) Plan {
	scope := s.Allowed()
	l := s.Limits
	p := Plan{
		Name: s.Name, SpecHash: s.Hash(), EntryPoints: s.EntryPoints(), Pages: l.Pages, Depth: l.Depth,
		Workers: l.Workers, ParallelOrigins: min(l.Workers, len(scope), l.Pages), Bytes: l.Bytes,
		Timeout: l.Timeout.String(), Retries: l.Retries, Render: s.Render, Screenshot: s.Screenshot,
		Items: s.Items, JSONItems: s.JSONItems, Follow: s.Follow, JSONNext: s.JSONNext,
		Fields: s.Names(), Key: append([]string{}, s.Key...), Quality: s.Quality, Freshness: s.Freshness,
		Warnings: []string{}, RequiredFields: []string{},
	}
	for _, name := range p.Fields {
		if s.Fields[name].Required || slices.Contains(s.Key, name) {
			p.RequiredFields = append(p.RequiredFields, name)
		}
	}
	env := map[string]bool{}
	for _, access := range s.API {
		env[access.BearerEnv] = true
	}
	for _, origin := range slices.Sorted(maps.Keys(scope)) {
		policy := s.Hosts[origin]
		entry := Origin{Origin: origin, Paths: scope[origin], MinDelay: max(l.Delay, policy.Delay).String(), Margin: policy.Margin}
		if entry.Margin == 0 {
			entry.Margin = 0.8
		}
		if len(policy.PathDelays) > 0 {
			entry.PathDelays = map[string]string{}
			for path, v := range policy.PathDelays {
				entry.PathDelays[path] = v.String()
			}
		}
		if route, ok := s.Egress[origin]; ok {
			env[route.ProxyEnv] = true
			entry.Route = route.ID
			entry.RequestBudget = route.Requests
		}
		p.Origins = append(p.Origins, entry)
	}
	p.RequiredEnv = slices.Sorted(maps.Keys(env))
	if p.RequiredEnv == nil {
		p.RequiredEnv = []string{}
	}
	if s.Assets != nil && s.Assets.Images.Enabled && s.Assets.Images.Download {
		p.ImageLimit = s.Assets.Images.Limit
	}
	if len(s.Key) == 0 {
		p.Warnings = append(p.Warnings, "Identity uses the page URL and row position. Reordering can look like a change.")
	}
	if s.Limits.Depth == 0 && (s.Follow != "" || s.JSONNext != "" || len(s.Feeds)+len(s.Sitemaps) > 0) {
		p.Warnings = append(p.Warnings, "Depth zero prevents following links.")
	}
	if len(s.API) > 0 {
		p.Warnings = append(p.Warnings, "Entitled JSON endpoints require an exact seed. Their responses cannot be archived or followed.")
	}
	if s.Render {
		p.Warnings = append(p.Warnings, "Live HTML rendering needs Chromium. Supply the rendered DOM for offline tests.")
	}
	return p
}

type URLCheck struct {
	Input               string `json:"input"`
	URL                 string `json:"url,omitempty"`
	InScope             bool   `json:"in_scope"`
	RequiresEntitlement bool   `json:"requires_entitlement,omitempty"`
	Robots              string `json:"robots"`
	Reason              string `json:"reason,omitempty"`
}

// CheckURLs tests only the supplied rules. A missing policy must never be
// mistaken for permission to crawl.
func CheckURLs(s spec.Spec, base string, refs []string, policies map[string]string) ([]URLCheck, error) {
	base, err := s.SampleURL(base)
	if err != nil {
		return nil, err
	}
	scope := s.Allowed()
	groups := map[string]*robotstxt.Group{}
	for origin, body := range policies {
		if _, ok := scope[origin]; !ok {
			return nil, fmt.Errorf("robots origin %q is outside scope", origin)
		}
		data, err := robotstxt.FromBytes([]byte(body))
		if err != nil {
			return nil, fmt.Errorf("robots.txt for %s: %w", origin, err)
		}
		groups[origin] = data.FindGroup("Stiletto")
	}
	checks := make([]URLCheck, 0, len(refs))
	for _, ref := range refs {
		c := URLCheck{Input: ref, Robots: "unchecked"}
		raw, err := frontier.Normalize(base, ref)
		switch {
		case err != nil || strings.TrimSpace(ref) == "":
			c.Reason = "invalid_url"
		case !scope.Allows(raw):
			c.URL, c.Reason = raw, "outside_scope"
		default:
			c.URL, c.InScope = raw, true
			_, c.RequiresEntitlement = s.API[raw]
			if group, ok := groups[frontier.Origin(raw)]; ok {
				u, _ := url.Parse(raw)
				c.Robots = "allowed"
				if group != nil && !group.Test(u.RequestURI()) {
					c.Robots = "disallowed"
				}
			}
		}
		checks = append(checks, c)
	}
	return checks, nil
}
