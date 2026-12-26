package fleetctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/server"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// tuiCmd is `fleetctl tui [--demo [--guest]] [--no-anim] [--project [id]]`:
// the full-screen TUI on fleetd, or on a made-up fleet with --demo;
// --project opens the project view.
func tuiCmd(args []string) error {
	var demo, guest, noAnim bool
	var project projectFlag
	_, pos, err := flags("tui", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&demo, "demo", false, "")
		fs.BoolVar(&guest, "guest", false, "")
		fs.BoolVar(&noAnim, "no-anim", false, "")
		fs.Var(&project, "project", "")
	})
	if err != nil {
		return err
	}
	if project.set && project.id == "" && len(pos) == 1 {
		project.id, pos = pos[0], nil
	}
	if len(pos) > 0 {
		return errors.New("usage: fleetctl tui [--demo [--guest]] [--no-anim] [--project [id]]")
	}
	if guest && !demo {
		return errors.New("--guest shows the demo as a guest sees it: add --demo")
	}
	if !stdioIsTerminal() {
		return errors.New("fleetctl tui needs a terminal")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	opts := tui.Options{Version: server.Version, NoAnim: noAnim || os.Getenv("NO_COLOR") != "",
		NoSplash: os.Getenv("FLEETCTL_NO_SPLASH") != "", Attach: AttachCommand}
	if demo {
		role := fleetapi.RoleAdmin
		if guest {
			role = fleetapi.RoleGuest
		}
		f := fleetapi.NewFake(role, time.Now)
		go stepEvery(ctx, f, 2*time.Second)
		opts.Client, opts.Attach = f, demoAttach // its agents are made up: no session to join
	} else {
		c, err := newClient()
		if err != nil {
			return err
		}
		ac := &apiClient{c: c, from: sessionName()}
		tokenNote = func(string) {} // the screen is the TUI's
		if c.tailnet != "" {
			if ts, err := tailscaled(); err == nil {
				sf, _ := fleetOn(c.tailnet)
				ac.f = newFollower(ts, c, sf.Host)
				opts.Fleet, opts.FleetNotice, opts.Fleets = ac.f.header, ac.f.takeNotice, tuiFleets{ac.f}
				tokenNote = ac.f.tell
				go ac.f.run(ctx)
			}
		}
		opts.Client = ac
		now := func() *client {
			if ac.f != nil {
				return ac.f.client()
			}
			return c
		}
		opts.Screens, opts.Ext = screen.All(), tuiExts{ac}
		opts.Name = func() string { return shownName(now()) }
		opts.RefreshName = func(ctx context.Context) string { return refreshName(ctx, now()) }
		opts.DeskState, opts.FilesState = statePaths(c.tailnet)
		opts.Clipboard = clipboard.Bridge()
		opts.Local = onFleetdsMachine(c.base) && os.Getenv("FLEET_DESK_UPLOAD") != "1"
	}
	if dir, err := os.UserConfigDir(); err == nil {
		opts.SplashState = filepath.Join(dir, "fleetctl", "splash")
	}
	if project.set {
		return tui.RunProject(ctx, opts, project.id)
	}
	return tui.Run(ctx, opts)
}

// projectFlag is --project, alone (pick one) or with a project's id.
type projectFlag struct {
	set bool
	id  string
}

func (p *projectFlag) String() string   { return p.id }
func (p *projectFlag) IsBoolFlag() bool { return true }
func (p *projectFlag) Set(v string) error {
	p.set = true
	if v != "true" {
		p.id = v
	}
	return nil
}

// onFleetdsMachine: fleetd runs where fleetctl does (its address is this
// machine's, or this is a fleet host reaching its own fleetd), so a file
// here is a file there.
func onFleetdsMachine(base string) bool {
	if u, err := url.Parse(base); err == nil {
		h := u.Hostname()
		if h == "localhost" {
			return true
		}
		if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	_, err := os.Stat(configPath())
	return err == nil && os.Getenv("FLEETD_URL") == ""
}

// stepEvery moves the demo fleet on until ctx ends.
func stepEvery(ctx context.Context, f *fleetapi.Fake, d time.Duration) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			f.Step()
		}
	}
}

// stdioIsTerminal: both stdin and stdout are a terminal, so plain
// `fleetctl` may open the TUI.
func stdioIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

// demoAttach is ssh in the demo, whose agents have no sessions.
func demoAttach(worker string, mode fleetapi.TermMode) tea.ExecCommand {
	return demoSSH{}
}

type demoSSH struct{}

func (demoSSH) Run() error {
	return errors.New("the demo's agents are made up: run fleetctl tui to ssh into real ones")
}
func (demoSSH) SetStdin(io.Reader)  {}
func (demoSSH) SetStdout(io.Writer) {}
func (demoSSH) SetStderr(io.Writer) {}

// apiClient is fleetapi.Client over fleetd's routes, the same ones the CLI
// commands use, as the session from.
type apiClient struct {
	c    *client
	from string
	f    *follower       // the tailnet's fleet, when it follows one
	gen  <-chan struct{} // c's fleet is followed until it closes; nil when bound to none
	idle bool            // c has no base while Tailscale is being switched
}

// at is the client to call now and the gen it belongs to: the followed fleet's, else c.
func (a *apiClient) at() (*client, <-chan struct{}) {
	if a.f != nil {
		return a.f.current()
	}
	return a.c, a.gen
}

func (a *apiClient) cur() *client {
	c, _ := a.at()
	if a.gone() {
		stale := *c
		stale.base = "" // bound to a fleet no longer followed: nothing is sent
		return &stale
	}
	return c
}

// bound is a on the fleet followed now, for good.
func (a *apiClient) bound() *apiClient {
	c, gen := a.at()
	return &apiClient{c: c, from: a.from, gen: gen, idle: a.idle || a.f != nil && a.f.waiting(c)}
}

// OnFleet is tui.FleetBinder: the tabs' client, new each time the fleet changes.
func (a *apiClient) OnFleet() fleetapi.Client {
	deskHTTP().CloseIdleConnections() // the old fleet's, should the new one's have its address
	return a.bound()
}

// gone: the fleet a is bound to is no longer the one followed.
func (a *apiClient) gone() bool {
	select {
	case <-a.gen:
		return true
	default:
		return false
	}
}

// onFleet is ctx, ended when a's fleet is no longer followed.
func (a *apiClient) onFleet(ctx context.Context) (context.Context, context.CancelFunc) {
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
func (a *apiClient) noFleet(method, path string) error {
	if a.idle {
		return changed(method, path)
	}
	return fmt.Errorf("no fleetd for this device on tailnet %s", a.c.tailnet)
}

// changed is the error of a call its fleet's change cut off.
func changed(method, path string) error {
	path, _, _ = strings.Cut(path, "?")
	return fmt.Errorf("%s %s: %w", method, path, tui.ErrFleetChanged)
}

// watchTimeout outlasts fleetd's 25-second long poll.
const watchTimeout = 60 * time.Second

// do is client.do with a context: a call the TUI gives up on (it quit, a
// newer one superseded it) stops at once.
func (a *apiClient) do(ctx context.Context, method, path string, in, out any, timeout time.Duration) error {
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
func (a *apiClient) call(ctx context.Context, method, path string, in, out any, timeout time.Duration) error {
	c := a.c
	if c.base == "" {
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
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		req.Header.Set(identity.Header, c.agent)
	}
	req.Header.Set("Content-Type", "application/json")
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, context.Canceled) {
			return err
		}
		// The call's own time ran out (not a dial that failed): fleetd is
		// there, and busy.
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("fleetd at %s did not answer in time: %w", c.base, context.DeadlineExceeded)
		}
		return fmt.Errorf("fleetd unreachable at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &statusError{Code: resp.StatusCode, msg: e.Error, Body: b}
		}
		return &statusError{Code: resp.StatusCode, msg: "fleetd: " + resp.Status, Body: b}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (a *apiClient) Watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	if a.f != nil {
		return a.f.watch(ctx, since, a.watch)
	}
	return a.watch(ctx, since)
}

func (a *apiClient) watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) {
	var s fleetapi.Snapshot
	err := a.do(ctx, "GET", fleetapi.PathWatch+"?since="+fmt.Sprint(since), nil, &s, watchTimeout)
	var se *statusError
	if errors.As(err, &se) && se.Code == http.StatusNotFound {
		return nil, errors.New("this fleetd has no " + fleetapi.PathWatch + ": it is older than this fleetctl")
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (a *apiClient) Screens(ctx context.Context, workers []string, lines int) ([]fleetapi.Screen, error) {
	q := url.Values{"workers": {strings.Join(workers, ",")}, "lines": {fmt.Sprint(lines)}}
	var r fleetapi.ScreensReply
	if err := a.do(ctx, "GET", fleetapi.PathScreens+"?"+q.Encode(), nil, &r, callTimeout); err != nil {
		return nil, err
	}
	return r.Screens, nil
}

// callTimeout bounds every call but the watch.
const callTimeout = 30 * time.Second

func taskPath(id, verb string) string {
	p := "/v1/tasks/" + url.PathEscape(id)
	if verb != "" {
		p += "/" + verb
	}
	return p
}

func (a *apiClient) Task(ctx context.Context, id string) (*fleetapi.TaskDetail, error) {
	var d fleetapi.TaskDetail
	if err := a.do(ctx, "GET", taskPath(id, ""), nil, &d, callTimeout); err != nil {
		return nil, err
	}
	return &d, nil
}

func (a *apiClient) Run(ctx context.Context, r fleetapi.RunRequest) (*fleetapi.RunReply, error) {
	req := map[string]any{"brief": r.Brief, "repo": r.Repo, "agent": r.Agent, "from": a.from, "task": daemon.TaskID(r.Brief, time.Now())}
	if r.Model != "" {
		req["model"] = r.Model
	}
	var rep fleetapi.RunReply
	if err := a.do(ctx, "POST", "/v1/run", req, &rep, callTimeout); err != nil {
		return nil, err
	}
	return &rep, nil
}

func (a *apiClient) Followup(ctx context.Context, task, text string) error {
	return a.do(ctx, "POST", taskPath(task, "followup"), map[string]string{"from": a.from, "text": text}, nil, callTimeout)
}

func (a *apiClient) Answer(ctx context.Context, task, text string) error {
	return a.do(ctx, "POST", taskPath(task, "answer"), map[string]string{"from": a.from, "text": text}, nil, callTimeout)
}

func (a *apiClient) Cancel(ctx context.Context, task, reason string) error {
	return a.do(ctx, "POST", taskPath(task, "cancel"), map[string]string{"from": a.from, "reason": reason}, nil, callTimeout)
}

func (a *apiClient) Done(ctx context.Context, task string) error {
	return a.do(ctx, "POST", "/v1/done", map[string]any{"task": task, "outcome": "done", "agent": "", "branch": "", "pr": "", "keep_session": false}, nil, callTimeout)
}

func (a *apiClient) SetModel(ctx context.Context, worker, model string) error {
	return a.do(ctx, "POST", "/v1/agents/"+url.PathEscape(worker)+"/model", map[string]any{"model": model, "reset": false}, nil, callTimeout)
}

func (a *apiClient) Access(ctx context.Context) (*fleetapi.AccessList, error) {
	var l fleetapi.AccessList
	if err := a.do(ctx, "GET", fleetapi.PathAccess, nil, &l, callTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *apiClient) ChangeAccess(ctx context.Context, c fleetapi.AccessChange) (*fleetapi.AccessList, error) {
	var l fleetapi.AccessList
	if err := a.do(ctx, "POST", fleetapi.PathAccess, c, &l, callTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *apiClient) RefreshQuota(ctx context.Context) error {
	return a.do(ctx, "POST", fleetapi.PathQuotaRefresh, struct{}{}, nil, time.Minute)
}

func (a *apiClient) AWS(ctx context.Context, refresh bool) (*fleetapi.AWSReport, error) {
	p := fleetapi.PathAWS
	if refresh {
		p += "?refresh=1"
	}
	var r fleetapi.AWSReport
	// Reading every region and Cost Explorer takes a while when nothing is cached.
	if err := a.do(ctx, "GET", p, nil, &r, 2*time.Minute); err != nil {
		return nil, err
	}
	return &r, nil
}

func (a *apiClient) Desk(ctx context.Context, lines int) (*fleetapi.DeskList, error) {
	var l fleetapi.DeskList
	if err := a.do(ctx, "GET", fleetapi.PathDesk+"?lines="+fmt.Sprint(lines), nil, &l, callTimeout); err != nil {
		return nil, err
	}
	return &l, nil
}

func (a *apiClient) DeskCreate(ctx context.Context, c fleetapi.DeskCreate) (*fleetapi.DeskSession, error) {
	var s fleetapi.DeskSession
	wait := callTimeout
	if c.Branch != "" { // fleetd waits on worktrunk first, which runs the repository's hooks
		wait = fleetapi.DeskWorktreeWait + callTimeout
	}
	if err := a.do(ctx, "POST", fleetapi.PathDesk, c, &s, wait); err != nil {
		return nil, err
	}
	return &s, nil
}

func (a *apiClient) DeskEnd(ctx context.Context, name string) error {
	return a.do(ctx, "DELETE", fleetapi.PathDesk+"/"+url.PathEscape(name), nil, nil, callTimeout)
}

func (a *apiClient) DeskDirs(ctx context.Context, prefix string) ([]string, error) {
	var d struct {
		Dirs []string `json:"dirs"`
	}
	if err := a.do(ctx, "GET", fleetapi.PathDeskDirs+"?prefix="+url.QueryEscape(prefix), nil, &d, callTimeout); err != nil {
		return nil, err
	}
	return d.Dirs, nil
}
