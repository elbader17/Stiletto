package spec

import (
	"fmt"
	"math"
	"net/url"
	"path"
	"regexp"
	"stiletto/internal/frontier"
	"strings"
	"time"
)

type Exit struct {
	ID         string `json:"id" yaml:"id"`
	Provider   string `json:"provider" yaml:"provider"`
	Region     string `json:"region,omitempty" yaml:"region,omitempty"`
	ProxyEnv   string `json:"proxy_env" yaml:"proxy_env"`
	Requests   int    `json:"requests,omitempty" yaml:"requests,omitempty"`
	UnitMicros int64  `json:"unit_cost_micros,omitempty" yaml:"unit_cost_micros,omitempty"`
}
type APIAccess struct {
	BearerEnv   string `json:"bearer_env" yaml:"bearer_env"`
	Entitlement string `json:"entitlement" yaml:"entitlement"`
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (s Spec) validateAccess() error {
	allowed := s.Allowed()
	for origin, policy := range s.Hosts {
		if len(allowed[origin]) == 0 || policy.Delay < 0 || policy.Margin < 0 || policy.Margin > 1 || math.IsNaN(policy.Margin) {
			return fmt.Errorf("invalid host policy for %q", origin)
		}
		for prefix, d := range policy.PathDelays {
			if d <= 0 || !strings.HasPrefix(prefix, "/") || path.Clean(prefix) != prefix {
				return fmt.Errorf("invalid path budget for %q", prefix)
			}
		}
	}
	for origin, exit := range s.Egress {
		if len(allowed[origin]) == 0 || exit.ID == "" || exit.Provider == "" || !envName.MatchString(exit.ProxyEnv) || exit.Requests < 0 || exit.UnitMicros < 0 {
			return fmt.Errorf("invalid egress declaration for %q", origin)
		}
	}
	for endpoint, a := range s.API {
		raw, e := frontier.Normalize("", endpoint)
		if e != nil || raw != endpoint {
			return fmt.Errorf("API endpoint must be a canonical URL")
		}
		u, _ := url.Parse(raw)
		if u.Scheme != "https" && u.Hostname() != "127.0.0.1" && u.Hostname() != "localhost" && u.Hostname() != "::1" {
			return fmt.Errorf("API tokens require HTTPS")
		}
		found := false
		for _, seed := range s.Seeds {
			if seed == endpoint {
				found = true
			}
		}
		if !found || !envName.MatchString(a.BearerEnv) || strings.TrimSpace(a.Entitlement) == "" {
			return fmt.Errorf("API access needs an exact seed, token environment variable and entitlement declaration")
		}
	}
	return nil
}

// HostPolicy defines manual ceilings for one origin. Path delays are independent
// budgets inside the global origin budget.
type HostPolicy struct {
	Delay      time.Duration            `yaml:"delay,omitempty" json:"delay,omitempty"`
	Margin     float64                  `yaml:"margin,omitempty" json:"margin,omitempty"`
	PathDelays map[string]time.Duration `yaml:"path_delays,omitempty" json:"path_delays,omitempty"`
	Vendor     string                   `yaml:"vendor,omitempty" json:"vendor,omitempty"`
}
