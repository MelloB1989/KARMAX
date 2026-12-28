package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// chatFake is a desk with no tmux and no Claude Code behind it.
type chatFake struct {
	said      string                            // by Say, last
	sent      map[string]bool                   // by Say, all
	answered  []fleetapi.ChatAnswerPart         // to Answer, last
	questions map[string]*fleetapi.ChatQuestion // by Claude Code session
	DeskOps
	wrote      func(id, text string) *who.Person // the desk's record, nil for none
	mu         sync.Mutex
	sessions   []fleetapi.DeskSession
	spaces     []fleetapi.DeskWorkspace
	made       []fleetapi.DeskCreate
	calls      []string
	transcript map[string]string // by Claude Code session
	sayErr     error
	before     func() // in Say, before it asks whether it may
	ready      func() // in Create, likewise
}

func (f *chatFake) Changes(context.Context, string, time.Duration) (fleetapi.DeskList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fleetapi.DeskList{Sessions: slices.Clone(f.sessions), Workspaces: f.spaces}, nil
}

func (f *chatFake) Create(_ context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ready != nil {
		f.ready()
	}
	if c.Ready != nil {
		if err := c.Ready(); err != nil {
			return fleetapi.DeskSession{}, err
		}
	}
	f.calls, f.made = append(f.calls, "create"), append(f.made, c)
	s := fleetapi.DeskSession{Name: c.Name, Dir: c.Dir, Command: c.Command, Label: c.Label, User: c.User, Owner: c.Owner, OwnerDevice: c.Device, Groups: c.Groups, Running: true, Claude: "claude-" + c.Name}
	f.sessions = append(f.sessions, s)
	return s, nil
}

func (f *chatFake) End(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "end "+name)
	f.sessions = slices.DeleteFunc(f.sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
	return nil
}

func (f *chatFake) Say(_ context.Context, name, text string, may func() error) error {
	if f.before != nil {
		f.before()
	}
	if err := may(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.said = append(f.calls, "say "+name), text
	if f.sent == nil {
		f.sent = map[string]bool{}
	}
	f.sent[text] = true
	return f.sayErr
}

// Wrote knows what Say sent, as the desk's record does, unless a test has a record of its own.
func (f *chatFake) Wrote(id, text string, _ time.Time) *who.Person {
	if f.wrote != nil {
		return f.wrote(id, text)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sent[text] {
		return nil
	}
	by, _ := who.Read(text)
	return by
}

func (f *chatFake) TranscriptFrom(_ context.Context, _, id string, from int64, limit int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.transcript[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	t = t[min(from, int64(len(t))):]
	return []byte(t[:min(limit, len(t))]), nil
}

func (f *chatFake) TranscriptBefore(_ context.Context, _, id string, to int64, limit int) ([]byte, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.transcript[id]
	if !ok {
		return nil, 0, os.ErrNotExist
	}
	if n := int64(len(t)); to < 0 || to > n {
		to = n
	}
	from := max(0, to-int64(limit))
	return []byte(t[from:to]), from, nil
}

func (f *chatFake) lastSaid() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.said
}

func (f *chatFake) Question(_ context.Context, _, id string) (*fleetapi.ChatQuestion, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.questions[id], nil
}

func (f *chatFake) Answer(_ context.Context, name, id string, in []fleetapi.ChatAnswerPart, may func() error) error {
	if err := may(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if q := f.questions["claude-"+name]; q == nil || q.ID != id {
		return desk.ErrNotAsked
	}
	f.calls = append(f.calls, "answer "+name)
	f.answered = in
	return nil
}

func (f *chatFake) did() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *chatFake) write(id, text string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.transcript[id] += text
}

const palIP = "100.64.0.9" // no tag, in the group pals by its StableID

// chatRig is the tailnet with customize.yaml: stranger@other.org (no tag) and
// friend@example.com (a guest) are builders, each seeing its own; ram, a
// guest, is a watcher of all; pal's device a pal.
type chatRig struct {
	t      *testing.T
	f      *chatFake
	h, api http.Handler
	d      *devices
	g      *Groups
	file   string
	root   string // the builders' folder
	logged []string
	cfg    *config.Tailnet
	who    fakeWho
}

func (c *chatRig) yaml(text string) {
	c.t.Helper()
	if err := os.WriteFile(c.file, []byte(text), 0o600); err != nil {
		c.t.Fatal(err)
	}
}

func (c *chatRig) groups() string {
	return fmt.Sprintf(`groups:
  builders:
    logins: [Stranger@Other.org, friend@example.com]
    access: [chat.view, chat.create, chat.send, chat.delete]
    dirs: [%q]
    user: builder
  watchers:
    logins: [ram@example.com, mate@example.com]
    access: [chat.view, chat.send]
    sessions: all
    user: watcher
  pals:
    devices: [nPAL]
    access: [chat.create]
    dirs: [%q]
    user: pal
`, c.root, c.root)
}

func (c *chatRig) self(context.Context) (tailnet.Peer, error) {
	return tailnet.Peer{DNSName: "kali.tailnet-example.ts.net", HostName: "box", IPs: []netip.Addr{netip.MustParseAddr("100.64.0.1"), netip.MustParseAddr("fd7a::1")}}, nil
}

func newChatRig(t *testing.T) *chatRig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &chatRig{t: t, d: tagDevices(t), root: root, file: filepath.Join(t.TempDir(), custom.File)}
	c.f = &chatFake{transcript: map[string]string{}, sessions: []fleetapi.DeskSession{
		{Name: "desk-1", Dir: "/home/op", Command: "claude", Claude: "claude-desk", Running: true, Status: fleetapi.StatusIdle},
		{Name: "sh-1", Dir: "/home/op", Command: "htop", Running: true},
		{Name: "chat-out", Dir: root, Command: chatCommand + " --model opus", Claude: "claude-out", User: "builder", Owner: "stranger@other.org", Groups: []string{"builders"}, Running: true, Status: fleetapi.StatusWorking},
		{Name: "chat-friend", Dir: root, Command: chatCommand, Claude: "claude-friend", User: "builder", Owner: "friend@example.com", Groups: []string{"builders"}, Running: true, Status: fleetapi.StatusWaiting},
		{Name: "chat-mate", Dir: root, Command: chatCommand, Claude: "claude-mate", User: "watcher", Owner: "mate@example.com", Groups: []string{"watchers"}, Running: true, Status: fleetapi.StatusIdle},
		{Name: "chat-op", Dir: root, Command: chatCommand, Claude: "claude-op", Owner: "op@example.com", Running: true, Status: fleetapi.StatusIdle},
	}}
	c.yaml(c.groups())
	var mu sync.Mutex
	c.g = &Groups{WideMemory: true, Boundary: "acme", Path: c.file, Moved: c.d.moved.fire, Log: func(f string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		c.logged = append(c.logged, fmt.Sprintf(f, a...))
	}}
	who := fakeWho{palIP: {Login: "pal@example.com", Node: "pal.tail1234.ts.net", StableID: "nPAL"}}
	for ip, w := range tailnetWho {
		who[ip] = w
	}
	c.who = who
	c.useDesk(c.f)
	return c
}

// useDesk has the rig's fleetd run with d as its desk.
func (c *chatRig) useDesk(d ChatDesk) {
	c.api = Handler(WithDesk(&fake{}, d.(DeskOps)), Tokens{Full: "full", Relay: "relay", Console: "console", OperatorSHA256: TokenSHA256("op-token"),
		Leads: func(s string) (string, bool) { return "shop", s == "lead-token" }}, nil)
	c.cfg = &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: c.t.TempDir()}
	c.h = Tailnet(c.api, c.who, c.d, c.cfg, WithGroups(c.g),
		WithHost(c.self))
}

func (c *chatRig) do(ip, method, path, body string) *httptest.ResponseRecorder {
	return tdo(c.t, c.h, method, path, ip, "full", body)
}

const chats = fleetapi.PathChat

// Each kind of caller against each route.
func TestWhoMayChat(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	dir := c.root
	create := `{"dir":"` + dir + `","text":"hello"}`
	type want struct{ list, view, read, send, create, del int }
	for _, k := range []struct {
		who, ip, id string
		want
	}{
		{"an admin, its own", opIP, "chat-op", want{200, 200, 200, 200, 200, 200}},
		{"an admin, another's", opIP, "chat-out", want{200, 200, 200, 200, 200, 200}},
		{"an admin, the desk's", opIP, "desk-1", want{200, 200, 200, 200, 200, 200}},
		{"an admin, a shell", opIP, "sh-1", want{200, 404, 404, 404, 200, 404}},
		{"a builder with no tag, its own", outIP, "chat-out", want{200, 200, 200, 200, 200, 200}},
		{"a builder, a friend's", outIP, "chat-friend", want{200, 404, 404, 404, 200, 404}},
		{"a builder, the operator's chat", outIP, "chat-op", want{200, 404, 404, 404, 200, 404}},
		{"a builder, the desk's", outIP, "desk-1", want{200, 404, 404, 404, 200, 404}},
		{"a builder, none", outIP, "chat-none", want{200, 404, 404, 404, 200, 404}},
		{"a guest who builds, its own", friendIP, "chat-friend", want{200, 200, 200, 200, 200, 200}},
		{"a guest who builds, another's", friendIP, "chat-out", want{200, 404, 404, 404, 200, 404}},
		{"a watcher of all, one of its group's", ramIP, "chat-mate", want{200, 200, 200, 200, 403, 403}},
		{"a watcher of all, a builder's", ramIP, "chat-out", want{200, 404, 404, 404, 403, 404}},
		{"a watcher of all, the operator's chat", ramIP, "chat-op", want{200, 404, 404, 404, 403, 404}},
		{"a watcher of all, the desk's", ramIP, "desk-1", want{200, 404, 404, 404, 403, 404}},
		{"a pal that only creates", palIP, "chat-out", want{403, 404, 404, 404, 200, 404}},
		{"the admin's login on a device with no tag", evilIP, "chat-op", want{403, 403, 403, 403, 403, 403}},
		{"a tagged machine", taggedIP, "chat-out", want{403, 403, 403, 403, 403, 403}},
		{"not on the tailnet", strangeIP, "chat-out", want{403, 403, 403, 403, 403, 403}},
	} {
		before := slices.Clone(c.f.sessions)
		one := chats + "/" + k.id
		for _, r := range []struct {
			name, method, path, body string
			want                     int
			does                     string
		}{
			{"list", "GET", chats, "", k.list, ""},
			{"view", "GET", one, "", k.view, ""},
			{"read", "GET", one + "/messages", "", k.read, ""},
			{"send", "POST", one + "/messages", `{"text":"hi"}`, k.send, "say " + k.id},
			{"create", "POST", chats, create, k.create, "create"},
			{"delete", "DELETE", one, "", k.del, "end " + k.id},
		} {
			c.f.did()
			rec := c.do(k.ip, r.method, r.path, r.body)
			did := c.f.did()
			if rec.Code != r.want {
				t.Errorf("%s: %s: %d %s, want %d", k.who, r.name, rec.Code, strings.TrimSpace(rec.Body.String()), r.want)
			}
			if done := len(did) > 0; done != (r.does != "" && r.want == 200) || done && did[0] != r.does {
				t.Errorf("%s: %s did %q", k.who, r.name, did)
			}
			c.f.sessions = slices.Clone(before)
		}
	}
	// Another's, the desk's and one that is not there are told apart by nothing.
	say := func(id string) string {
		return strings.ReplaceAll(c.do(outIP, "GET", chats+"/"+id, "").Body.String(), id, "<id>")
	}
	if a, b, n := say("chat-friend"), say("desk-1"), say("chat-none"); a != n || b != n {
		t.Errorf("%s | %s | %s", a, b, n)
	}
}

// No token opens the chat API, whatever its scope.
func TestNoTokenOpensTheChatAPI(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for _, tok := range []string{"", "full", "relay", "console", "op-token", "lead-token", "wrong"} {
		for _, r := range [][2]string{{"GET", chats}, {"POST", chats}, {"GET", chats + "/chat-op"}, {"GET", chats + "/chat-op/messages"}, {"POST", chats + "/chat-op/messages"}, {"DELETE", chats + "/chat-op"}} {
			rec := do(t, c.api, r[0], r[1], tok, `{"dir":"/","text":"x"}`)
			if rec.Code != 403 || !strings.Contains(rec.Body.String(), "no token opens it") {
				t.Errorf("%s %s with %q: %d %s", r[0], r[1], tok, rec.Code, rec.Body)
			}
		}
	}
	if did := c.f.did(); len(did) > 0 {
		t.Errorf("did %q", did)
	}
}

// A device with no tag reaches the chat API, whoami and the (empty) list of its extensions; all else refuses it, and knocks, as before.
func TestAGroupOpensNothingElse(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for _, rt := range routeIndex(t, c.api) {
		method, path, _ := strings.Cut(rt.Route, " ")
		if strings.HasPrefix(path, "/v1/chat/") || allow.Always(rt.Route) || allow.Own(rt.Route) || rt.Route == "GET /v1/about" || rt.Route == "POST /v1/files" { // a chat's: chatfiles_test.go
			continue
		}
		path = pathValue.ReplaceAllString(path, "x")
		if rec := c.do(outIP, method, path, `{}`); rec.Code != 403 || !strings.Contains(rec.Body.String(), "is in a group of this fleet, but no group of theirs gives") {
			t.Errorf("%s: %d %s", rt.Route, rec.Code, rec.Body)
		}
	}
	if k, err := c.d.db.Knocks(10); err != nil || len(k) != 1 || k[0].StableID != "nOUT" {
		t.Errorf("knocks: %+v %v", k, err)
	}
	for path, code := range map[string]int{"/v1/chat/sessions/../../desk": 301, "/v1/chat": 403, "/v1/chat/sessionsx": 403} {
		if rec := c.do(outIP, "GET", path, ""); rec.Code != code && rec.Code != 307 {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	// A guest keeps what its tag gives.
	if rec := c.do(friendIP, "GET", "/v1/peek?agent=agent-09", ""); rec.Code != 200 {
		t.Errorf("a guest's own right: %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(friendIP, "GET", "/v1/inbox", ""); rec.Code != 403 {
		t.Errorf("a guest gained the inbox: %d", rec.Code)
	}
}

func TestWhoamiSaysTheGroups(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for ip, want := range map[string]map[string]string{
		outIP:    {"scope": "group", "role": "group", "name": "stranger@other.org", "groups": "builders", "access": "chat.view,chat.create,chat.send,chat.delete"},
		friendIP: {"scope": "guest", "role": "guest", "lent": "agent-09", "groups": "builders"},
		ramIP:    {"scope": "guest", "groups": "watchers", "access": "chat.view,chat.send"},
		opIP:     {"scope": "full", "role": "admin", "groups": "", "access": "chat.view,chat.create,chat.send,chat.delete"},
	} {
		rec := c.do(ip, "GET", "/v1/whoami", "")
		var got map[string]string
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Errorf("%s: %d %s", ip, rec.Code, rec.Body)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("%s: %s = %q, want %q", ip, k, got[k], v)
			}
		}
	}
}

func ids(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var l fleetapi.ChatList
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &l) != nil {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	var out []string
	for _, s := range l.Sessions {
		out = append(out, s.ID+"/"+s.Status+"/"+s.Owner+"/"+s.Model)
	}
	return strings.Join(out, " ")
}

func TestEachSeesItsOwnSessions(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	mate := "chat-mate/idle/mate@example.com/"
	out, friend, op := "chat-out/working/stranger@other.org/opus", "chat-friend/asking/friend@example.com/", "chat-op/idle/op@example.com/"
	for ip, want := range map[string]string{
		outIP: out, friendIP: friend, ramIP: mate, opIP: "desk-1/idle/operator/ " + out + " " + friend + " " + mate + " " + op,
	} {
		if got := ids(t, c.do(ip, "GET", chats, "")); got != want {
			t.Errorf("%s: %s, want %s", ip, got, want)
		}
	}
}

// customize.yaml is read as it is now. One that is broken and names nobody any
// more, or is emptied, is nobody's right but an admin's. One that is broken
// and still names a person keeps their last good right for a while: a typo
// must not lock everybody out (TestABrokenFileHoldsForTenMinutes has the limits).
func TestTheGroupsFollowTheirFile(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	code := func(ip string) int { return c.do(ip, "GET", chats, "").Code }
	if code(outIP) != 200 {
		t.Fatal("a builder is refused")
	}
	good := c.groups()
	for name, text := range map[string]string{"broken": "groups: [", "an unknown key": good + "  x: {login: [a@b.c]}\n", "emptied": "", "no groups": "groups: {}\n"} {
		c.yaml(text)
		want := 403
		if name == "an unknown key" || name == "emptied" { // broken, and the builder still stands in it, or nothing does
			want = 200
		}
		for range 3 {
			if got := code(outIP); got != want {
				t.Errorf("%s: a builder gets %d", name, got)
			}
		}
		if code(opIP) != 200 {
			t.Errorf("%s: an admin is refused", name)
		}
		c.yaml(good)
		if code(outIP) != 200 {
			t.Errorf("after %s: a builder is refused", name)
		}
	}
	if n := len(slices.DeleteFunc(slices.Clone(c.logged), func(s string) bool { return !strings.Contains(s, "no group has access") })); n != 3 {
		t.Errorf("told of 3 broken files %d times: %q", n, c.logged)
	}
	if err := os.Remove(c.file); err != nil {
		t.Fatal(err)
	}
	if code(outIP) != 403 || code(opIP) != 200 {
		t.Error("with no file")
	}
}

// Whatever ends a right ends the long poll that rests on it, at once.
func TestARightTakenAwayEndsALongPoll(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(c *chatRig){
		"taken out of the group": func(c *chatRig) { c.yaml(strings.Replace(c.groups(), "Stranger@Other.org, ", "", 1)) },
		"the group cannot view":  func(c *chatRig) { c.yaml(strings.Replace(c.groups(), "[chat.view, chat.create", "[chat.create", 1)) },
		// Broken, and the poll's caller no longer stands in it: with the name still there it would hold for BrokenGrace.
		"a broken file": func(c *chatRig) { c.yaml("groups: [") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newChatRig(t)
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			go c.g.Run(ctx)
			got := make(chan *httptest.ResponseRecorder, 1)
			go func() { got <- c.do(outIP, "GET", chats+"/chat-out/messages?wait=50", "") }()
			select {
			case rec := <-got:
				t.Fatalf("it did not wait: %d %s", rec.Code, rec.Body)
			case <-time.After(300 * time.Millisecond):
			}
			end(c)
			select {
			case rec := <-got:
				if rec.Code != 403 {
					t.Errorf("%d %s", rec.Code, rec.Body)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the poll goes on")
			}
		})
	}
}

func TestAnAdminsPollEndsWithItsTag(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	got := make(chan int, 1)
	go func() { got <- c.do(opIP, "GET", chats+"/desk-1/messages?wait=50", "").Code }()
	time.Sleep(300 * time.Millisecond)
	c.d.tag(t, opIP, "")
	select {
	case code := <-got:
		if code != 403 {
			t.Errorf("%d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the poll goes on")
	}
}

// A group's session starts in its folders alone, however another is named.
func TestAGroupStartsInItsFoldersAlone(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	other := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Mkdir(filepath.Join(c.root, "app"), 0o755))
	must(os.Mkdir(c.root+"-twin", 0o755))
	t.Cleanup(func() { os.Remove(c.root + "-twin") })
	must(os.WriteFile(filepath.Join(c.root, "file"), nil, 0o600))
	must(os.Symlink(other, filepath.Join(c.root, "out")))
	must(os.Symlink(filepath.Join(c.root, "app"), filepath.Join(c.root, "in")))
	for _, dir := range []string{"/", "/etc", other, filepath.Dir(c.root), c.root + "-twin", c.root + "/app/..", c.root + "/../" + filepath.Base(c.root), c.root + "/out", c.root + "/out/none", c.root + "/none",
		c.root + "/file", "app", "~", "~/x", "."} {
		b, _ := json.Marshal(fleetapi.ChatCreate{Dir: dir})
		if rec := c.do(outIP, "POST", chats, string(b)); rec.Code != 403 || !strings.Contains(rec.Body.String(), "want the absolute path of a folder in one of your groups' dirs") {
			t.Errorf("%s: %d %s", dir, rec.Code, rec.Body)
		}
	}
	if len(c.f.made) > 0 {
		t.Fatalf("started %+v", c.f.made)
	}
	for dir, want := range map[string]string{c.root: c.root, c.root + "/app": c.root + "/app", c.root + "/in": c.root + "/app"} {
		c.f.made, c.f.sessions = nil, nil
		if rec := c.do(outIP, "POST", chats, `{"dir":"`+dir+`","title":"T"}`); rec.Code != 200 {
			t.Fatalf("%s: %d %s", dir, rec.Code, rec.Body)
		}
		m := c.f.made[0]
		if m.Dir != want || m.User != "builder" || m.Owner != "stranger@other.org" || m.Command != chatCommand || m.Label != "T" || len(m.Name) != len("chat-")+16 {
			t.Errorf("%s: started %+v", dir, m)
		}
	}
}

// A model is a plain word: none slips a flag or a shell line into the command.
func TestAModelIsNoFlag(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for _, model := range []string{"--mcp-config=x", "-p", "opus --settings x", "opus;id", "$(id)", "`id`", "opus\nid", "opus'", "o[1m]", "a/b", "opus ", strings.Repeat("a", 65)} {
		b, _ := json.Marshal(fleetapi.ChatCreate{Dir: c.root, Model: model})
		for _, ip := range []string{outIP, opIP} {
			if rec := c.do(ip, "POST", chats, string(b)); rec.Code != 400 {
				t.Errorf("%q: %d %s", model, rec.Code, rec.Body)
			}
		}
	}
	if len(c.f.made) > 0 {
		t.Fatalf("started %+v", c.f.made)
	}
	// Nor does a command, a user or an owner of the caller's.
	rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","model":"claude-opus-5-6","command":"sh","user":"root","User":"root","owner":"op@example.com","env":["A=1"],"name":"desk-1"}`)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if m := c.f.made[0]; m.Command != chatCommand+" --model claude-opus-5-6" || m.User != "builder" || m.Owner != "stranger@other.org" || m.Env != nil || m.Name == "desk-1" {
		t.Errorf("started %+v", m)
	}
}

func TestTwoGroupsOverOneFolder(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	sub := filepath.Join(c.root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	two := func(user string) string {
		return c.groups() + "  more:\n    logins: [stranger@other.org]\n    access: [chat.create]\n    dirs: [\"" + sub + "\"]\n    " + user + "\n"
	}
	for _, k := range []struct {
		user, dir string
		code      int
	}{{"user: other", sub, 409}, {"user: other", c.root, 200}, {"user: builder", sub, 200}, {"as_operator: true", sub, 409}} {
		c.yaml(two(k.user))
		c.f.made = nil
		rec := c.do(outIP, "POST", chats, `{"dir":"`+k.dir+`"}`)
		if rec.Code != k.code || k.code == 200 && c.f.made[0].User != "builder" {
			t.Errorf("%s in %s: %d %s", k.user, k.dir, rec.Code, rec.Body)
		}
	}
}

// A message goes to a session of another OS user only from a group with as_operator, and to an admin's from none.
func TestTheOperatorsAccountTakesAsOperator(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	send := func(id string) int {
		return c.do(ramIP, "POST", chats+"/"+id+"/messages", `{"text":"x"}`).Code
	}
	for i := range c.f.sessions {
		if c.f.sessions[i].Name == "chat-mate" {
			c.f.sessions[i].User = "earlier"
		}
	}
	if code := send("chat-mate"); code != 403 {
		t.Errorf("without: %d", code)
	}
	c.yaml(strings.Replace(c.groups(), "    user: watcher", "    as_operator: true", 1))
	if code := send("chat-mate"); code != 200 {
		t.Errorf("with: %d", code)
	}
	if code := send("chat-op"); code != 404 {
		t.Errorf("an admin's: %d", code)
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	long := strings.Repeat("a", fleetapi.ChatMaxText+1)
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"`+long+`"}`); rec.Code != 413 {
		t.Errorf("a long message: %d", rec.Code)
	}
	if rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","text":"`+long+`"}`); rec.Code != 413 {
		t.Errorf("a long first message: %d", rec.Code)
	}
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"`+long[1:]+`"}`); rec.Code != 200 {
		t.Errorf("64 KB: %d", rec.Code)
	}
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":" "}`); rec.Code != 400 {
		t.Errorf("no message: %d", rec.Code)
	}
	var wg sync.WaitGroup // at once: the limit holds
	for range 10 {
		wg.Go(func() { c.do(outIP, "POST", chats, `{"dir":"`+c.root+`"}`) })
	}
	wg.Wait()
	if n := len(c.f.made); n != fleetapi.ChatMaxOpen-1 { // it had one
		t.Errorf("started %d beside its one", n)
	}
	if rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`"}`); rec.Code != 429 {
		t.Errorf("one more: %d %s", rec.Code, rec.Body)
	}
	if rec := c.do(friendIP, "POST", chats, `{"dir":"`+c.root+`"}`); rec.Code != 200 {
		t.Errorf("another person: %d", rec.Code)
	}
}

func TestASessionThatTakesNoMessage(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.sayErr = fmt.Errorf("%w: it asks something", desk.ErrNotTaking)
	if rec := c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"x"}`); rec.Code != 409 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec := c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","text":"x"}`)
	var s fleetapi.ChatSession
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil || s.ID == "" || !strings.Contains(s.Warning, "not delivered") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

const chatTranscript = `{"type":"summary","summary":"x"}
{"type":"user","uuid":"u1","timestamp":"2026-01-02T03:04:05Z","message":{"role":"user","content":"hello "}}
{"type":"user","uuid":"m1","isMeta":true,"message":{"role":"user","content":"meta"}}
{"type":"user","uuid":"m2","origin":{"kind":"task-notification"},"message":{"role":"user","content":"a task ended"}}
{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hm"},{"type":"text","text":"Hi."},{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","uuid":"r1","message":{"role":"user","content":[{"type":"tool_result","content":"secret"}]}}
{"type":"assistant","uuid":"s1","isSidechain":true,"message":{"role":"assistant","content":"side"}}
{"type":"attachment","uuid":"q1","attachment":{"type":"queued_command","commandMode":"prompt","prompt":"and this"}}
{"type":"attachment","uuid":"q2","attachment":{"type":"queued_command","commandMode":"task-notification","prompt":"no"}}
{"type":"user","uuid":"u2","message":{"role":"user","content":"<pasted_content id=\"ab12\">\nlong\n</pasted_content>"}}
`

func (c *chatRig) read(query string) (fleetapi.ChatMessages, string) {
	c.t.Helper()
	rec := c.do(outIP, "GET", chats+"/chat-out/messages?"+query, "")
	var m fleetapi.ChatMessages
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &m) != nil {
		c.t.Errorf("messages?%s: %d %s", query, rec.Code, rec.Body)
	}
	var out []string
	for _, x := range m.Messages {
		out = append(out, strings.Join([]string{x.ID, x.Role, x.Tool, x.Text}, "|"))
	}
	return m, strings.Join(out, "\n")
}

func TestMessages(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	if m, got := c.read(""); got != "" || m.Cursor != "claude-out.0" || m.Status != "working" {
		t.Errorf("before its transcript: %q %+v", got, m)
	}
	c.f.write("claude-out", chatTranscript+`{"type":"user","uuid":"half`)
	m, got := c.read("")
	if want := "u1-0|user||hello\na1-1|assistant||Hi.\na1-2|tool|Bash|{\"command\":\"ls\"}\nq1-0|user||and this\nu2-0|user||long"; got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if m.Messages[0].Time.IsZero() || m.More {
		t.Errorf("%+v", m)
	}
	// The poll answers with what comes, whole.
	done := make(chan string, 1)
	go func() { _, got := c.read("wait=20&after=" + m.Cursor); done <- got }()
	time.Sleep(200 * time.Millisecond)
	c.f.write("claude-out", `","message":{"role":"user","content":"more"}}`+"\n")
	select {
	case got := <-done:
		if got != "half-0|user||more" {
			t.Errorf("polled %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
	// A cursor of an earlier Claude Code session starts the new one.
	if _, got := c.read("after=claude-old.99999"); !strings.HasPrefix(got, "u1-0|") {
		t.Errorf("after a /clear: %q", got)
	}
	for _, bad := range []string{"x", "claude-out", "claude-out.-1", "claude-out.x"} {
		if rec := c.do(outIP, "GET", chats+"/chat-out/messages?after="+bad, ""); rec.Code != 400 {
			t.Errorf("after=%s: %d", bad, rec.Code)
		}
	}
	// Many come in pages, none lost or twice.
	c.f.transcript["claude-out"] = ""
	var b strings.Builder
	for i := range chatMany + 7 {
		fmt.Fprintf(&b, `{"type":"user","uuid":"n%d","message":{"content":"x"}}`+"\n", i)
	}
	c.f.write("claude-out", b.String())
	first, _ := c.read("")
	rest, _ := c.read("after=" + first.Cursor)
	if len(first.Messages) != chatMany || !first.More || len(rest.Messages) != 7 || rest.More || rest.Messages[0].ID != fmt.Sprintf("n%d-0", chatMany) {
		t.Errorf("pages of %d (%v) and %d (%v)", len(first.Messages), first.More, len(rest.Messages), rest.More)
	}
}

// The log has who and which session, never what was said. Not parallel: it takes the log.
func TestChatLogsNoText(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	old := chatLog
	chatLog = func(f string, a ...any) { mu.Lock(); defer mu.Unlock(); lines = append(lines, fmt.Sprintf(f, a...)) }
	defer func() { chatLog = old }()
	c := newChatRig(t)
	c.do(outIP, "POST", chats, `{"dir":"`+c.root+`","title":"sesame","text":"sesame"}`)
	c.do(outIP, "POST", chats+"/chat-out/messages", `{"text":"sesame"}`)
	c.do(outIP, "DELETE", chats+"/chat-out", "")
	got := strings.Join(lines, "\n")
	if len(lines) != 3 || strings.Contains(got, "sesame") || strings.Count(got, `"stranger@other.org"`) != 3 || strings.Count(got, "chat-out") != 2 {
		t.Errorf("logged:\n%s", got)
	}
}

func TestADeviceThatChangedHandsAndANameAreNoGroup(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for _, w := range []tailnet.Who{{Login: "eve@example.com", Node: "nPAL", StableID: "nEVE"}, {Login: "eve@example.com", Node: "stranger@other.org", Name: "stranger@other.org", StableID: "nEVE"}, {StableID: "nPAL"}, {Login: "xstranger@other.org"}} {
		if g := c.g.Of(w); len(g) != 0 {
			t.Errorf("%+v is in %+v", w, g)
		}
	}
}
