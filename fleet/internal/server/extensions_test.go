package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func init() {
	ext.Register(ext.Extension{Name: "releases", About: "what is shipped", Screen: "Releases",
		APIs: []ext.API{
			{Name: "releases.view", About: "see releases", Routes: []string{"GET board", "GET items/{id}"}},
			{Name: "releases.edit", About: "note one", Routes: []string{"GET board", "POST items/{id}"}},
		},
		Start: func(_ context.Context, h ext.Host) (map[string]http.Handler, error) {
			say := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if d, err := time.ParseDuration(r.URL.Query().Get("wait")); err == nil {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(d):
					}
				}
				fmt.Fprintf(w, "%+v id=%s", h.Who(r), r.PathValue("id"))
			})
			return map[string]http.Handler{"GET board": say, "GET items/{id}": say, "POST items/{id}": say}, nil
		}})
}

// ofAnExtension says a route is that example's, not one of fleetd's own.
func ofAnExtension(route string) bool { return strings.Contains(route, " "+ext.Prefix) }

const releaseGroups = `groups:
  crew:
    logins: [ada@example.com]
    allow: [{api: releases.view}]
  staff:
    domain: example.org
    allow: [{api: tasks.view}]
extensions:
  releases: {}
`

func extensionRig(t *testing.T, yaml string) *memberRig {
	t.Helper()
	m := newMemberRig(t, yaml)
	conf, err := custom.Load(m.file)
	if err != nil {
		t.Fatal(err)
	}
	api, drain := DrainingHandler(WithExtensions(WithAccess(m.f, m.g), exthost.Start(t.Context(), conf, nil, t.TempDir(), t.Logf)), Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	t.Cleanup(drain)
	m.api = api
	m.h = rigListener(m)
	for range 200 {
		if m.do(opIP, "GET", "/v1/x/releases/board", "").Code != http.StatusServiceUnavailable {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return m
}

func TestAnExtensionIsClosedUnlessGiven(t *testing.T) {
	t.Parallel()
	m := extensionRig(t, releaseGroups)
	const board = "GET /v1/x/releases/board"
	m.codes(opIP, map[string]int{board: 200, "GET /v1/x/releases/items/7": 200, "POST /v1/x/releases/items/7": 200, "GET /v1/x/releases/none": 404, "GET /v1/x/other/board": 404})
	m.codes(adaIP, map[string]int{board: 200, "GET /v1/x/releases/items/7": 200, "POST /v1/x/releases/items/7": 403, "GET /v1/tasks": 403, "GET /v1/x/releases/none": 403})
	m.codes(bobIP, map[string]int{board: 403, "GET /v1/tasks": 200})
	m.codes(eveIP, map[string]int{board: 403, "GET /v1/x": 403})
	m.codes(ramIP, map[string]int{board: 403})
	for tok, code := range map[string]int{"full": 200, "relay": 403, "console": 403, "": 401} {
		if rec := do(t, m.api, "GET", "/v1/x/releases/board", tok, ""); rec.Code != code {
			t.Errorf("token %q: %d %s", tok, rec.Code, rec.Body)
		}
	}
	const all = `{"extensions":[{"name":"releases","about":"what is shipped","screen":"Releases","apis":["releases.view","releases.edit"]}]}`
	const none = `{"extensions":[]}`
	for ip, want := range map[string]string{opIP: all, adaIP: strings.Replace(all, `,"releases.edit"`, "", 1), bobIP: none, ramIP: none} {
		if got := strings.TrimSpace(m.do(ip, "GET", "/v1/x", "").Body.String()); got != want {
			t.Errorf("GET /v1/x from %s: %s", ip, got)
		}
	}
	if b := m.do(adaIP, "GET", "/v1/x/releases/items/7", "").Body.String(); !strings.Contains(b, "Login:ada@example.com") || !strings.Contains(b, "Admin:false Groups:[crew]") || !strings.HasSuffix(b, "id=7") {
		t.Errorf("who: %s", b)
	}
	if b := m.do(opIP, "GET", "/v1/access/explain?login=ada@example.com&api=releases.view", "").Body.String(); !strings.Contains(b, `"crew"`) {
		t.Errorf("explain: %s", b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var used []string
	for _, u := range m.f.uses {
		used = append(used, fmt.Sprintf("%s %s %d", u.Login, u.API, u.Code))
	}
	if s := strings.Join(used, "\n"); !strings.Contains(s, "ada@example.com releases.view 200") || !strings.Contains(s, "bob@example.org releases.view or releases.edit 403") {
		t.Errorf("the log: %s", s)
	}
}

func TestAnExtensionThatIsOffIsNotThere(t *testing.T) {
	t.Parallel()
	m := extensionRig(t, strings.Replace(releaseGroups, "  releases: {}\n", "", 1))
	m.codes(opIP, map[string]int{"GET /v1/x/releases/board": 404})
	m.codes(adaIP, map[string]int{"GET /v1/x/releases/board": 404})
	if b := m.do(opIP, "GET", "/v1/x", "").Body.String(); strings.TrimSpace(b) != `{"extensions":[]}` {
		t.Errorf("GET /v1/x: %s", b)
	}
}

// One person's open requests have a bound, and take nothing from the others.
func TestOnePersonDoesNotTakeEveryPlace(t *testing.T) {
	t.Parallel()
	m := extensionRig(t, strings.Replace(releaseGroups, "logins: [ada@example.com]", "logins: [ada@example.com, bob@example.org]", 1))
	const open = fleetapi.ChatMaxHeld + 3
	codes := make(chan int, open)
	for range open {
		go func() { codes <- m.do(adaIP, "GET", "/v1/x/releases/board?wait=2s", "").Code }()
	}
	for range open - fleetapi.ChatMaxHeld { // those over it are answered at once
		select {
		case code := <-codes:
			if code != http.StatusTooManyRequests {
				t.Errorf("one too many: %d", code)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("nobody is refused")
		}
	}
	m.codes(bobIP, map[string]int{"GET /v1/x/releases/board": 200})
}

// A long poll ends when its caller's right is taken.
func TestAnExtensionsLongPollEndsWithTheRight(t *testing.T) {
	t.Parallel()
	m := extensionRig(t, releaseGroups)
	got := make(chan int, 1)
	go func() { got <- m.do(adaIP, "GET", "/v1/x/releases/board?wait=20s", "").Code }()
	time.Sleep(100 * time.Millisecond)
	m.write(strings.Replace(releaseGroups, "ada@", "bea@", 1))
	stop, tick := time.After(15*time.Second), time.NewTicker(50*time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case code := <-got:
			if code != 403 {
				t.Errorf("it ended with %d", code)
			}
			return
		case <-tick.C:
			m.g.Of(tailnetWho[opIP]) // what Groups.Run does each second
		case <-stop:
			t.Fatal("it goes on without the right")
		}
	}
}

// access check tells of a mistake in an extension's settings, and the groups keep their rights with it.
func TestABrokenExtensionCostsNoGroupItsRights(t *testing.T) {
	t.Parallel()
	text := strings.Replace(releaseGroups, "releases: {}", "releases: {colour: red}", 1)
	m := extensionRig(t, text)
	m.codes(bobIP, map[string]int{"GET /v1/tasks": 200})
	if _, err := m.g.check(text); err == nil || !strings.Contains(err.Error(), "line 9: field colour not found") {
		t.Errorf("check: %v", err)
	}
	m.codes(opIP, map[string]int{"GET /v1/x/releases/board": 503})
}
