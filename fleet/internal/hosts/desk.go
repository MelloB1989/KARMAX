package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The desk's calls from the TUI: a long poll for its changes, workspaces,
// pastes and terminals, on one transport kept between calls, so a slow
// link pays for its handshakes once.

// deskWait is how long a DeskWatch lets fleetd wait for a change.
const deskWait = 45

var (
	deskTransportOnce sync.Once
	deskTransport     *http.Transport
)

func deskHTTP() *http.Client {
	deskTransportOnce.Do(func() {
		deskTransport = &http.Transport{Proxy: http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConnsPerHost: 8, IdleConnTimeout: time.Minute}
	})
	return &http.Client{Transport: deskTransport}
}

func (a *API) DeskWatch(ctx context.Context, since string) (*fleetapi.DeskList, error) {
	var l fleetapi.DeskList
	q := url.Values{"wait": {strconv.Itoa(deskWait)}}
	if since != "" {
		q.Set("since", since)
	}
	if err := a.Do(ctx, "GET", fleetapi.PathDesk+"?"+q.Encode(), nil, &l, (deskWait+20)*time.Second); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *API) DeskUpdate(ctx context.Context, name string, u fleetapi.DeskUpdate) error {
	return a.Do(ctx, "PATCH", fleetapi.PathDesk+"/"+url.PathEscape(name), u, nil, CallTimeout)
}

func (a *API) DeskWorkspaceCreate(ctx context.Context, c fleetapi.DeskWorkspaceCreate) (*fleetapi.DeskWorkspace, error) {
	var w fleetapi.DeskWorkspace
	if err := a.Do(ctx, "POST", fleetapi.PathDeskWorkspaces, c, &w, CallTimeout); err != nil {
		return nil, err
	}
	return &w, nil
}

func (a *API) DeskWorkspaceUpdate(ctx context.Context, id string, u fleetapi.DeskWorkspaceUpdate) error {
	return a.Do(ctx, "PATCH", fleetapi.PathDeskWorkspaces+"/"+url.PathEscape(id), u, nil, CallTimeout)
}

func (a *API) DeskWorkspaceDelete(ctx context.Context, id string, end bool) error {
	p := fleetapi.PathDeskWorkspaces + "/" + url.PathEscape(id)
	if end {
		p += "?end=1"
	}
	return a.Do(ctx, "DELETE", p, nil, nil, CallTimeout)
}

// DeskPaste streams body to fleetd: no time limit but ctx's, as a big file
// on a slow link takes what it takes.
func (a *API) DeskPaste(ctx context.Context, session, file string, body io.Reader, size int64, tar bool) (*fleetapi.DeskPasted, error) {
	a = a.bound()
	if a.gone() {
		return nil, changed(http.MethodPost, fleetapi.PathDeskPaste)
	}
	ctx, end := a.onFleet(ctx)
	defer end()
	p, err := a.paste(ctx, session, file, body, size, tar)
	if a.gone() {
		return nil, changed(http.MethodPost, fleetapi.PathDeskPaste)
	}
	return p, err
}

func (a *API) paste(ctx context.Context, session, file string, body io.Reader, size int64, tar bool) (*fleetapi.DeskPasted, error) {
	if a.C.Base == "" {
		return nil, a.noFleet(http.MethodPost, fleetapi.PathDeskPaste)
	}
	q := url.Values{"session": {session}, "file": {file}}
	if tar {
		q.Set("kind", "tar")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.C.Base+fleetapi.PathDeskPaste+"?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	if a.C.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.C.Token)
	}
	resp, err := deskHTTP().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fleetd unreachable at %s: %w", a.C.Base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return nil, &StatusError{Code: resp.StatusCode, Msg: e.Error, Body: b}
		}
		return nil, &StatusError{Code: resp.StatusCode, Msg: "fleetd: " + resp.Status, Body: b}
	}
	var p fleetapi.DeskPasted
	return &p, json.Unmarshal(b, &p)
}

// DeskTerm types in a desk session over GET /v1/term/desk:<name>, its
// bytes deflated both ways when fleetd agrees (a slow link).
func (a *API) DeskTerm(ctx context.Context, name string, cols, rows int, force bool) (fleetapi.TermConn, error) {
	a = a.bound()
	if a.gone() {
		return nil, changed(http.MethodGet, fleetapi.PathTerm)
	}
	if a.C.Base == "" {
		return nil, a.noFleet(http.MethodGet, fleetapi.PathTerm)
	}
	ctx, end := a.onFleet(ctx) // ends the dial alone: the session is its caller's
	defer end()
	q := url.Values{"mode": {string(fleetapi.TermType)}, "cols": {strconv.Itoa(cols)}, "rows": {strconv.Itoa(rows)}}
	if force {
		q.Set("force", "1")
	}
	u := "ws" + strings.TrimPrefix(a.C.Base, "http") + fleetapi.PathTerm + url.PathEscape(fleetapi.DeskWorker(name)) + "?" + q.Encode()
	h := http.Header{}
	if a.C.Token != "" {
		h.Set("Authorization", "Bearer "+a.C.Token)
	}
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(dctx, u, &websocket.DialOptions{HTTPHeader: h, HTTPClient: deskHTTP(),
		CompressionMode: websocket.CompressionContextTakeover})
	if a.gone() {
		if err == nil {
			ws.CloseNow()
		}
		return nil, changed(http.MethodGet, fleetapi.PathTerm)
	}
	if err != nil {
		return nil, TermDialError(a.C.Base, resp, err)
	}
	ws.SetReadLimit(16 << 20)
	return &WSTerm{WS: ws}, nil
}

// WSTerm is a terminal session on its websocket: bytes as binary frames,
// control as JSON text frames.
type WSTerm struct {
	WS  *websocket.Conn
	wmu sync.Mutex
}

func (t *WSTerm) Recv(ctx context.Context) ([]byte, *fleetapi.TermFrame, error) {
	typ, b, err := t.WS.Read(ctx)
	if err != nil {
		return nil, nil, err
	}
	if typ == websocket.MessageBinary {
		return b, nil, nil
	}
	var f fleetapi.TermFrame
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, nil, fmt.Errorf("fleetd sent %q: %w", b, err)
	}
	return nil, &f, nil
}

func (t *WSTerm) write(ctx context.Context, typ websocket.MessageType, b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return t.WS.Write(ctx, typ, b)
}

// A long message goes in slices; the link is dead only once a slice stalls.
const (
	sendSlice = 32 << 10
	sendStall = 30 * time.Second
)

func (t *WSTerm) Send(ctx context.Context, data []byte) error {
	if len(data) <= sendSlice {
		return t.write(ctx, websocket.MessageBinary, data)
	}
	t.wmu.Lock()
	defer t.wmu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(sendStall, cancel)
	defer stall.Stop()
	w, err := t.WS.Writer(ctx, websocket.MessageBinary)
	if err != nil {
		return err
	}
	for len(data) > 0 {
		n := min(len(data), sendSlice)
		if _, err := w.Write(data[:n]); err != nil {
			return err
		}
		data = data[n:]
		stall.Reset(sendStall)
	}
	return w.Close()
}

// Sync is a ping, which fleetd answers after reading all sent before it.
func (t *WSTerm) Sync(ctx context.Context) error { return t.WS.Ping(ctx) }

func (t *WSTerm) Resize(ctx context.Context, cols, rows int) error {
	b, _ := json.Marshal(fleetapi.TermFrame{Type: fleetapi.FrameResize, Cols: cols, Rows: rows})
	return t.write(ctx, websocket.MessageText, b)
}

func (t *WSTerm) Close() error {
	return t.WS.Close(websocket.StatusNormalClosure, "")
}
