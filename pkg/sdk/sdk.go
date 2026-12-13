// Package sdk contains the types shared by spiders, middleware and storage adapters.
package sdk

import (
	"context"
	"errors"
	"net/http"
	"time"
)

var (
	ErrBlocked          = errors.New("host blocked")
	ErrSoftBlocked      = errors.New("host quarantined")
	ErrRateLimited      = errors.New("host rate limited")
	ErrRobotsDisallowed = errors.New("robots disallowed")
	ErrTransient        = errors.New("transient fetch failure")
	ErrScope            = errors.New("outside declared scope")
	ErrDataScope        = errors.New("response held by datascope")
)

type Task struct {
	URL    string `json:"url"`
	Depth  int    `json:"depth"`
	Parent string `json:"parent,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Hops   int    `json:"redirect_hops,omitempty"`
}
type Request struct {
	Task
	Header http.Header
}
type Response struct {
	Status   int
	Header   http.Header
	Body     []byte
	Duration time.Duration
}
type Handler func(context.Context, Request) (Response, error)
type Middleware func(Handler) Handler

func Chain(handler Handler, chain ...Middleware) Handler {
	for i := len(chain) - 1; i >= 0; i-- {
		handler = chain[i](handler)
	}
	return handler
}

type Record struct {
	Key      string         `json:"key"`
	Fields   map[string]any `json:"fields"`
	URL      string         `json:"url"`
	Scope    string         `json:"scope"`
	Spider   string         `json:"spider"`
	Egress   string         `json:"egress"`
	BodyHash string         `json:"body_hash"`
}
