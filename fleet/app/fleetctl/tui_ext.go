package fleetctl

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// tuiExts is tui.ExtClient: the extensions of the fleet that is followed.
type tuiExts struct{ a *apiClient }

func (t tuiExts) Extensions(ctx context.Context) ([]fleetapi.Extension, error) {
	var l fleetapi.Extensions
	err := t.a.do(ctx, "GET", fleetapi.PathExtensions, nil, &l, callTimeout)
	return l.Extensions, err
}

func (t tuiExts) Install() string {
	c := t.a.cur()
	if c.base == "" || c.tailnet == "" && onFleetdsMachine(c.base) { // loopback serves no builds
		return ""
	}
	return "curl -fsSL " + c.base + "/install.sh | sh"
}

func (t tuiExts) Transport(extension string) screen.Transport {
	return extTransport{t.a, ext.Prefix + extension + "/"}
}

// extHTTP carries every screen's requests: one that a screen gives up on ends
// with its context, and there is no time limit beside it.
var extHTTP = &http.Client{
	Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
	// The token is for this fleetd alone.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// extTransport is screen.Transport for one extension.
type extTransport struct {
	a      *apiClient
	prefix string
}

func (t extTransport) Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error) {
	a := t.a.bound()
	path = t.prefix + strings.TrimPrefix(path, "/")
	if a.gone() {
		return nil, changed(method, path)
	}
	c := a.c
	if c.base == "" {
		return nil, a.noFleet(method, path)
	}
	ctx, end := a.onFleet(ctx)
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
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
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		req.Header.Set(identity.Header, c.agent)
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
