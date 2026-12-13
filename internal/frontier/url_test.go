package frontier

import "testing"

func TestNormalizationAndScope(t *testing.T) {
	got, e := Normalize("https://EXAMPLE.org:443/a/b", "../c?y=2&x=1#id")
	if e != nil || got != "https://example.org/c?x=1&y=2" {
		t.Fatal(got, e)
	}
	s := Scope{"https://example.org": {"/public"}}
	for _, p := range []string{"/publicity", "/public/../secret", "/public/%2fsecret", "/public/%252e%252e/secret"} {
		u, e := Normalize("https://example.org", p)
		if e == nil && s.Allows(u) {
			t.Fatal(p, u)
		}
	}
	for _, ref := range []string{"ftp://example.org", "https://token@example.org/", "javascript:alert(1)"} {
		if _, e := Normalize("", ref); e == nil {
			t.Fatal(ref)
		}
	}
}
