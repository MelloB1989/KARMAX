package hosts

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// extHTTP carries every screen's requests: one that a screen gives up on ends
// with its context, and there is no time limit beside it.
var extHTTP = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
	// The token is for this fleetd alone.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ExtTransport is screen.Transport for one extension.
type ExtTransport struct {
	A      *API
	Prefix string
}

func (t ExtTransport) Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error) {
	a := t.A.bound()
	path = t.Prefix + strings.TrimPrefix(path, "/")
	if a.gone() {
		return nil, changed(method, path)
	}
	c := a.C
	if c.Base == "" {
		return nil, a.noFleet(method, path)
	}
	ctx, end := a.onFleet(ctx)
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		end()
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	if len(body) > 0 && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Agent != "" {
		req.Header.Set(identity.Header, c.Agent)
	}
	resp, err := extHTTP.Do(req)
	if a.gone() {
		if err == nil {
			_ = resp.Body.Close()
		}
		end()
		return nil, changed(method, path)
	}
	if err != nil {
		end()
		return nil, err
	}
	resp.Body = &endBody{resp.Body, end}
	return resp, nil
}

// endBody ends a request's context with its body.
type endBody struct {
	io.ReadCloser
	end func()
}

func (b *endBody) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}
