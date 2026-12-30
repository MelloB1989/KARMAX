package devpods

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Client is a way to one fleetd. Its fields are not changed once it is in use.
type Client struct {
	Base   string       // fleetd's address, as "https://fleet.example.ts.net"
	Header http.Header  // sent with every request, as a token; nil for none
	HTTP   *http.Client // nil for one of the package's own; it must have no Timeout, for a stream stays open

	silence time.Duration // a test's own, for the constant
}

// StatusError is fleetd's refusal, or its failure.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string { return e.Message }

// again says that the same request may get another answer in a moment: no
// answer came, or fleetd or something before it failed.
func again(err error) bool {
	var s *StatusError
	var h here
	return err != nil && !errors.As(err, &h) && (!errors.As(err, &s) || s.Code >= 500 || s.Code == http.StatusRequestTimeout)
}

func is(err error, code int) bool {
	var s *StatusError
	return errors.As(err, &s) && s.Code == code
}

const (
	callWait   = 40 * time.Second // one try of a small request
	silence    = 45 * time.Second // a stream has a ping every 15 s; a transfer that stands this long is cut
	mostAnswer = 16 << 20         // the most that is read of an answer, or of one event
)

var ownHTTP = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
	DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute}}

// request sends one request and returns an answer with a good status, or 304;
// the caller closes its body. A redirect is not followed: a person's keys go
// to the address that was given, and to no other.
func (c *Client) request(ctx context.Context, method, path string, body io.Reader, size int64, header map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.Base, "/")+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range c.Header {
		req.Header[http.CanonicalHeaderKey(k)] = v
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.ContentLength = size
	}
	h := *ownHTTP
	if c.HTTP != nil {
		h = *c.HTTP
	}
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := h.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode/100 == 2 || res.StatusCode == http.StatusNotModified {
		return res, nil
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	var e struct{ Error string }
	if json.Unmarshal(b, &e) != nil || e.Error == "" {
		e.Error = "the fleet answered " + res.Status
	}
	return nil, &StatusError{Code: res.StatusCode, Message: e.Error}
}

// call is one small request with JSON both ways.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callWait)
	defer cancel()
	var body io.Reader
	var size int64
	header := map[string]string{}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(b), int64(len(b))
		header["Content-Type"] = "application/json"
	}
	res, err := c.request(ctx, method, path, body, size, header)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, mostAnswer))
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the fleet's answer is not what was asked for: %w", err)
	}
	return nil
}

// until makes a request that may be made twice, again and again until it is
// answered or ctx ends.
func until(ctx context.Context, do func() error) error {
	for n := 0; ; n++ {
		err := do()
		if !again(err) {
			return err
		}
		if pause(ctx, n) != nil {
			return err
		}
	}
}

// pause waits before try n+2: a quarter of a second, then longer, at most 8 s.
func pause(ctx context.Context, n int) error {
	t := time.NewTimer(min(250*time.Millisecond<<min(n, 5), 8*time.Second))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// newID is a request's own id, by which fleetd knows it when it is sent again.
func newID() string { return "dp-" + strings.ToLower(rand.Text()) }

// List is every devpod of the fleet, for its admins.
func (c *Client) List(ctx context.Context) (List, error) {
	var l List
	return l, c.call(ctx, "GET", PathList, nil, &l)
}

// Profiles are the names of the profiles whose chats run in a devpod and that this login may start.
func (c *Client) Profiles(ctx context.Context) ([]string, error) {
	var l struct {
		Profiles []struct {
			Name   string `json:"name"`
			Devpod bool   `json:"devpod"`
		} `json:"profiles"`
	}
	if err := c.call(ctx, "GET", "/v1/chat/profiles", nil, &l); err != nil {
		return nil, err
	}
	var names []string
	for _, p := range l.Profiles {
		if p.Devpod {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// stall is a context that ends when touch is not called for as long as a line may be silent.
func (c *Client) stall(ctx context.Context) (_ context.Context, touch func(), cancel context.CancelFunc) {
	d := c.silence
	if d == 0 {
		d = silence
	}
	ctx, end := context.WithCancel(ctx)
	t := time.AfterFunc(d, end)
	return ctx, func() { t.Reset(d) }, func() { t.Stop(); end() }
}

// touching calls touch whenever something was read.
type touching struct {
	io.Reader
	touch func()
}

func (r touching) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if n > 0 {
		r.touch()
	}
	return n, err
}
