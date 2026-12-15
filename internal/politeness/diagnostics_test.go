package politeness

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"stiletto/pkg/sdk"
)

func TestPolicyTransportReasons(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		status int
		cause  error
	}{
		{"http2", 0, errors.New("stream error: stream ID 5; INTERNAL_ERROR; received from peer")},
		{"dns", 0, &net.DNSError{Err: "no such host"}},
		{"tls", 0, x509.UnknownAuthorityError{}},
		{"timeout", 0, context.DeadlineExceeded},
		{"transport", 0, errors.New("connection failed")},
		{"http", 503, errors.New("upstream failure")},
	} {
		err := fmt.Errorf("%w: private-credentials %w", sdk.ErrTransient, tc.cause)
		issue := policyRequestError("https://example.invalid", tc.status, err)
		if !errors.Is(issue, sdk.ErrTransient) || issue.Issue.Kind != tc.kind || strings.Contains(issue.Error(), "private-credentials") || !strings.Contains(issue.Error(), "robots.txt") {
			t.Fatal(issue)
		}
	}
}
