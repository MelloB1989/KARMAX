package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// API is fleetapi.Client over fleetd's routes, the same ones the CLI
// commands use, as the session from.
type API struct {
	C    *Conn
	From string
	F    *Follower       // the tailnet's fleet, when it follows one
	gen  <-chan struct{} // c's fleet is followed until it closes; nil when bound to none
	idle bool            // c has no base while Tailscale is being switched
}

// at is the client to call now and the gen it belongs to: the followed fleet's, else c.
func (a *API) at() (*Conn, <-chan struct{}) {
	if a.F != nil {
		return a.F.Current()
	}
	return a.C, a.gen
}

func (a *API) Cur() *Conn {
	c, _ := a.at()
	if a.gone() {
		stale := *c
		stale.Base = "" // bound to a fleet no longer followed: nothing is sent
		return &stale
	}
	return c
}

// bound is a on the fleet followed now, for good.
func (a *API) bound() *API {
	c, gen := a.at()
	return &API{C: c, From: a.From, gen: gen, idle: a.idle || a.F != nil && a.F.waiting(c)}
}

// OnFleet is tui.FleetBinder: the tabs' client, new each time the fleet changes.
func (a *API) OnFleet() fleetapi.Client {
	deskHTTP().CloseIdleConnections() // the old fleet's, should the new one's have its address
	return a.bound()
}

// gone: the fleet a is bound to is no longer the one followed.
func (a *API) gone() bool {
	select {
	case <-a.gen:
		return true
	default:
		return false
	}
}

// onFleet is ctx, ended when a's fleet is no longer followed.
func (a *API) onFleet(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if a.gen != nil {
		go func() {
			select {
			case <-a.gen:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

// noFleet is the error of a call on a client with no base.
func (a *API) noFleet(method, path string) error {
	if a.idle {
		return changed(method, path)
	}
	return fmt.Errorf("no fleetd for this device on tailnet %s", a.C.Tailnet)
}

// changed is the error of a call its fleet's change cut off.
func changed(method, path string) error {
	path, _, _ = strings.Cut(path, "?")
	return fmt.Errorf("%s %s: %w", method, path, fleetapi.ErrFleetChanged)
}

// watchTimeout outlasts fleetd's 25-second long poll.
const watchTimeout = 60 * time.Second

// Do is Conn.Do with a context: a call the TUI gives up on (it quit, a
// newer one superseded it) stops at once.
func (a *API) Do(ctx context.Context, method, path string, in, out any, timeout time.Duration) error {
	a = a.bound()
	if a.gone() {
		return changed(method, path)
	}
	ctx, end := a.onFleet(ctx)
	defer end()
	err := a.call(ctx, method, path, in, out, timeout)
	if a.gone() {
		return changed(method, path) // whatever it answered
	}
	return err
}

// call is do on the one fleet a is bound to.
func (a *API) call(ctx context.Context, method, path string, in, out any, timeout time.Duration) error {
	c := a.C
	if c.Base == "" {
		return a.noFleet(method, path)
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if c.Agent != "" {
		req.Header.Set(identity.Header, c.Agent)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := deskHTTP().Do(req)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return err
		}
		// The call's own time ran out (not a dial that failed): fleetd is
		// there, and busy.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("fleetd at %s did not answer in time: %w", c.Base, context.DeadlineExceeded)
		}
		return fmt.Errorf("fleetd unreachable at %s: %w", c.Base, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &StatusError{Code: resp.StatusCode, Msg: e.Error, Body: b}
		}
		return &StatusError{Code: resp.StatusCode, Msg: "fleetd: " + resp.Status, Body: b}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (a *API) Watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	if a.F != nil {
		return a.F.watch(ctx, since, a.watch)
	}
	return a.watch(ctx, since)
}

func (a *API) watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	var s fleetapi.Snapshot
	err := a.Do(ctx, "GET", fleetapi.PathWatch+"?since="+fmt.Sprint(since), nil, &s, watchTimeout)
	var se *StatusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return nil, errors.New("this fleetd has no " + fleetapi.PathWatch + ": it is older than this fleetctl")
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (a *API) Screens(ctx context.Context, workers []string, lines int) ([]fleetapi.Screen, error) {
	q := url.Values{"workers": {strings.Join(workers, ",")}, "lines": {fmt.Sprint(lines)}}
	var r fleetapi.ScreensReply
	if err := a.Do(ctx, "GET", fleetapi.PathScreens+"?"+q.Encode(), nil, &r, CallTimeout); err != nil {
		return nil, err
	}
	return r.Screens, nil
}

// CallTimeout bounds every call but the watch.
const CallTimeout = 30 * time.Second

func taskPath(id, verb string) string {
	p := "/v1/tasks/" + url.PathEscape(id)
	if verb != "" {
		p += "/" + verb
	}
	return p
}

func (a *API) Task(ctx context.Context, id string) (*fleetapi.TaskDetail, error) {
	var d fleetapi.TaskDetail
	if err := a.Do(ctx, "GET", taskPath(id, ""), nil, &d, CallTimeout); err != nil {
		return nil, err
	}
	return &d, nil
}

func (a *API) Run(ctx context.Context, r fleetapi.RunRequest) (*fleetapi.RunReply, error) {
	req := map[string]any{"brief": r.Brief, "repo": r.Repo, "agent": r.Agent, "from": a.From, "task": daemon.TaskID(r.Brief, time.Now())}
	if r.Model != "" {
		req["model"] = r.Model
	}
	var rep fleetapi.RunReply
	if err := a.Do(ctx, "POST", "/v1/run", req, &rep, CallTimeout); err != nil {
		return nil, err
	}
	return &rep, nil
}

func (a *API) Followup(ctx context.Context, task, text string) error {
	return a.Do(ctx, "POST", taskPath(task, "followup"), map[string]string{"from": a.From, "text": text}, nil, CallTimeout)
}

func (a *API) Answer(ctx context.Context, task, text string) error {
	return a.Do(ctx, "POST", taskPath(task, "answer"), map[string]string{"from": a.From, "text": text}, nil, CallTimeout)
}

func (a *API) Cancel(ctx context.Context, task, reason string) error {
	return a.Do(ctx, "POST", taskPath(task, "cancel"), map[string]string{"from": a.From, "reason": reason}, nil, CallTimeout)
}

func (a *API) Done(ctx context.Context, task string) error {
	return a.Do(ctx, "POST", "/v1/done", map[string]any{"task": task, "outcome": "done", "agent": "", "branch": "", "pr": "", "keep_session": false}, nil, CallTimeout)
}

func (a *API) SetModel(ctx context.Context, worker, model string) error {
	return a.Do(ctx, "POST", "/v1/agents/"+url.PathEscape(worker)+"/model", map[string]any{"model": model, "reset": false}, nil, CallTimeout)
}

func (a *API) Access(ctx context.Context) (*fleetapi.AccessList, error) {
	var l fleetapi.AccessList
	if err := a.Do(ctx, "GET", fleetapi.PathAccess, nil, &l, CallTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *API) ChangeAccess(ctx context.Context, c fleetapi.AccessChange) (*fleetapi.AccessList, error) {
	var l fleetapi.AccessList
	if err := a.Do(ctx, "POST", fleetapi.PathAccess, c, &l, CallTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *API) RefreshQuota(ctx context.Context) error {
	return a.Do(ctx, "POST", fleetapi.PathQuotaRefresh, struct{}{}, nil, time.Minute)
}

func (a *API) AWS(ctx context.Context, refresh bool) (*fleetapi.AWSReport, error) {
	p := fleetapi.PathAWS
	if refresh {
		p += "?refresh=1"
	}
	var r fleetapi.AWSReport
	// Reading every region and Cost Explorer takes a while when nothing is cached.
	if err := a.Do(ctx, "GET", p, nil, &r, 2*time.Minute); err != nil {
		return nil, err
	}
	return &r, nil
}

func (a *API) Desk(ctx context.Context, lines int) (*fleetapi.DeskList, error) {
	var l fleetapi.DeskList
	if err := a.Do(ctx, "GET", fleetapi.PathDesk+"?lines="+fmt.Sprint(lines), nil, &l, CallTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *API) DeskCreate(ctx context.Context, c fleetapi.DeskCreate) (*fleetapi.DeskSession, error) {
	var s fleetapi.DeskSession
	wait := CallTimeout
	if c.Branch != "" { // fleetd waits on worktrunk first, which runs the repository's hooks
		wait = fleetapi.DeskWorktreeWait + CallTimeout
	}
	if err := a.Do(ctx, "POST", fleetapi.PathDesk, c, &s, wait); err != nil {
		return nil, err
	}
	return &s, nil
}

func (a *API) DeskEnd(ctx context.Context, name string) error {
	return a.Do(ctx, "DELETE", fleetapi.PathDesk+"/"+url.PathEscape(name), nil, nil, CallTimeout)
}

func (a *API) DeskDirs(ctx context.Context, prefix string) ([]string, error) {
	var d struct {
		Dirs []string `json:"dirs"`
	}
	if err := a.Do(ctx, "GET", fleetapi.PathDeskDirs+"?prefix="+url.QueryEscape(prefix), nil, &d, CallTimeout); err != nil {
		return nil, err
	}
	return d.Dirs, nil
}
