package shell

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"time"
)

// HTTP is a screen.Transport over HTTP. A request ends with its context and
// with nothing else, so that a route may hold it (a long poll). Headers go
// both ways as they are: If-None-Match out, ETag and 304 back.
type HTTP struct {
	// Base is the address that a screen's paths are relative to:
	// "https://fleet.example.com/v1/x/releases", or "https://fleet.example.com"
	// for screens that write whole paths ("/v1/x/releases/board").
	Base string
	// Header, when there is one, gives the headers of every request, such as
	// Authorization. It is asked each time, so that a token may change.
	Header func(ctx context.Context) (http.Header, error)
}

var client = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
	// The headers are for Base alone.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Do is a screen.Transport.
func (t HTTP) Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(t.Base, "/")+"/"+strings.TrimLeft(path, "/"), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	if t.Header != nil {
		own, err := t.Header(ctx)
		if err != nil {
			return nil, err
		}
		for k, v := range own {
			req.Header[http.CanonicalHeaderKey(k)] = v
		}
	}
	return client.Do(req)
}
