package datascope

import (
	"net/http"
	"testing"
)

func TestClassification(t *testing.T) {
	for _, c := range []struct {
		status           int
		k, v, body, want string
	}{
		{200, "Content-Type", "text/html", "<p>news</p>", "Public"}, {200, "Content-Type", "image/png", "", "Unknown"}, {200, "Vary", "Accept, Cookie", "", "SessionScoped"}, {200, "Set-Cookie", "id=x", "", "SessionScoped"}, {401, "Content-Type", "text/plain", "", "EntitlementGated"}, {200, "Content-Type", "text/html", "Subscribe to continue reading", "EntitlementGated"},
	} {
		h := http.Header{}
		h.Set(c.k, c.v)
		if got := Classify(c.status, nil, h, []byte(c.body)); got.Class != c.want {
			t.Fatal(c, got)
		}
	}
	if d := Classify(200, http.Header{"Authorization": {"Bearer private"}}, http.Header{"Content-Type": {"application/json"}}, []byte("{}")); d.Class != "SessionScoped" {
		t.Fatal(d)
	}
}
