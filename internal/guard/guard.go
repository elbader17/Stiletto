// Package guard interprets passive response evidence to stop or slow a crawl.
package guard

import (
	"bytes"
	"net/http"
	"strings"
)

type Signal struct {
	Tier       int      `json:"tier"`
	Vendor     string   `json:"vendor,omitempty"`
	Kind       string   `json:"kind"`
	Evidence   []string `json:"evidence,omitempty"`
	Confidence float64  `json:"confidence"`
}
type Detector interface {
	Detect(int, http.Header, []byte) (Signal, bool)
}
type DetectorFunc func(int, http.Header, []byte) (Signal, bool)

func (f DetectorFunc) Detect(status int, h http.Header, b []byte) (Signal, bool) {
	return f(status, h, b)
}

type signature struct {
	vendor                    string
	headers, cookies, markers []string
}

var signatures = []signature{
	{"Cloudflare", []string{"Cf-Ray", "Cf-Cache-Status", "Cf-Mitigated"}, nil, []string{"_cf_chl_opt", "/cdn-cgi/challenge-platform/"}},
	{"Akamai", []string{"Akamai-Grn", "Akamai-Grn-Hdr", "X-Akamai-Transformed"}, []string{"bm_sz", "bm_sv", "_abck", "bm_mi"}, []string{"reference #"}},
	{"DataDome", []string{"X-DataDome"}, []string{"datadome"}, []string{"captcha-delivery.com"}},
	{"HUMAN", []string{"X-Px-Blocking"}, []string{"_px"}, []string{"px-captcha"}},
	{"Imperva", []string{"X-Iinfo"}, []string{"incap_ses", "visid_incap"}, []string{"/_incapsula_resource"}},
	{"Fastly", []string{"X-Served-By"}, nil, []string{"client challenge"}},
}

// ChallengeHeader recognizes provider-declared interstitials even on successful
// HTTP responses. The transport can close these responses before reading a body.
func ChallengeHeader(h http.Header) (Signal, bool) {
	for _, value := range h.Values("Cf-Mitigated") {
		if strings.EqualFold(strings.TrimSpace(value), "challenge") {
			return Signal{1, "Cloudflare", "challenge", []string{"Cf-Mitigated: challenge"}, 1}, true
		}
	}
	for _, value := range h.Values("X-Amzn-Waf-Action") {
		action := strings.ToLower(strings.TrimSpace(value))
		if action == "challenge" || action == "captcha" {
			return Signal{1, "AWS WAF", "challenge", []string{"X-Amzn-Waf-Action: " + action}, 1}, true
		}
	}
	return Signal{}, false
}

func Detect(status int, h http.Header, body []byte) Signal {
	if s, ok := ChallengeHeader(h); ok {
		return s
	}
	if len(body) > 64<<10 {
		body = body[:64<<10]
	}
	b := bytes.ToLower(body)
	deny := status == 401 || status == 403 || status == 429
	signal := Signal{Tier: 3, Kind: "clean"}
	cookies := (&http.Response{Header: h}).Cookies()
	for _, sig := range signatures {
		var evidence []string
		for _, k := range sig.headers {
			if h.Get(k) != "" {
				evidence = append(evidence, k)
			}
		}
		for _, c := range cookies {
			for _, prefix := range sig.cookies {
				if strings.HasPrefix(c.Name, prefix) {
					evidence = append(evidence, "cookie:"+prefix)
				}
			}
		}
		for _, marker := range sig.markers {
			if bytes.Contains(b, []byte(marker)) && (len(evidence) > 0 || deny || marker == "_cf_chl_opt") {
				return Signal{1, sig.vendor, "challenge", append(evidence, marker), 0.99}
			}
		}
		if len(evidence) > 0 && signal.Vendor == "" {
			signal.Vendor = sig.vendor
			signal.Evidence = evidence
		}
	}
	if deny {
		signal.Tier = 1
		signal.Kind = "deny"
		if status == 429 {
			signal.Kind = "rate-limit"
		}
		signal.Confidence = 1
		signal.Evidence = append(signal.Evidence, http.StatusText(status))
		return signal
	}
	wall := bytes.Contains(b, []byte("verify you are human")) || bytes.Contains(b, []byte("verify you are a human"))
	if wall && (bytes.Contains(b, []byte("hcaptcha")) || bytes.Contains(b, []byte("recaptcha")) || bytes.Contains(b, []byte("px-captcha"))) {
		return Signal{1, signal.Vendor, "challenge", []string{"human verification", "captcha"}, 0.98}
	}
	if wall || (signal.Vendor != "" && bytes.Contains(b, []byte("access denied"))) {
		signal.Kind = "soft-block"
		signal.Tier = 2
		signal.Confidence = 0.65
		signal.Evidence = append(signal.Evidence, "verification or denial text")
	}
	return signal
}
