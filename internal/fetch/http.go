package fetch

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"stiletto/internal/guard"
	"stiletto/pkg/sdk"
)

// Client sends a single HTTP hop. The caller applies scope and robots rules to every redirect.
type Client struct {
	client   *http.Client
	maxBytes int64
	agent    string
}

func New(contact, proxy string, timeout time.Duration, maxBytes int64) (*Client, error) {
	return NewWithDialer(contact, proxy, timeout, maxBytes, nil)
}

// NewWithDialer lets a host application restrict connections at dial time.
func NewWithDialer(contact, proxy string, timeout time.Duration, maxBytes int64, dialer *net.Dialer) (*Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if dialer != nil {
		tr.DialContext = dialer.DialContext
	}
	tr.Proxy = nil
	tr.MaxConnsPerHost = 1
	tr.MaxIdleConnsPerHost = 1
	tr.ResponseHeaderTimeout = timeout
	if proxy != "" {
		u, e := url.Parse(proxy)
		if e != nil || u.Host == "" {
			return nil, fmt.Errorf("invalid proxy URL")
		}
		switch u.Scheme {
		case "https", "http", "socks5", "socks5h":
		default:
			return nil, fmt.Errorf("unsupported proxy scheme")
		}
		tr.Proxy = http.ProxyURL(u)
	}
	return &Client{client: &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, maxBytes: maxBytes, agent: "Stiletto/1.0 (+" + contact + ")"}, nil
}
func (c *Client) Close() { c.client.CloseIdleConnections() }
func (c *Client) Fetch(ctx context.Context, r sdk.Request) (sdk.Response, error) {
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, r.URL, nil)
	if e != nil {
		return sdk.Response{}, e
	}
	req.Header = r.Header.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.Header.Set("User-Agent", c.agent)
	start := time.Now()
	res, e := c.client.Do(req)
	if e != nil {
		return sdk.Response{}, fmt.Errorf("%w: HTTP transport failed: %w", sdk.ErrTransient, e)
	}
	defer res.Body.Close()
	out := sdk.Response{Status: res.StatusCode, Header: res.Header.Clone()}
	if _, challenged := guard.ChallengeHeader(out.Header); challenged {
		out.Duration = time.Since(start)
		return out, nil
	}
	limit := c.maxBytes
	if r.MaxBytes > 0 {
		limit = min(limit, r.MaxBytes)
	}
	body := io.LimitReader(res.Body, limit+1)
	if size := res.ContentLength; size > 512 && size <= limit && size <= 1<<20 {
		// Reserve space for known small and medium responses. Keep the
		// actual stream bounded independently of the advertised size.
		var buf bytes.Buffer
		buf.Grow(int(size) + bytes.MinRead)
		_, e = buf.ReadFrom(body)
		out.Body = buf.Bytes()
	} else {
		out.Body, e = io.ReadAll(body)
	}
	if e != nil {
		return out, fmt.Errorf("%w: reading body: %w", sdk.ErrTransient, e)
	}
	if int64(len(out.Body)) > limit {
		return out, fmt.Errorf("response exceeds byte limit")
	}
	out.Duration = time.Since(start)
	return out, nil
}
