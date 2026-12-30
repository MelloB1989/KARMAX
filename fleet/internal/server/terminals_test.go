package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/sockowner"
)

// termDesk is a desk with a terminal (sh, a login shell) beside Claude Code (api).
type termDesk struct{ *fakeDesk }

func (d termDesk) list() fleetapi.DeskList {
	return fleetapi.DeskList{Host: "box-a", Version: "v2", Workspaces: []fleetapi.DeskWorkspace{{ID: "main", Name: "Main", Layout: "tabs"}},
		Sessions: []fleetapi.DeskSession{
			{Name: "api", Command: "claude", Workspace: "main", Running: true, Status: fleetapi.StatusIdle},
			{Name: "sh", Command: "shell", Workspace: "main", Running: true},
		}}
}

func (d termDesk) Changes(context.Context, string, time.Duration) (fleetapi.DeskList, error) {
	return d.list(), nil
}

func (d termDesk) List(_ context.Context, lines int) (fleetapi.DeskList, error) {
	d.record("list %d", lines)
	return d.list(), nil
}

func (d termDesk) Update(_ context.Context, name string, _ fleetapi.DeskUpdate) (fleetapi.DeskSession, error) {
	d.record("update %s", name)
	return fleetapi.DeskSession{Name: name}, nil
}

func (d termDesk) End(_ context.Context, name string) error {
	d.record("end %s", name)
	return nil
}

// termRoute is one route that reaches the terminal sh.
type termRoute struct{ method, path, body string }

var termRoutes_ = []termRoute{
	{"POST", "/v1/desk", `{"dir":"/home/op/code","command":"bash"}`},
	{"POST", "/v1/desk", `{"dir":"/home/op/code","command":"claude; bash"}`},
	{"PATCH", "/v1/desk/sh", `{"label":"x"}`},
	{"DELETE", "/v1/desk/sh", ""},
	{"POST", "/v1/desk/sh/tell", `{"from":"mira","text":"ls"}`},
	{"POST", "/v1/desk/paste?session=sh&file=a.txt", "A"},
	{"GET", "/v1/desk/file?path=/nowhere/x", ""}, // any file of the account, whatever the session
	{"DELETE", "/v1/desk/workspaces/main?end=1", ""},
	{"GET", "/v1/term/desk:sh?mode=type", ""},
	{"GET", "/v1/term/desk:sh?mode=watch", ""},
}

// sandboxKey is a sandbox agent's own key, as the tokens below know it.
var sandboxKey = identity.SandboxKey("full", "agent-07")

func termTokens() Tokens {
	return Tokens{Full: "full", Relay: "relay", Console: "console", Sandboxes: []string{"agent-07"},
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}
}

// termSetup is the API with the terminal gate set to set, and the tailnet before it.
func termSetup(t *testing.T, set *bool) (*fakeDesk, http.Handler, http.Handler) {
	t.Helper()
	d := &fakeDesk{}
	api := Handler(WithTerminals(WithDesk(&fake{}, termDesk{d}), set), termTokens(), nil)
	tn := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	return d, api, tn
}

// local is a request on fleetd's loopback listener "api" from 127.0.0.1:50000.
func local(h http.Handler, method, path, token, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:50000"
	req.Host = "127.0.0.1:7878"
	ctx := context.WithValue(OnListener(req.Context(), "api"), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7878})
	req = req.WithContext(ctx)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// owner has the system say that uid holds the other end of every loopback connection.
func owner(t *testing.T, uid int, err error) {
	t.Helper()
	was, wasUID := ownerOfConn, ownUID
	ownerOfConn = func(_, _ netip.AddrPort) (int, error) { return uid, err }
	ownUID = func() int { return 1000 }
	t.Cleanup(func() { ownerOfConn, ownUID = was, wasUID })
}

// refusedTerm is the gate's answer: refused, or (to whom may not see it) no such session.
func refusedTerm(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized ||
		rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), `no session \"sh\"`)
}

func termOn() *bool  { b := true; return &b }
func termOff() *bool { b := false; return &b }

// Attack tests 2, 3 and 7 (spec C1): each token kind, the operator's token
// from another OS account, over Tailscale and on the relay listener.
func TestOnlyTheOperatorsOwnAccountOpensATerminal(t *testing.T) {
	_, api, _ := termSetup(t, nil)
	for _, c := range []struct {
		name  string
		uid   int
		err   error
		token string
		ok    bool
	}{
		{"own account", 1000, nil, "full", true},
		{"root", 0, nil, "full", true},
		{"another account", 1001, nil, "full", false},
		{"cannot tell", 0, errors.New("table unreadable"), "full", false},
		{"relay", 1000, nil, "relay", false},
		{"console", 1000, nil, "console", false},
		{"lead", 1000, nil, "lead-token", false},
		{"sandbox", 1000, nil, sandboxKey, false},
		{"none", 1000, nil, "", false},
	} {
		owner(t, c.uid, c.err)
		for _, r := range termRoutes_ {
			rec := local(api, r.method, r.path, c.token, r.body)
			if refusedTerm(rec) == c.ok {
				t.Errorf("%s: %s %s: %d %s", c.name, r.method, r.path, rec.Code, rec.Body)
			}
		}
		list := local(api, "GET", "/v1/desk?lines=5", c.token, "")
		if shown := strings.Contains(list.Body.String(), `"sh"`); shown != c.ok {
			t.Errorf("%s: the terminal listed %v: %s", c.name, shown, list.Body)
		}
	}
	owner(t, 1000, nil)
	full := httptest.NewRequest("GET", "/v1/term/desk:sh?mode=type", nil)
	full.RemoteAddr = "192.0.2.5:40000" // the full token, not from the host itself
	full.Header.Set("Authorization", "Bearer full")
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, full)
	if !refusedTerm(rec) {
		t.Errorf("the full token from elsewhere: %d", rec.Code)
	}
	relay := httptest.NewRequest("GET", "/v1/term/desk:sh?mode=type", nil)
	relay.RemoteAddr = "127.0.0.1:50000"
	relay = relay.WithContext(context.WithValue(OnListener(relay.Context(), "relay"), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7879}))
	relay.Header.Set("Authorization", "Bearer full")
	rec = httptest.NewRecorder()
	api.ServeHTTP(rec, relay)
	if !refusedTerm(rec) {
		t.Errorf("the full token on the relay listener: %d", rec.Code)
	}
}

// Windows and other systems that do not say whose a connection is: absent
// stays as before, true gives no local token.
func TestASystemThatCannotTellKeepsTheOldWayOnlyWhenAbsent(t *testing.T) {
	// ErrNoOwner: the system lists no socket with an owner (WSL1, Windows). ErrNotYet (a connection not listed,
	// though others are: not taken yet, or closed already) is never proof.
	for _, why := range []error{sockowner.ErrNoOwner, sockowner.ErrNotYet} {
		owner(t, 0, why)
		for _, c := range []struct {
			set *bool
			ok  bool
		}{{nil, why == sockowner.ErrNoOwner}, {termOn(), false}, {termOff(), false}} {
			_, api, _ := termSetup(t, c.set)
			if rec := local(api, "DELETE", "/v1/desk/sh", "full", ""); refusedTerm(rec) == c.ok {
				t.Errorf("%v, set %v: %d %s", why, c.set, rec.Code, rec.Body)
			}
		}
	}
}

// Attack tests 2, 4 and 5: on the tailnet only the admin's own device.
func TestOnlyAnAdminDeviceOpensATerminalOverTailscale(t *testing.T) {
	t.Parallel()
	_, _, tn := termSetup(t, nil)
	for _, c := range []struct {
		name, ip string
		ok       bool
	}{
		{"admin", opIP, true},
		{"guest", ramIP, false},
		{"another guest", friendIP, false},
		{"tagged machine", taggedIP, false},
		{"untagged stranger", outIP, false},
		{"admin's name, another device number", evilIP, false},
	} {
		for _, r := range termRoutes_ {
			rec := tdo(t, tn, r.method, r.path, c.ip, "full", r.body)
			if refusedTerm(rec) == c.ok {
				t.Errorf("%s: %s %s: %d %s", c.name, r.method, r.path, rec.Code, rec.Body)
			}
		}
		list := tdo(t, tn, "GET", "/v1/desk?lines=5", c.ip, "", "")
		if strings.Contains(list.Body.String(), `"sh"`) != c.ok {
			t.Errorf("%s: list %d %s", c.name, list.Code, list.Body)
		}
	}
}

func TestADeviceSharedInOpensNoTerminal(t *testing.T) {
	t.Parallel()
	d := &fakeDesk{}
	api := Handler(WithTerminals(WithDesk(&fake{}, termDesk{d}), nil), termTokens(), nil)
	who := fakeWho{opIP: {Login: "op@example.com", Node: "op-laptop.tail1234.ts.net", StableID: "nOP", Shared: true}}
	tn := Tailnet(api, who, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	if rec := tdo(t, tn, "DELETE", "/v1/desk/sh", opIP, "", ""); !refusedTerm(rec) {
		t.Errorf("shared in: %d %s", rec.Code, rec.Body)
	}
}

// Attack test 1: false closes every route to every caller; Claude Code stays.
func TestTerminalsOffIsOffForEverybody(t *testing.T) {
	owner(t, 1000, nil)
	_, api, tn := termSetup(t, termOff())
	for _, r := range termRoutes_ {
		if rec := local(api, r.method, r.path, "full", r.body); !refusedTerm(rec) {
			t.Errorf("operator: %s %s: %d", r.method, r.path, rec.Code)
		}
		if rec := tdo(t, tn, r.method, r.path, opIP, "", r.body); !refusedTerm(rec) {
			t.Errorf("admin: %s %s: %d", r.method, r.path, rec.Code)
		}
	}
	if rec := tdo(t, tn, "POST", "/v1/desk", opIP, "", `{"dir":"/home/op/code","command":"claude --model opus"}`); rec.Code != 201 && rec.Code != 200 {
		t.Errorf("Claude Code with terminals off: %d %s", rec.Code, rec.Body)
	}
	if rec := tdo(t, tn, "DELETE", "/v1/desk/api", opIP, "", ""); refusedTerm(rec) {
		t.Errorf("ending Claude Code with terminals off: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("GET", fleetapi.PathAbout, nil)
	req.RemoteAddr, req.Host = net.JoinHostPort(opIP, "40001"), "100.64.0.1:7878"
	about := httptest.NewRecorder()
	tn.ServeHTTP(about, req)
	if about.Code != 200 || strings.Contains(about.Body.String(), "terminals") {
		t.Errorf("about while off: %d %s", about.Code, about.Body)
	}
}

// Attack test 6: a web page, on the start, the routes and the websocket.
func TestAWebPageOpensNoTerminal(t *testing.T) {
	owner(t, 1000, nil)
	_, api, tn := termSetup(t, nil)
	for _, h := range [][]string{{"Origin", "http://evil.example"}, {"Origin", "null"}, {"Sec-Fetch-Site", "same-origin"}, {"Sec-Fetch-Site", "cross-site"}} {
		for _, r := range termRoutes_ {
			if rec := local(api, r.method, r.path, "full", r.body, h...); !refusedTerm(rec) {
				t.Errorf("%v: %s %s: %d", h, r.method, r.path, rec.Code)
			}
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			req.RemoteAddr = net.JoinHostPort(opIP, "40001")
			req.Host = "kali.tailnet-example.ts.net:7878"
			req.Header.Set(h[0], h[1])
			rec := httptest.NewRecorder()
			tn.ServeHTTP(rec, req)
			if !refusedTerm(rec) {
				t.Errorf("tailnet %v: %s %s: %d", h, r.method, r.path, rec.Code)
			}
			if rec.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("a CORS header: %v", rec.Header())
			}
		}
	}
	// No GET starts or changes anything: a page's image or link reaches no terminal.
	d, api2, _ := termSetup(t, nil)
	for _, p := range []string{"/v1/desk?command=bash&dir=/tmp", "/v1/desk/sh?end=1"} {
		local(api2, "GET", p, "full", "")
	}
	for _, c := range d.asked() {
		if strings.HasPrefix(c, "create") || strings.HasPrefix(c, "end") {
			t.Errorf("a GET did %q", c)
		}
	}
}

// The screens route shows no terminal's text to whom the gate refuses.
func TestScreensShowNoTerminalToAGuest(t *testing.T) {
	t.Parallel()
	_, _, tn := termSetup(t, termOff())
	rec := tdo(t, tn, "GET", "/v1/screens?workers=desk:sh", opIP, "", "")
	if strings.Contains(rec.Body.String(), "desk:sh") {
		t.Errorf("a terminal's screen while off: %s", rec.Body)
	}
}

// About says terminals only to whom may use them.
func TestAboutSaysTerminalsToWhoMay(t *testing.T) {
	t.Parallel()
	_, _, tn := termSetup(t, nil)
	about := func(ip string) string {
		req := httptest.NewRequest("GET", fleetapi.PathAbout, nil)
		req.RemoteAddr, req.Host = net.JoinHostPort(ip, "40001"), "100.64.0.1:7878"
		rec := httptest.NewRecorder()
		tn.ServeHTTP(rec, req)
		return fmt.Sprint(rec.Code, rec.Body)
	}
	if got := about(opIP); !strings.Contains(got, `"terminals":1`) {
		t.Errorf("admin: %s", got)
	}
	if got := about(ramIP); strings.Contains(got, "terminals") {
		t.Errorf("guest: %s", got)
	}
}

// The chat API never reaches a terminal, Claude Code in it or not.
func TestATerminalIsNoChat(t *testing.T) {
	t.Parallel()
	for _, s := range []fleetapi.DeskSession{
		{Name: "sh", Command: "shell", Claude: "x", Running: true, Run: "claude"},
		{Name: "b", Command: "claude; bash", Claude: "x", Running: true},
		{Name: "o", Command: "bash", Owner: "friend@example.com"},
	} {
		if isChat(s) {
			t.Errorf("%+v is a chat", s)
		}
	}
	if !isChat(fleetapi.DeskSession{Name: "c", Command: "claude --model opus"}) {
		t.Error("Claude Code is no chat")
	}
}

// Attack test 9: the record names who, device, way, when; never text.
func TestTheRecordOfATerminalHasNoText(t *testing.T) {
	t.Parallel()
	_, _, tn := termSetup(t, nil)
	tdo(t, tn, "POST", "/v1/desk", opIP, "", `{"name":"rec-1","dir":"/home/op/code","command":"bash -c 'echo secret-words'"}`)
	tdo(t, tn, "POST", "/v1/desk/paste?session=sh&file=a.txt", opIP, "", "pasted-words")
	termFake.mu.Lock()
	defer termFake.mu.Unlock()
	var found bool
	for _, ev := range termFake.events {
		if ev.Device != "nOP" || ev.Way != wayTailscale { // the local network's tests open terminals too
			continue
		}
		found = true
		if ev.Phase != "open" && ev.Phase != "close" || ev.Way != wayTailscale || ev.At.IsZero() || ev.Who == "" {
			t.Errorf("record %+v", ev)
		}
		b := ev.Who + ev.Worker + ev.How + string(ev.Mode)
		if strings.Contains(b, "secret") || strings.Contains(b, "pasted") {
			t.Errorf("text in the record: %+v", ev)
		}
	}
	if !found {
		t.Error("no record of the open")
	}
}

// At most 4 terminals a device.
func TestFourTerminalsADevice(t *testing.T) {
	t.Parallel()
	tm := &terminals{open: map[string]int{}}
	var rel []func()
	for range 4 {
		r, err := tm.held("nOP")
		if err != nil {
			t.Fatal(err)
		}
		rel = append(rel, r)
	}
	if _, err := tm.held("nOP"); err == nil {
		t.Error("a fifth")
	}
	if _, err := tm.held("nRAM"); err != nil {
		t.Error("another device's first:", err)
	}
	rel[0]()
	rel[0]()
	if _, err := tm.held("nOP"); err != nil {
		t.Error("after one closed:", err)
	}
	if _, err := tm.held("nOP"); err == nil {
		t.Error("a release counted twice")
	}
}

// Attack test 4: the tag goes, or Tailscale names another person, while
// the terminal is open: cut within terminalAsk.
func TestATerminalIsCutWhenItsRightsGo(t *testing.T) {
	was := terminalAsk
	terminalAsk = 20 * time.Millisecond
	t.Cleanup(func() { terminalAsk = was })
	for _, c := range []string{"tag", "person"} {
		admin := &Caller{Login: "op@example.com", Role: "admin", StableID: "nOP"}
		role := make(chan string, 1)
		role <- "admin"
		st := newStanding(admin, nil, func() <-chan struct{} { return nil }, func() (*Caller, error) {
			r := <-role
			role <- r
			return &Caller{Login: "op@example.com", Role: r, StableID: "nOP"}, nil
		})
		gone := make(chan struct{})
		st.still = func() error {
			select {
			case <-gone:
				return errors.New("another person's now")
			default:
				return nil
			}
		}
		req := httptest.NewRequest("GET", "/v1/term/desk:sh", nil)
		req = req.WithContext(context.WithValue(req.Context(), standingKey{}, st))
		ops := WithTerminals(WithDesk(&fake{}, termDesk{&fakeDesk{}}), nil)
		ctx, cancel := whileTerminal(req.Context(), req, ops)
		time.Sleep(60 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatalf("%s: cut while allowed: %v", c, context.Cause(ctx))
		}
		if c == "tag" {
			<-role
			role <- "guest"
		} else {
			close(gone)
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
			t.Errorf("%s: not cut", c)
		}
		cancel()
	}
}

// The one decision on a session's kind.
func TestWhatIsATerminal(t *testing.T) {
	t.Parallel()
	for cmd, want := range map[string]bool{
		"claude": false, "claude --model opus": false, "claude --disallowedTools AskUserQuestion,ExitPlanMode": false,
		"shell": true, "bash": true, "claude; bash": true, "claude && sh": true, "claude $(id)": true, "claude `id`": true,
		"claude\nbash": true, "claude #(x)": true, "claude  --x": true, "claude 'a b'": true, "claude|sh": true, "claude>x": true,
		"claudex": true, "/usr/bin/claude": true, " claude": true, "claude ../..": true, // a word after claude: a prompt or a sub-command (claude doctor)
	} {
		if got := fleetapi.IsTerminal(cmd); got != want {
			t.Errorf("%q: %v, want %v", cmd, got, want)
		}
	}
}

// GET /v1/desk/file reads any file of fleetd's account: the terminal gate, whatever the session or none. The operator's
// own account and an admin device read it while desk.terminals is absent or true; false closes it to everybody.
func TestADeskFileIsATerminalsRead(t *testing.T) {
	owner(t, 1000, nil)
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := "/v1/desk/file?path=" + url.QueryEscape(file)
	for _, set := range []*bool{nil, termOn(), termOff()} {
		open := set == nil || *set
		_, api, tn := termSetup(t, set)
		if rec := local(api, "GET", path, "full", ""); (rec.Code == 200 && rec.Body.String() == "hello") != open {
			t.Errorf("set %v, the operator's account: %d %s", set, rec.Code, rec.Body)
		}
		if rec := tdo(t, tn, "GET", path, opIP, "", ""); (rec.Code == 200 && rec.Body.String() == "hello") != open {
			t.Errorf("set %v, the admin's device: %d %s", set, rec.Code, rec.Body)
		}
		for _, token := range []string{"relay", "console", "lead-token", sandboxKey, ""} {
			if rec := local(api, "GET", path, token, ""); rec.Code == 200 || strings.Contains(rec.Body.String(), "hello") {
				t.Errorf("set %v, token %q: %d %s", set, token, rec.Code, rec.Body)
			}
		}
		for _, ip := range []string{ramIP, friendIP, taggedIP, outIP, evilIP} {
			if rec := tdo(t, tn, "GET", path, ip, "", ""); rec.Code == 200 || strings.Contains(rec.Body.String(), "hello") {
				t.Errorf("set %v, %s: %d %s", set, ip, rec.Code, rec.Body)
			}
		}
	}
	owner(t, 1001, nil)
	_, api, _ := termSetup(t, nil)
	if rec := local(api, "GET", path, "full", ""); rec.Code == 200 {
		t.Errorf("the operator's token from another account: %d %s", rec.Code, rec.Body)
	}
}
