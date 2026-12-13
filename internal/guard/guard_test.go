package guard

import (
	"net/http"
	"testing"
	"time"
)

func TestDetectors(t *testing.T) {
	for _, tt := range []struct {
		vendor, header, value, body string
		tier, status                int
	}{
		{"Cloudflare", "CF-Mitigated", "challenge", "", 1, 200}, {"Cloudflare", "Cf-Ray", "id", "ordinary page", 3, 200}, {"Akamai", "Akamai-Grn", "id", "Reference #18", 1, 403},
		{"DataDome", "Set-Cookie", "datadome=id", "captcha-delivery.com", 1, 200}, {"HUMAN", "X-Px-Blocking", "1", "px-captcha", 1, 200}, {"Imperva", "X-Iinfo", "abc", "/_Incapsula_Resource", 1, 200},
		{"Fastly", "X-Served-By", "cache", "client challenge", 1, 200}, {"", "", "", "Verify you are human hCaptcha", 1, 200}, {"", "", "", "Verify you are human", 2, 200}, {"", "", "", "", 1, 429},
	} {
		h := http.Header{}
		if tt.header != "" {
			h.Set(tt.header, tt.value)
		}
		s := Detect(tt.status, h, []byte(tt.body))
		if s.Tier != tt.tier || s.Vendor != tt.vendor || (s.Tier <= 2 && (s.Confidence == 0 || len(s.Evidence) == 0)) {
			t.Errorf("%+v: %+v", tt, s)
		}
	}
}
func TestBudget(t *testing.T) {
	now := time.Unix(100, 0)
	var b Budget
	h := http.Header{}
	h.Set("RateLimit-Remaining", "10")
	h.Set("RateLimit-Reset", "80")
	b.Observe(now, 200, h, time.Second, time.Millisecond, 0.8)
	if b.Gap < 10*time.Second {
		t.Fatal(b)
	}
	h.Set("RateLimit-Remaining", "0")
	b.Observe(now, 200, h, time.Second, time.Millisecond, 0.8)
	if b.Next.Before(now.Add(80 * time.Second)) {
		t.Fatal(b)
	}
	h.Set("Retry-After", now.Add(2*time.Minute).UTC().Format(http.TimeFormat))
	b.Observe(now, 503, h, time.Second, time.Millisecond, 0.8)
	if b.Next.Before(now.Add(2 * time.Minute)) {
		t.Fatal(b)
	}
}
