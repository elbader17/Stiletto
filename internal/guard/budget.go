package guard

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

type Budget struct {
	PathNext   map[string]time.Time
	Failures   int
	Dispatched int64
	Next       time.Time
	Gap        time.Duration
	Latency    time.Duration
	Success    int
}

func seconds(raw string) time.Duration {
	value, e := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if e != nil || !(value > 0) || value > float64((1<<63-1)/int64(time.Second)) {
		return 0
	}
	return time.Duration(value * float64(time.Second))
}
func sinceReset(h http.Header, now time.Time) time.Duration {
	if d := seconds(h.Get("X-RateLimit-Reset-After")); d > 0 {
		return d
	}
	if d := seconds(h.Get("RateLimit-Reset")); d > 0 {
		return d
	}
	if raw := h.Get("X-RateLimit-Reset"); raw != "" {
		if n, e := strconv.ParseInt(raw, 10, 64); e == nil {
			return time.Unix(n, 0).Sub(now)
		}
	}
	return 0
}
func RetryAfter(raw string, now time.Time) time.Duration {
	if d := seconds(raw); d > 0 {
		return d
	}
	if at, e := http.ParseTime(raw); e == nil {
		return max(time.Duration(0), at.Sub(now))
	}
	return 0
}
func (b *Budget) Observe(now time.Time, status int, h http.Header, latency, minimum time.Duration, margin float64) {
	if margin == 0 {
		margin = 0.8
	}
	if status >= 500 {
		b.Failures++
	} else {
		b.Failures = 0
	}
	if b.Failures >= 3 {
		b.Park(now.Add(max(time.Minute, b.Gap)))
	}
	b.Gap = max(b.Gap, minimum)
	if status == 503 || status == 429 || (b.Latency > 0 && latency > 3*b.Latency && latency > time.Second) {
		b.Gap = max(minimum, min(time.Minute, b.Gap*2))
		b.Success = 0
	} else if status >= 200 && status < 400 {
		b.Success++
		if b.Success >= 10 {
			b.Gap = max(minimum, b.Gap-b.Gap/20)
			b.Success = 0
		}
	}
	if b.Latency == 0 {
		b.Latency = latency
	} else {
		b.Latency = (7*b.Latency + latency) / 8
	}
	b.Gap = max(b.Gap, advertisedGap(h, margin))
	window := sinceReset(h, now)
	raw := h.Get("RateLimit-Remaining")
	if raw == "" {
		raw = h.Get("X-RateLimit-Remaining")
	}
	if n, e := strconv.Atoi(raw); e == nil && n >= 0 && window > 0 {
		usable := int(float64(n) * margin)
		if usable < 1 {
			b.Park(now.Add(window))
		} else {
			b.Gap = max(b.Gap, window/time.Duration(usable))
		}
	}
	b.Park(now.Add(max(b.Gap, RetryAfter(h.Get("Retry-After"), now))))
}
func (b *Budget) Park(until time.Time) {
	if until.After(b.Next) {
		b.Next = until
	}
}

// advertisedGap applies a policy window only when its duration is explicit.
// A bare limit count does not imply that the server uses a one-second window.
func advertisedGap(h http.Header, margin float64) time.Duration {
	var gap time.Duration
	for _, key := range []string{"RateLimit-Policy", "RateLimit-Limit", "X-RateLimit-Limit"} {
		for _, policy := range strings.Split(h.Get(key), ",") {
			parts := strings.Split(policy, ";")
			count, e := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
			if e != nil || count <= 0 {
				continue
			}
			for _, attr := range parts[1:] {
				name, v, ok := strings.Cut(strings.TrimSpace(attr), "=")
				if ok && name == "w" {
					window := seconds(v)
					if window > 0 {
						gap = max(gap, time.Duration(float64(window)/(count*margin)))
					}
				}
			}
		}
	}
	return gap
}
