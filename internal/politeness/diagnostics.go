package politeness

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"

	"stiletto/pkg/sdk"
)

// PolicyError preserves the transport or policy sentinel for retry decisions.
// Log only the origin and a controlled description. An underlying URL error
// can include proxy credentials or the query of a policy redirect.
type PolicyError struct {
	Issue sdk.RobotsIssue
	cause error
}

func (e *PolicyError) Unwrap() error { return e.cause }
func (e *PolicyError) Error() string {
	status := ""
	if e.Issue.HTTPStatus > 0 {
		status = fmt.Sprintf(" HTTP %d", e.Issue.HTTPStatus)
	}
	return fmt.Sprintf("%s%s [%s, attempts %d] %s. Target not requested. %s", e.Issue.PolicyURL, status, e.Issue.Kind, e.Issue.Attempts, e.Issue.Reason, e.Issue.Action)
}

func policyError(origin string, status int, kind, reason, action string, cause error) *PolicyError {
	return &PolicyError{Issue: sdk.RobotsIssue{PolicyURL: origin + "/robots.txt", Kind: kind, HTTPStatus: status, Reason: reason, Action: action, Attempts: 1}, cause: cause}
}

func policyRequestError(origin string, status int, err error) *PolicyError {
	kind, reason, action := "transport", "The policy request failed", "Check connectivity and the configured network route before retrying."
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var network net.Error
	switch {
	case errors.Is(err, sdk.ErrRateLimited):
		kind, reason, action = "rate_limit", "The origin is rate limited", "Respect the recorded wait and published quota."
	case errors.Is(err, sdk.ErrBlocked), errors.Is(err, sdk.ErrSoftBlocked):
		kind, reason, action = "access_block", "Access to the origin was stopped", "Review the audit log and seek permission from the publisher."
	case status == http.StatusRequestTimeout || status >= 500:
		kind, reason, action = "http", "The policy endpoint is unavailable", "Wait for the publisher to restore the endpoint before retrying."
	case errors.As(err, &dns):
		kind, reason, action = "dns", "The policy host could not be resolved", "Check DNS and the configured host."
	case errors.As(err, &cert), errors.As(err, &authority), strings.Contains(err.Error(), "tls:"):
		kind, reason, action = "tls", "TLS negotiation or certificate validation failed", "Check the host name, system clock and certificate chain."
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		kind, reason, action = "timeout", "The policy request timed out", "Check origin availability and the configured timeout."
	case strings.Contains(err.Error(), "stream error:"), strings.Contains(err.Error(), "http2:"):
		kind, reason, action = "http2", "The HTTP/2 connection or stream failed", "Check HTTP/2 availability at the origin and on the configured network route."
		if strings.Contains(err.Error(), "INTERNAL_ERROR") {
			reason += " (INTERNAL_ERROR)"
		}
	case strings.Contains(err.Error(), "byte limit"):
		kind, reason, action = "size_limit", "The policy exceeded the response byte limit", "Review the configured response size limit."
	case strings.Contains(err.Error(), "egress request budget"):
		kind, reason, action = "budget", "The configured request budget is exhausted", "Review the origin budget."
	}
	return policyError(origin, status, kind, reason, action, err)
}
