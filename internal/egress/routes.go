// Package egress pins each declared origin to its configured network route.
package egress

import (
	"context"
	"fmt"
	"os"
	"stiletto/internal/fetch"
	"stiletto/internal/frontier"
	"stiletto/internal/spec"
	"stiletto/pkg/sdk"
)

type Routes struct {
	fallback   *fetch.Client
	clients    map[string]*fetch.Client
	fallbackID string
	defs       map[string]spec.Exit
}

func New(s spec.Spec, proxy string) (*Routes, error) {
	client, e := fetch.New(s.Contact, proxy, s.Limits.Timeout, s.Limits.Bytes)
	if e != nil {
		return nil, e
	}
	r := &Routes{fallback: client, clients: map[string]*fetch.Client{}, fallbackID: "direct", defs: s.Egress}
	if proxy != "" {
		r.fallbackID = "configured-proxy"
	}
	for origin, exit := range s.Egress {
		val := os.Getenv(exit.ProxyEnv)
		if val == "" {
			r.Close()
			return nil, fmt.Errorf("missing proxy environment variable %s", exit.ProxyEnv)
		}
		c, e := fetch.New(s.Contact, val, s.Limits.Timeout, s.Limits.Bytes)
		if e != nil {
			r.Close()
			return nil, e
		}
		r.clients[origin] = c
	}
	return r, nil
}
func (r *Routes) ID(raw string) string {
	if x, ok := r.defs[frontier.Origin(raw)]; ok {
		return x.ID
	}
	return r.fallbackID
}
func (r *Routes) Fetch(ctx context.Context, req sdk.Request) (sdk.Response, error) {
	c := r.clients[frontier.Origin(req.URL)]
	if c == nil {
		c = r.fallback
	}
	return c.Fetch(ctx, req)
}
func (r *Routes) Close() {
	r.fallback.Close()
	for _, c := range r.clients {
		c.Close()
	}
}
