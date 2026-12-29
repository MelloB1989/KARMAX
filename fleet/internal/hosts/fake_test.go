package hosts

import (
	"cmp"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	netA = "example-a.ts.net"
	netB = "example-b.ts.net"
)

// No test asks the real tailscaled, runs the real tailscale or reads this machine's own files.
func TestMain(m *testing.M) {
	if os.Getenv("HOSTS_TEST_OPEN") != "" { // a helper process, in what its parent made
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "hosts-tests")
	if err != nil {
		panic(err)
	}
	for k, v := range map[string]string{"FLEETCTL_TAILSCALED": "off", "FLEETCTL_TAILSCALE_CLI": "off", "HOME": dir, "XDG_CONFIG_HOME": dir,
		"FLEET_CONFIG": filepath.Join(dir, "none.yaml"), "FLEETCTL_SERVER_FILE": filepath.Join(dir, "none", "server")} {
		os.Setenv(k, v)
	}
	for _, k := range []string{"FLEETD_URL", "FLEET_TOKEN", OperatorTokenEnv, OperatorTokenTailnetEnv} {
		os.Unsetenv(k)
	}
	seenFor = 10 * time.Millisecond
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// device is a machine on a made-up tailnet; id is Tailscale's own name for it.
type device struct {
	id, name, ip string
	owner        int // 0: this machine's owner
	offline      bool
	host, dns    string // its own name for itself, and Tailscale's full one; from name when empty
}

// fakeTailscale is a LocalAPI whose tailnet and devices the test changes.
type fakeTailscale struct {
	mu    sync.Mutex
	on    string
	nets  map[string][]device
	ip    string // this machine's address, 100.64.9.9 when empty
	self  string // this machine's own name for itself, "laptop" when empty
	asked int
}

func newTailscale(t *testing.T, on string, nets map[string][]device) *fakeTailscale {
	t.Helper()
	f := &fakeTailscale{on: on, nets: nets}
	dir, err := os.MkdirTemp("/tmp", "ts") // t.TempDir is too long for a socket on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "ts.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: f}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Setenv("FLEETCTL_TAILSCALED", sock)
	return f
}

func (f *fakeTailscale) set(on string, devices ...device) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.on = on
	if devices != nil {
		f.nets[on] = devices
	}
}

func (f *fakeTailscale) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	on, devices := f.on, slices.Clone(f.nets[f.on])
	f.asked++
	f.mu.Unlock()
	type peer struct {
		ID, HostName, DNSName string
		TailscaleIPs          []string
		Online                bool
		UserID                int
	}
	st := map[string]any{"BackendState": "Running", "CurrentTailnet": map[string]string{"Name": on, "MagicDNSSuffix": on},
		"Self": peer{ID: "self", HostName: cmp.Or(f.self, "laptop"), DNSName: "laptop." + on + ".", TailscaleIPs: []string{cmp.Or(f.ip, "100.64.9.9")}, Online: true, UserID: 1},
		"User": map[string]any{"1": map[string]string{"LoginName": "ada@example.com"}, "2": map[string]string{"LoginName": "grace@example.com"}}}
	if r.URL.Query().Get("peers") != "false" {
		m := map[string]peer{}
		for _, d := range devices {
			m["nodekey:"+d.id] = peer{ID: d.id, HostName: cmp.Or(d.host, d.name), DNSName: cmp.Or(d.dns, d.name+"."+on) + ".", TailscaleIPs: []string{d.ip}, Online: !d.offline, UserID: 1 + d.owner}
		}
		st["Peer"] = m
	}
	_ = json.NewEncoder(w).Encode(st)
}

// box is a made-up host that records what every request carried.
type box struct {
	*httptest.Server
	mu    sync.Mutex
	heads []http.Header
	paths []string
}

func newBox(t *testing.T, h http.HandlerFunc) *box {
	t.Helper()
	b := &box{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.heads, b.paths = append(b.heads, r.Header.Clone()), append(b.paths, r.URL.Path)
		b.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *box) requests() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.heads)
}

// tokens are the Authorization values seen, each once.
func (b *box) tokens() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, h := range b.heads {
		if a := h.Get("Authorization"); !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// saw: s was in any header of any request.
func (b *box) saw(s string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.heads {
		for _, vs := range h {
			if strings.Contains(strings.Join(vs, " "), s) {
				return true
			}
		}
	}
	return false
}
