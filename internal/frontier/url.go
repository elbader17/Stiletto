// Package frontier normalizes URLs and confines traversal to declared public origins.
package frontier

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"stiletto/pkg/sdk"
	"strings"
)

func Normalize(base, ref string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(ref))
	if err != nil {
		return "", err
	}
	if base != "" {
		b, e := url.Parse(base)
		if e != nil {
			return "", e
		}
		u = b.ResolveReference(u)
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return "", sdk.ErrScope
	}
	h := strings.ToLower(u.Hostname())
	p := u.Port()
	if (u.Scheme == "http" && p == "80") || (u.Scheme == "https" && p == "443") {
		p = ""
	}
	if p != "" {
		h = net.JoinHostPort(h, p)
	} else if strings.Contains(h, ":") {
		h = "[" + h + "]"
	}
	u.Host = h
	u.Fragment = ""
	u.RawFragment = ""
	if unsafePath(u.EscapedPath()) {
		return "", fmt.Errorf("%w: ambiguous path encoding", sdk.ErrScope)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	trailing := strings.HasSuffix(u.Path, "/")
	u.Path = path.Clean(u.Path)
	if trailing && u.Path != "/" {
		u.Path += "/"
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", err
	}
	u.RawQuery = q.Encode()
	u.ForceQuery = false
	return u.String(), nil
}
func unsafePath(p string) bool {
	s := strings.ToLower(p)
	return strings.Contains(s, "%2f") || strings.Contains(s, "%5c") || strings.Contains(s, "%25") || strings.Contains(s, "%2e") || strings.Contains(s, "\\")
}
func Origin(raw string) string {
	u, e := url.Parse(raw)
	if e != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

type Scope map[string][]string

func (s Scope) Allows(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil {
		return false
	}
	for _, root := range s[Origin(raw)] {
		if root == "/" || u.Path == root || strings.HasPrefix(u.Path, strings.TrimSuffix(root, "/")+"/") {
			return true
		}
	}
	return false
}
