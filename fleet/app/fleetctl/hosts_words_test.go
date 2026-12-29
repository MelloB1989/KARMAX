package fleetctl

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// madeUpHost is a host with one session docs; it keeps what it is asked.
type madeUpHost struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newMadeUpHost(t *testing.T) *madeUpHost {
	h := &madeUpHost{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.asked = append(h.asked, strings.TrimSpace(r.Method+" "+r.URL.String()+" "+string(b)))
		h.mu.Unlock()
		switch {
		case r.URL.Path == "/healthz":
			io.WriteString(w, `{"ok":true,"kind":"desk"}`)
		case r.URL.Path == "/v1/whoami":
			io.WriteString(w, `{"scope":"full"}`)
		case r.URL.Path == "/v1":
			io.WriteString(w, `{"routes":[{"route":"GET /v1/desk"}]}`)
		case r.URL.Path == fleetapi.PathDesk && r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(fleetapi.DeskList{Host: "made-up", Version: "1", Sessions: []fleetapi.DeskSession{
				{Name: "docs", Dir: "/home/op/docs", Command: "claude", Running: true, Status: fleetapi.StatusIdle, Text: "its screen\n"}}})
		case r.Method == http.MethodPost || r.Method == http.MethodDelete:
			io.WriteString(w, `{"ok":true}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":"no such route"}`)
		}
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *madeUpHost) took() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.asked
	h.asked = nil
	return out
}

// saved is a home of the test's own with these hosts saved, as box-a, box-b….
func saved(t *testing.T, hs ...*madeUpHost) {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "FLEETCTL_SERVER_FILE": filepath.Join(home, "cfg", "server"),
		"FLEETCTL_TAILSCALED": "off", "FLEETCTL_TAILSCALE_CLI": "off", "FLEET_CONFIG": filepath.Join(home, "none.yaml"),
		"FLEET_SESSION": "", "FLEET_NAME": "", "FLEET_AGENT": "", "CLAUDE_CODE_SESSION_ID": ""} {
		t.Setenv(k, v)
	}
	for _, k := range []string{"FLEETD_URL", "FLEET_TOKEN", "FLEET_TOKEN_FILE", "FLEET_AGENT_KEY", "FLEET_SANDBOX_KEY"} {
		if v, ok := os.LookupEnv(k); ok {
			os.Unsetenv(k)
			t.Cleanup(func() { os.Setenv(k, v) })
		}
	}
	tok := filepath.Join(home, ".config", "fleetdesk", "host", "owner.token")
	if err := os.MkdirAll(filepath.Dir(tok), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tok, []byte("made-up-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, h := range hs {
		if err := hosts.Cmd(context.Background(), []string{"add", strings.TrimPrefix(h.URL, "http://"), "--name", fmt.Sprintf("box-%c", 'a'+i)}, io.Discard); err != nil {
			t.Fatal(err)
		}
		h.took()
	}
	b, err := hosts.Open("")
	if err == nil {
		err = b.Use(context.Background(), b.List()[0].ID)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func stdoutOf(t *testing.T, f func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	err = f()
	os.Stdout = old
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b), err
}

// With one host saved the words that were there ask what they always asked,
// and say what they always said.
func TestSessionsWithOneHostAreAsBefore(t *testing.T) {
	a := newMadeUpHost(t)
	saved(t, a)
	for _, k := range []struct {
		args  []string
		out   string
		asked []string
	}{
		{nil, "On made-up. `fleetctl sessions peek", []string{"GET /v1/desk", "GET /v1/projects"}},
		{[]string{"ls"}, "On made-up. `fleetctl sessions peek", []string{"GET /v1/desk", "GET /v1/projects"}},
		{[]string{"--json"}, `{"host":"made-up"`, []string{"GET /v1/desk", "GET /v1/projects"}},
		{[]string{"peek", "docs"}, "its screen\n", []string{"GET /v1/desk?lines=40"}},
		{[]string{"tell", "docs", "hello"}, "told docs; it answers operator with", []string{`POST /v1/desk/docs/tell {"from":"operator","text":"hello"}`}},
	} {
		out, err := stdoutOf(t, func() error { return sessionsCmd(k.args) })
		if err != nil || !strings.Contains(out, k.out) {
			t.Errorf("%v: %v %q", k.args, err, out)
		}
		if got := a.took(); !slices.Equal(got, k.asked) {
			t.Errorf("%v asked %q, want %q", k.args, got, k.asked)
		}
	}
}

func TestSessionsOverSeveralHosts(t *testing.T) {
	a, b := newMadeUpHost(t), newMadeUpHost(t)
	saved(t, a, b)
	out, err := stdoutOf(t, func() error { return sessionsCmd([]string{"ls"}) })
	if err != nil || !strings.Contains(out, "box-a/docs") || !strings.Contains(out, "box-b/docs") {
		t.Errorf("%v %s", err, out)
	}
	for _, args := range [][]string{{"peek", "docs"}, {"tell", "docs", "hello"}, {"stop", "docs"}, {"archive", "docs"}, {"attach", "docs"}} {
		if _, err := stdoutOf(t, func() error { return sessionsCmd(args) }); err == nil || !strings.Contains(err.Error(), "box-a/docs or box-b/docs") {
			t.Errorf("%v: %v", args, err)
		}
	}
	a.took()
	b.took()
	if out, err := stdoutOf(t, func() error { return sessionsCmd([]string{"tell", "box-b/docs", "hello"}) }); err != nil || !strings.Contains(out, "told box-b/docs") {
		t.Errorf("%v %s", err, out)
	}
	if got := a.took(); len(got) != 0 {
		t.Errorf("box-a was asked %q", got)
	}
	if got := b.took(); !slices.Contains(got, `POST /v1/desk/docs/tell {"from":"operator","text":"hello"}`) {
		t.Errorf("box-b was asked %q", got)
	}
	t.Setenv("FLEETD_URL", a.URL) // it says which fleetd: the saved hosts do not count
	t.Setenv("FLEET_TOKEN", "made-up")
	if out, err := stdoutOf(t, func() error { return sessionsCmd([]string{"peek", "docs"}) }); err != nil || out != "its screen\n" {
		t.Errorf("%v %q", err, out)
	}
}

func TestTheTUIGetsHostsOnlyWhereThereAreSeveral(t *testing.T) {
	a, b := newMadeUpHost(t), newMadeUpHost(t)
	for n, hs := range map[int][]*madeUpHost{1: {a}, 2: {a, b}} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			saved(t, hs...)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var opts tui.Options
			if err := tuiLive(ctx, &opts); err != nil {
				t.Fatal(err)
			}
			if (opts.Hosts != nil) != (n > 1) || opts.Client == nil || opts.Ext == nil {
				t.Fatalf("%d hosts: %+v", n, opts.Hosts)
			}
			if n == 1 {
				return
			}
			var id string
			for _, h := range opts.Hosts.List() {
				if h.Name == "box-b" {
					id = h.ID
				}
			}
			if err := opts.Hosts.Use(ctx, id); err != nil {
				t.Fatal(err)
			}
			a.took()
			b.took()
			if err := opts.Attach("agent-01", fleetapi.TermType).Run(); err == nil {
				t.Error("a made-up host gave a terminal")
			}
			term := func(s string) bool { return strings.Contains(s, fleetapi.PathTerm+"agent-01") }
			if !slices.ContainsFunc(a.took(), term) || slices.ContainsFunc(b.took(), term) {
				t.Error("box-b is asked for, box-a is on the screen: its terminal was not asked of box-a alone")
			}
			opts.Hosts.Shown(id)
			if got := opts.Ext.Install(); got != "" { // reached over loopback
				t.Errorf("install from %s", got)
			}
			a.took()
			b.took()
			_, _ = opts.Ext.Extensions(ctx)
			if got := b.took(); !slices.ContainsFunc(got, func(s string) bool { return strings.HasSuffix(s, " "+fleetapi.PathExtensions) }) {
				t.Errorf("the extensions of box-b were not asked of it: %q", got)
			}
			if got := a.took(); slices.ContainsFunc(got, func(s string) bool { return strings.HasSuffix(s, " "+fleetapi.PathExtensions) }) {
				t.Errorf("box-a was asked %q", got)
			}
		})
	}
}
