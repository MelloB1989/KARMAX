package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// soon is how fast a stream must end; it is told, it does not poll.
const soon = 3 * time.Second

// from is h for requests from ip's device.
func from(h http.Handler, ip string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = ip+":40001", "kali.tailnet-example.ts.net:7878"
		h.ServeHTTP(w, r)
	})
}

// rightsFleet is the sight tests' fleet on the tailnet, op's device an admin's and friend's lent agent-09 and agent-10.
func rightsFleet(t *testing.T, f *sightFake) (*devices, http.Handler) {
	t.Helper()
	d := &devices{db: openLedger(t, filepath.Join(t.TempDir(), "fleet.db"))}
	d.tag(t, opIP, fleetapi.RoleAdmin)
	d.tag(t, friendIP, fleetapi.RoleGuest, "agent-09", "agent-10")
	d.tag(t, ramIP, fleetapi.RoleGuest, "agent-09")
	return d, Tailnet(sightAPI(f), tailnetWho, d, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
}

// changes are what takes friend's rights to agent-10 away, and what the stream then says.
var changes = []struct {
	name, says string
	make       func(t *testing.T, d *devices)
}{
	{"unlend", errUnlent.Error(), func(t *testing.T, d *devices) { d.tag(t, friendIP, fleetapi.RoleGuest, "agent-09") }},
	{"revoke", "access to the fleet was taken away", func(t *testing.T, d *devices) { d.tag(t, friendIP, "") }},
	{"role", "role is now admin, not guest", func(t *testing.T, d *devices) { d.tag(t, friendIP, fleetapi.RoleAdmin) }},
}

func TestAnOpenTerminalEndsWithItsRights(t *testing.T) {
	// Not parallel: sets termFake, which every fake fleet shares.
	fakeDocker(t)
	for _, c := range changes {
		f := newSightFake()
		f.move("agent-10", "T-friend")
		d, h := rightsFleet(t, f)
		friend, op := httptest.NewServer(from(h, friendIP)), httptest.NewServer(from(h, opIP))
		defer friend.Close()
		defer op.Close()
		s, _, err := dialTerm(t, friend, "/v1/term/agent-10?mode=type", "")
		if err != nil {
			t.Fatal(err)
		}
		o, _, err := dialTerm(t, op, "/v1/term/agent-10?mode=watch", "")
		if err != nil {
			t.Fatal(err)
		}
		s.until("hello", frameOf(fleetapi.FrameHello))
		o.until("hello", frameOf(fleetapi.FrameHello))

		// Somebody else's change, and the loan of one agent more, end nothing.
		d.tag(t, ramIP, "")
		d.tag(t, friendIP, fleetapi.RoleGuest, "agent-10", "agent-09", "agent-11")
		time.Sleep(100 * time.Millisecond)
		if frameOf(fleetapi.FrameError)("", s.frames()) {
			t.Fatalf("%s: ended by another change: %+v", c.name, s.frames())
		}

		at := time.Now()
		c.make(t, d)
		s.until("the end", func(_ string, fr []fleetapi.TermFrame) bool {
			for _, x := range fr {
				if x.Type == fleetapi.FrameError && strings.Contains(x.Error, c.says) {
					return true
				}
			}
			return false
		})
		select {
		case <-waitClosed(s):
		case <-time.After(soon):
			t.Errorf("%s: the terminal is still open", c.name)
		}
		if took := time.Since(at); took > soon {
			t.Errorf("%s: it took %v", c.name, took)
		}
		o.send([]byte("x"))
		if frameOf(fleetapi.FrameError)("", o.frames()) {
			t.Errorf("%s: the operator's ended too: %+v", c.name, o.frames())
		}
		o.c.CloseNow()
	}
}

// A copy of an agent's files, a command in it and a watch end too, each with a plain message.
func TestOpenRequestsEndWithTheirRights(t *testing.T) {
	t.Parallel()
	for _, c := range changes {
		for _, q := range []struct{ method, path string }{
			{"GET", "/v1/agents/agent-10/files?path=/work/long"}, {"PUT", "/v1/agents/agent-10/files?path=/work/long"},
			{"POST", "/v1/agents/agent-10/rsh?arg=/work/long"}, {"GET", "/v1/watch?since=1"},
		} {
			if c.name == "unlend" && q.path == "/v1/watch?since=1" {
				continue // it goes on, for what is still lent
			}
			f := newSightFake()
			f.move("agent-10", "T-friend")
			d, h := rightsFleet(t, f)
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- tdo(t, h, q.method, q.path, friendIP, "", "") }()
			opened := make(chan *httptest.ResponseRecorder, 1)
			go func() { opened <- tdo(t, h, "GET", "/v1/watch?since=1", opIP, "", "") }()
			select {
			case rec := <-done:
				t.Errorf("%s %s did not stay open: %d %s", q.method, q.path, rec.Code, rec.Body)
				continue
			case <-time.After(200 * time.Millisecond):
			}
			c.make(t, d)
			select {
			case rec := <-done:
				if !strings.Contains(rec.Header().Get("X-Fleet-Error")+rec.Body.String(), c.says) {
					t.Errorf("%s: %s %s ended with %d %q %s", c.name, q.method, q.path, rec.Code, rec.Header().Get("X-Fleet-Error"), rec.Body)
				}
			case <-time.After(soon):
				t.Errorf("%s: %s %s goes on", c.name, q.method, q.path)
			}
			select {
			case rec := <-opened:
				t.Errorf("%s: the operator's watch ended: %d %s", c.name, rec.Code, rec.Body)
			default:
			}
		}
	}
}

// What an open watch then answers is cut to what is still lent.
func TestAnOpenWatchFollowsWhatIsLent(t *testing.T) {
	t.Parallel()
	d, _ := rightsFleet(t, newSightFake())
	next := d.RightsChanged()
	who := func() (*Caller, error) {
		x, err := d.ResolveDevice(tailnetWho[friendIP], time.Now())
		return &Caller{Role: string(x.Role), Lent: x.Agents}, err
	}
	c, _ := who()
	r := httptest.NewRequest("GET", "/v1/watch", nil)
	ctx := context.WithValue(r.Context(), scopeKey{}, guest)
	st := newStanding(c, next, d.RightsChanged, who)
	r = r.WithContext(context.WithValue(ctx, standingKey{}, st))
	if !mayUseAgent(r, "agent-10") {
		t.Fatal("agent-10 is not lent")
	}
	d.tag(t, friendIP, fleetapi.RoleGuest, "agent-09")
	if err := st.check(); err != nil {
		t.Fatal(err)
	}
	if mayUseAgent(r, "agent-10") || !mayUseAgent(r, "agent-09") {
		t.Errorf("lent now: %v", callerOf(r).Lent)
	}
}

// A lead's open watch ends when its project is closed or its token taken away; another lead's and the operator's stay.
func TestALeadsOpenWatchEndsWithItsToken(t *testing.T) {
	t.Parallel()
	var m moved // its lock guards tokens too
	tokens := map[string]string{"shop-token": "shop", "web-token": "web"}
	h := Handler(newSightFake(), Tokens{Full: "full", RightsChanged: m.wait, Leads: func(tok string) (string, bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		p, ok := tokens[tok]
		return p, ok
	}}, nil)
	open := map[string]chan *httptest.ResponseRecorder{}
	for _, tok := range []string{"shop-token", "web-token", "full"} {
		done := make(chan *httptest.ResponseRecorder, 1)
		open[tok] = done
		go func() { done <- do(t, h, "GET", "/v1/watch?since=1", tok, "") }()
	}
	time.Sleep(200 * time.Millisecond)
	m.mu.Lock()
	delete(tokens, "shop-token")
	m.mu.Unlock()
	m.fire()
	select {
	case rec := <-open["shop-token"]:
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "no longer good") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	case <-time.After(soon):
		t.Error("the lead's watch goes on")
	}
	for _, tok := range []string{"web-token", "full"} {
		select {
		case rec := <-open[tok]:
			t.Errorf("%s ended too: %d %s", tok, rec.Code, rec.Body)
		default:
		}
	}
}

// A token taken away between the two looks at it is refused: never the full scope without its project.
func TestALeadsTokenTakenAwayAtTheDoor(t *testing.T) {
	t.Parallel()
	looks := 0
	h := Handler(newSightFake(), Tokens{Full: "full", Leads: func(string) (string, bool) { looks++; return "shop", looks == 1 }}, nil)
	if rec := do(t, h, "GET", "/v1/status", "lead-token", ""); rec.Code != 401 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

// A download of fleetd's machine's files is cut when the admin device's tag goes, on the tailnet and on the LAN, whose token goes with it.
func TestAHostFilesDownloadEndsWithTheTag(t *testing.T) {
	t.Parallel()
	home, api, _, lan, ops := hostSetup(t)
	big := filepath.Join(home, "code", "big")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, 1<<30); err != nil { // sparse
		t.Fatal(err)
	}
	for _, way := range []string{"tailnet", "lan"} {
		d := tagDevices(t)
		tn := Tailnet(api, tailnetWho, d, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
		srv, token := httptest.NewServer(from(tn, opIP)), ""
		if way == "lan" {
			_, body, _ := strings.Cut(tdo(t, tn, "GET", fleetapi.PathFilesLAN, opIP, "", "").Body.String(), `"token":"`)
			token, _, _ = strings.Cut(body, `"`)
			srv.Close()
			srv = httptest.NewServer(lan.Handler(ops))
		}
		get := func() *http.Response {
			req, _ := http.NewRequest("GET", srv.URL+fleetapi.PathFilesRead+"?path="+big, nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		resp := get()
		if _, err := io.ReadFull(resp.Body, make([]byte, 1<<20)); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %d %v", way, resp.StatusCode, err)
		}
		d.tag(t, opIP, "")
		time.Sleep(100 * time.Millisecond)
		n, err := io.Copy(io.Discard, resp.Body)
		if err == nil || n > 64<<20 {
			t.Errorf("%s: %d MB more came, %v", way, n>>20, err)
		}
		resp.Body.Close()
		if resp := get(); resp.StatusCode != map[string]int{"tailnet": 403, "lan": 401}[way] { // the LAN's at its door
			t.Errorf("%s: asked again: %d", way, resp.StatusCode)
		}
		srv.CloseClientConnections()
		srv.Close()
	}
}

// Rights that cannot be read end nothing at once: they are read again until
// they can be. A guest's stream, or a lead's, ends after a while; an admin's stays, but not past a real no.
func TestUnreadableRightsAreReadAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		c     *Caller
		stays bool
	}{{"guest", &Caller{Role: "guest"}, false}, {"lead", nil, false}, {"admin", &Caller{Role: "admin"}, true}} {
		var m moved
		var says atomic.Value
		answer := func(err error) { says.Store([]error{err}) }
		locked := unreadable{errors.New("database is locked")}
		answer(nil)
		st := newStanding(c.c, m.wait(), m.wait, func() (*Caller, error) { return c.c, says.Load().([]error)[0] })
		st.readFor, st.readEvery = 400*time.Millisecond, 10*time.Millisecond
		ctx, cancel := st.follow(context.Background())
		defer cancel()

		answer(locked)
		m.fire()
		time.Sleep(100 * time.Millisecond)
		if ctx.Err() != nil || st.check() != nil || !isUnreadable(st.read()) {
			t.Errorf("%s: a failed read ended it: %v, new ones: %v", c.name, context.Cause(ctx), st.read())
		}
		answer(nil)
		time.Sleep(500 * time.Millisecond) // longer than readFor since the first failure
		answer(locked)
		m.fire()
		time.Sleep(100 * time.Millisecond)
		if ctx.Err() != nil {
			t.Errorf("%s: the earlier failure still counts", c.name)
		}
		time.Sleep(600 * time.Millisecond)
		if (ctx.Err() == nil) != c.stays {
			t.Errorf("%s: unreadable for long: %v", c.name, context.Cause(ctx))
		}
		answer(errors.New("taken away"))
		select {
		case <-ctx.Done():
			if ended(ctx) == nil {
				t.Errorf("%s: ended with %v", c.name, context.Cause(ctx))
			}
		case <-time.After(soon):
			t.Errorf("%s: a real no did not end it", c.name)
		}
	}
}

// An open watch outlives a locked access list, and ends at the no that is read after it.
func TestAnOpenWatchOutlivesALockedAccessList(t *testing.T) {
	t.Parallel()
	d, h := rightsFleet(t, newSightFake())
	open := map[string]chan *httptest.ResponseRecorder{opIP: make(chan *httptest.ResponseRecorder, 1), friendIP: make(chan *httptest.ResponseRecorder, 1)}
	for ip, done := range open {
		go func() { done <- tdo(t, h, "GET", "/v1/watch?since=1", ip, "", "") }()
	}
	time.Sleep(200 * time.Millisecond)
	d.broken.Store(true)
	d.tag(t, friendIP, "")
	time.Sleep(300 * time.Millisecond)
	for ip, done := range open {
		if len(done) != 0 {
			t.Errorf("%s: ended by a locked list: %s", ip, (<-done).Body)
		}
	}
	d.broken.Store(false)
	select {
	case rec := <-open[friendIP]:
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "taken away") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	case <-time.After(soon):
		t.Error("the revoked device's watch goes on")
	}
	if len(open[opIP]) != 0 {
		t.Errorf("the operator's ended: %s", (<-open[opIP]).Body)
	}
}

// What a run asks as it is placed: the lent agents of that moment, or a refusal.
func TestARunsRightsAreReadAgainWhenPlaced(t *testing.T) {
	t.Parallel()
	f := &fake{}
	d := &devices{db: openLedger(t, filepath.Join(t.TempDir(), "fleet.db"))}
	d.tag(t, opIP, fleetapi.RoleAdmin)
	d.tag(t, friendIP, fleetapi.RoleGuest, "agent-09", "agent-10")
	h := Tailnet(Handler(f, Tokens{Full: "full"}, nil), tailnetWho, d, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	for _, q := range []struct{ ip, body string }{{friendIP, `{"brief":"x"}`}, {friendIP, `{"brief":"x","agent":"agent-10"}`}, {opIP, `{"brief":"x"}`}} {
		if rec := tdo(t, h, "POST", "/v1/run", q.ip, "", q.body); rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	any, named, op := f.runs[0].Still, f.runs[1].Still, f.runs[2].Still
	if got, err := any(); err != nil || len(got) != 2 {
		t.Errorf("unchanged: %v %v", got, err)
	}
	d.broken.Store(true)
	d.tag(t, friendIP, fleetapi.RoleGuest, "agent-09")
	if _, err := any(); !errors.Is(err, daemon.ErrConflict) {
		t.Errorf("unreadable: %v, want one a queued run waits on", err)
	}
	if got, err := op(); got != nil || err != nil {
		t.Errorf("unreadable, the operator's: %v %v", got, err)
	}
	d.broken.Store(false)
	if got, err := any(); err != nil || len(got) != 1 || got[0] != "agent-09" {
		t.Errorf("one unlent: %v %v", got, err)
	}
	if _, err := named(); !errors.As(err, new(forbidden)) {
		t.Errorf("the named one unlent: %v", err)
	}
	d.tag(t, friendIP, "")
	if _, err := any(); !errors.As(err, new(forbidden)) {
		t.Errorf("revoked: %v", err)
	}
	if got, err := op(); got != nil || err != nil {
		t.Errorf("the operator's: %v %v", got, err)
	}
}

// approvalFake has an approval nobody decides.
type approvalFake struct{ *fake }

func (approvalFake) AwaitApproval(ctx context.Context, _ daemon.Requester, _ int64) (daemon.CallReply, error) {
	<-ctx.Done()
	return daemon.CallReply{}, ctx.Err()
}

// A wait for an approval ends with its device's rights.
func TestAWaitForAnApprovalEndsWithItsRights(t *testing.T) {
	t.Parallel()
	d := tagDevices(t)
	h := Tailnet(Handler(approvalFake{&fake{}}, Tokens{Full: "full"}, nil), tailnetWho, d, &config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- tdo(t, h, "GET", "/v1/approvals/7?wait=20s", opIP, "", "") }()
	time.Sleep(200 * time.Millisecond)
	if len(done) != 0 {
		t.Fatalf("it did not stay open: %s", (<-done).Body)
	}
	d.tag(t, opIP, "")
	select {
	case rec := <-done:
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), "taken away") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	case <-time.After(soon):
		t.Error("the wait goes on")
	}
}

// With the access list unreadable the LAN takes nothing new, as the tailnet does.
func TestTheLANIsShutWhileTheAccessListIsUnreadable(t *testing.T) {
	t.Parallel()
	_, api, _, lan, ops := hostSetup(t)
	d := tagDevices(t)
	tn := Tailnet(api, tailnetWho, d, &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	_, body, _ := strings.Cut(tdo(t, tn, "GET", fleetapi.PathFilesLAN, opIP, "", "").Body.String(), `"token":"`)
	token, _, _ := strings.Cut(body, `"`)
	for _, c := range []struct {
		broken bool
		want   int
	}{{false, 200}, {true, 503}, {false, 200}} {
		d.broken.Store(c.broken)
		d.moved.fire()
		if rec := do(t, lan.Handler(ops), "GET", fleetapi.PathFilesRead+"?path=~/code/notes.txt", token, ""); rec.Code != c.want {
			t.Errorf("unreadable %v: %d %s", c.broken, rec.Code, rec.Body)
		}
	}
}
