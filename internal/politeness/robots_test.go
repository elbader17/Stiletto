package politeness

import (
	"net/http"
	"testing"
	"time"
)

func TestRobotsFreshness(t *testing.T) {
	now := time.Unix(200000, 0).UTC()
	for _, tt := range []struct {
		name     string
		headers  map[string][]string
		lifetime time.Duration
		store    bool
	}{
		{"default", nil, time.Hour, true},
		{"quoted comma", map[string][]string{"Cache-Control": {`extension="a,max-age=90,b", max-age="30"`}}, 30 * time.Second, true},
		{"age", map[string][]string{"Cache-Control": {"public", "max-age=180"}, "Age": {"120"}}, time.Minute, true},
		{"expired", map[string][]string{"Cache-Control": {"max-age=30"}, "Date": {now.Add(-time.Minute).Format(http.TimeFormat)}}, 0, true},
		{"cap", map[string][]string{"Cache-Control": {"max-age=604800"}}, 24 * time.Hour, true},
		{"expires", map[string][]string{"Expires": {now.Add(5 * time.Minute).Format(http.TimeFormat)}}, 5 * time.Minute, true},
		{"validate", map[string][]string{"Cache-Control": {"max-age=600, NO-CACHE"}}, 0, true},
		{"discard", map[string][]string{"Cache-Control": {"no-cache", "no-store"}}, 0, false},
		{"conflicting ages", map[string][]string{"Cache-Control": {"max-age=10", "max-age=20"}}, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ttl, store := robotsFreshness(http.Header(tt.headers), now)
			if ttl != tt.lifetime || store != tt.store {
				t.Fatalf("got %v, store=%v", ttl, store)
			}
		})
	}
}
