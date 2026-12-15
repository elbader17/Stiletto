// Package datascope classifies a response before it enters storage or extraction.
package datascope

import (
	"bytes"
	"mime"
	"net/http"
	"strings"
)

type Decision struct {
	Class  string `json:"class"`
	Reason string `json:"reason"`
}

func Classify(status int, request, h http.Header, body []byte) Decision {
	return classify(status, request, h, body, false)
}
func Image(status int, h http.Header, body []byte) Decision {
	return classify(status, nil, h, body, true)
}
func classify(status int, request, h http.Header, body []byte, image bool) Decision {
	if status == 401 || status == 402 || status == 403 || h.Get("WWW-Authenticate") != "" {
		return Decision{"EntitlementGated", "access control"}
	}
	if request.Get("Authorization") != "" || request.Get("Cookie") != "" {
		return Decision{"SessionScoped", "credential-bearing request"}
	}
	if len(h.Values("Set-Cookie")) > 0 {
		return Decision{"SessionScoped", "cookie negotiation"}
	}
	for _, v := range h.Values("Vary") {
		for _, key := range strings.Split(strings.ToLower(v), ",") {
			switch strings.TrimSpace(key) {
			case "cookie", "authorization":
				return Decision{"SessionScoped", "response varies by identity"}
			case "*":
				return Decision{"Unknown", "unspecified variation"}
			}
		}
	}
	for _, v := range h.Values("Cache-Control") {
		for _, k := range strings.Split(strings.ToLower(v), ",") {
			if strings.HasPrefix(strings.TrimSpace(k), "private") {
				return Decision{"SessionScoped", "private cache directive"}
			}
		}
	}
	b := bytes.ToLower(body)
	for _, marker := range []string{`type="password"`, `type='password'`, "subscribe to continue reading", "sign in to continue reading", `"isaccessibleforfree":false`, `"isaccessibleforfree": false`} {
		if bytes.Contains(b, []byte(marker)) {
			return Decision{"EntitlementGated", "login or subscription marker"}
		}
	}
	if status < 200 || status >= 300 {
		return Decision{"Unknown", "non-success status"}
	}
	ct, _, _ := mime.ParseMediaType(h.Get("Content-Type"))
	if image {
		if status == 200 && (ct == "image/jpeg" || ct == "image/png" || ct == "image/webp") {
			return Decision{"Public", "anonymous image"}
		}
		return Decision{"Unknown", "expected a supported image response"}
	}
	switch {
	case ct == "text/html", ct == "text/plain", ct == "text/csv", ct == "text/xml", ct == "text/css", ct == "text/javascript", ct == "application/javascript", ct == "application/json", ct == "application/xml", strings.HasSuffix(ct, "+xml"), strings.HasSuffix(ct, "+json"):
		return Decision{"Public", "anonymous success with recognized content type"}
	}
	return Decision{"Unknown", "unrecognized content type"}
}
