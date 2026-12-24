package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/access"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// fakeWho is tailscaled: an address's owner, by IP.
type fakeWho map[string]tailnet.Who

func (w fakeWho) WhoIs(_ context.Context, addr string) (tailnet.Who, error) {
	ip, _, _ := net.SplitHostPort(addr)
	if ip == "100.99.99.99" {
		return tailnet.Who{}, errors.New("dial unix tailscaled.sock: connection refused")
	}
	if who, ok := w[ip]; ok {
		return who, nil
	}
	return tailnet.Who{}, fmt.Errorf("%s: %w", ip, tailnet.ErrNotPeer)
}

const (
	ramIP     = "100.64.0.2" // a guest device, lent agent-03
	opIP      = "100.64.0.3" // an admin device
	outIP     = "100.64.0.4" // on the tailnet, not tagged
	taggedIP  = "100.64.0.5" // a subnet router
	strangeIP = "192.0.2.26" // not on the tailnet
	friendIP  = "100.64.0.6" // a guest device, lent agent-09 only
	evilIP    = "100.64.0.7" // named like the admin device, another StableID
)

// devices is the tailnet's tags, kept in a real ledger. broken is a store
// that cannot be read.
type devices struct {
	moved  moved
	db     *ledger.DB
	broken atomic.Bool
}

func (d *devices) ResolveDevice(w tailnet.Who, _ time.Time) (fleetapi.Device, error) {
	if d.broken.Load() {
		return fleetapi.Device{}, errors.New("database is locked")
	}
	return access.Resolve(d.db, w)
}
func (d *devices) RightsChanged() <-chan struct{} { return d.moved.wait() }

// tag is a change of a device's tag, role "" for its end, as ChangeAccess makes it.
func (d *devices) tag(t *testing.T, ip string, role fleetapi.Role, agents ...string) {
	t.Helper()
	w := tailnetWho[ip]
	var err error
	if role == "" {
		err = d.db.Untag(w.StableID)
	} else {
		err = d.db.Tag(fleetapi.Device{StableID: w.StableID, Name: w.Node, Login: w.Login, Role: role, Agents: agents, TaggedAt: time.Now(), TaggedBy: "operator"})
	}
	if err != nil {
		t.Fatal(err)
	}
	d.moved.fire()
}

// moved is a fleet's RightsChanged for tests.
type moved struct {
	mu sync.Mutex
	ch chan struct{}
}

func (m *moved) wait() <-chan struct{} {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ch == nil {
		m.ch = make(chan struct{})
	}
	return m.ch
}

func (m *moved) fire() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ch != nil {
		close(m.ch)
		m.ch = nil
	}
}

func (d *devices) Knocked(w tailnet.Who, now time.Time) error {
	return access.Knocked(d.db, w, now, nil)
}

var tailnetWho = fakeWho{
	ramIP:    {Login: "ram@example.com", Name: "Ram", Node: "ram-laptop.tail1234.ts.net", StableID: "nRAM"},
	opIP:     {Login: "op@example.com", Node: "op-laptop.tail1234.ts.net", StableID: "nOP"},
	outIP:    {Login: "stranger@other.org", Node: "stranger-laptop.tail9abc.ts.net", StableID: "nOUT"},
	taggedIP: {Node: "subnet-router", StableID: "nROUTER"},
	friendIP: {Login: "friend@example.com", Node: "friend-laptop.tail1234.ts.net", StableID: "nFRIEND"},
	evilIP:   {Login: "op@example.com", Node: "op-laptop.tail1234.ts.net", StableID: "nEVIL"},
}

// tagDevices tags the test's devices: op's admin, ram's a guest lent agent-03
// (as if a sandbox), friend's a guest lent agent-09.
func tagDevices(t *testing.T) *devices {
	t.Helper()
	db := openLedger(t, filepath.Join(t.TempDir(), "fleet.db"))
	for ip, d := range map[string]fleetapi.Device{
		opIP:     {Role: fleetapi.RoleAdmin},
		ramIP:    {Role: fleetapi.RoleGuest, Agents: []string{"agent-03"}},
		friendIP: {Role: fleetapi.RoleGuest, Agents: []string{"agent-09"}},
	} {
		w := tailnetWho[ip]
		d.StableID, d.Name, d.Login, d.TaggedAt, d.TaggedBy = w.StableID, w.Node, w.Login, time.Now(), "operator"
		if err := db.Tag(d); err != nil {
			t.Fatal(err)
		}
	}
	return &devices{db: db}
}

func tailnetSetup(t *testing.T) (*fake, http.Handler, *config.Tailnet) {
	f, h, cfg, _ := tailnetDevices(t)
	return f, h, cfg
}

func tailnetDevices(t *testing.T) (*fake, http.Handler, *config.Tailnet, *devices) {
	t.Helper()
	f, api := setup(t)
	cfg := &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()}
	d := tagDevices(t)
	return f, Tailnet(api, tailnetWho, d, cfg), cfg, d
}

// tdo is a request from ip; token, when set, is sent too (and ignored).
func tdo(t *testing.T, h http.Handler, method, path, ip, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = net.JoinHostPort(ip, "40001")
	req.Host = "kali.tailnet-example.ts.net:7878"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTheTailnetKnowsWhoIsCalling(t *testing.T) {
	t.Parallel()
	_, h, _ := tailnetSetup(t)
	for _, c := range []struct {
		ip, scope, name string
	}{
		{ramIP, "guest", "ram@example.com"},
		{opIP, "full", "op@example.com"},
	} {
		rec := tdo(t, h, "GET", "/v1/whoami", c.ip, "", "")
		var got map[string]string
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got["scope"] != c.scope || got["name"] != c.name {
			t.Errorf("%s: %d %s", c.ip, rec.Code, rec.Body)
		}
	}
	for _, c := range []struct {
		ip   string
		code int
		says string
	}{
		{outIP, 403, "this device (stranger-laptop.tail9abc.ts.net, stranger@other.org) may not use this fleet yet"},
		{evilIP, 403, "may not use this fleet yet"},
		{taggedIP, 403, "tagged device"},
		{strangeIP, 403, "not on the tailnet"},
		{"100.99.99.99", 503, "cannot tell who you are"},
	} {
		rec := tdo(t, h, "GET", "/v1/status", c.ip, "full", "")
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.says) {
			t.Errorf("%s: %d %s", c.ip, rec.Code, rec.Body)
		}
	}
	// A token does not lift a guest: the tailnet is who, not what you hold.
	if rec := tdo(t, h, "POST", "/v1/assign", ramIP, "full", `{"agent":"agent-03","task":"T1"}`); rec.Code != 403 {
		t.Errorf("a guest with the full token assigned: %d", rec.Code)
	}
}

// A guest runs as themselves, however the request names its sender, within
// their limit and among their lent agents; an admin device is the operator.
func TestAGuestRunsAsThemselves(t *testing.T) {
	t.Parallel()
	f, h, _ := tailnetSetup(t)
	if rec := tdo(t, h, "POST", "/v1/run", ramIP, "", `{"brief":"fix it","from":"operator"}`); rec.Code != 200 {
		t.Fatalf("run: %d %s", rec.Code, rec.Body)
	}
	if rec := tdo(t, h, "POST", "/v1/run", opIP, "", `{"brief":"fix it","from":"karmax"}`); rec.Code != 200 {
		t.Fatalf("operator run: %d %s", rec.Code, rec.Body)
	}
	want := `run brief="fix it" repo="" agent="" from="ram@example.com" task="" queue=0s limit=2 among=agent-03|` +
		`run brief="fix it" repo="" agent="" from="karmax" task="" queue=0s`
	if got := strings.Join(f.calls, "|"); got != want {
		t.Fatalf("calls = %s", got)
	}
}

func TestAGuestSeesAndActsOnTheirOwnTasksOnly(t *testing.T) {
	t.Parallel()
	f, h, _ := tailnetSetup(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/v1/tasks/T-ram", "", 200},
		{"GET", "/v1/tasks/T1", "", 403},
		{"GET", "/v1/tasks/T-missing", "", 403},
		{"POST", "/v1/tasks/T-ram/followup", `{"from":"operator","text":"add a test"}`, 200},
		{"POST", "/v1/tasks/T1/followup", `{"text":"x"}`, 403},
		{"POST", "/v1/tasks/T-ram/cancel", `{"from":"eve@example.com","reason":"done elsewhere"}`, 200},
		{"POST", "/v1/tasks/T1/cancel", `{}`, 403},
		{"POST", "/v1/done", `{"task":"T-ram","agent":"agent-07","outcome":"merged"}`, 200},
		{"POST", "/v1/done", `{"agent":"agent-03"}`, 400},
		{"POST", "/v1/done", `{"task":"T1"}`, 403},
		{"GET", "/v1/wait?task=T-ram&agent=agent-05", "", 200},
		{"GET", "/v1/wait?agent=agent-03", "", 400},
		{"GET", "/v1/wait?task=T1", "", 403},
		{"GET", "/v1/tasks?open=1", "", 200},
		{"GET", "/v1/peek?agent=agent-03", "", 200},
		{"GET", "/v1/peek?agent=agent-01", "", 403},
		{"GET", "/v1/peek?agent=agent-02", "", 403}, // at work on the operator's task
		{"GET", "/v1/status", "", 200},
		{"GET", "/v1/pick", "", 200},
		{"GET", "/v1/guide", "", 200},
		{"GET", "/v1/quota", "", 200},
		{"GET", "/v1", "", 200},
		// The operator's: inbox, history, typing into sessions, the hosts.
		{"GET", "/v1/inbox", "", 403},
		{"GET", "/v1/history", "", 403},
		{"POST", "/v1/prompt", `{"agent":"agent-03","text":"x"}`, 403},
		{"POST", "/v1/tell", `{"from":"ram@example.com","to":"agent-03","text":"x"}`, 403},
		{"POST", "/v1/assign", `{"agent":"agent-03","task":"T2"}`, 403},
		{"POST", "/v1/rotate", `{"agent":"agent-03"}`, 403},
		{"POST", "/v1/enable", `{"agent":"agent-03"}`, 403},
		{"POST", "/v1/agents/agent-03/model", `{"model":"opus"}`, 403},
		{"GET", "/v1/agents/agent-03/model", ``, 403},
		{"POST", "/v1/run", `{"brief":"x","agent":"agent-02"}`, 403}, // not lent
		{"POST", "/v1/up", ``, 403},
		{"DELETE", "/v1/archives?older=1d", ``, 403},
	} {
		if rec := tdo(t, h, c.method, c.path, ramIP, "", c.body); rec.Code != c.want {
			t.Errorf("%s %s: %d (%s), want %d", c.method, c.path, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
		}
	}
	calls := strings.Join(f.calls, "|")
	for _, want := range []string{
		"followup T-ram ram@example.com add a test",
		"cancel T-ram ram@example.com done elsewhere",
		"done  T-ram merged", // by the task: not an agent the member named
		"wait  T-ram 0",
		`tasks open=true agent="" n=0 by=ram@example.com`,
		"peek agent-03",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("no %q in %s", want, calls)
		}
	}
	for _, never := range []string{"T1", "agent-01", "agent-02", "prompt", "assign"} {
		for _, c := range f.calls {
			if strings.Contains(c, never) && !strings.HasPrefix(c, "tasks") {
				t.Errorf("a refused call reached the fleet: %s", c)
			}
		}
	}
	// An admin device is not held to anyone's tasks.
	if rec := tdo(t, h, "GET", "/v1/tasks/T1", opIP, "", ""); rec.Code != 200 {
		t.Errorf("operator: %d", rec.Code)
	}
}

// People on the list get fleetctl from fleetd itself: an install script
// that points at the address they used, and the builds.
func TestTheTailnetServesFleetctl(t *testing.T) {
	t.Parallel()
	_, h, cfg := tailnetSetup(t)
	rec := tdo(t, h, "GET", "/install.sh", ramIP, "", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "url='http://kali.tailnet-example.ts.net:7878'") {
		t.Fatalf("install.sh: %d %s", rec.Code, rec.Body)
	}
	sh := exec.Command("sh", "-n")
	sh.Stdin = strings.NewReader(rec.Body.String())
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("install.sh does not parse: %v %s", err, out)
	}
	if rec := tdo(t, h, "GET", "/install.ps1", ramIP, "", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "$url = 'http://kali.tailnet-example.ts.net:7878'") {
		t.Fatalf("install.ps1: %d %s", rec.Code, rec.Body)
	}
	// A Host that is not a host name never reaches the script.
	req := httptest.NewRequest("GET", "/install.sh", nil)
	req.RemoteAddr, req.Host = ramIP+":1", "x';rm -rf ~;'"
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "rm -rf") || !strings.Contains(rec.Body.String(), "url='http://100.64.0.1:7878'") {
		t.Fatalf("install.sh for a bad Host: %s", rec.Body)
	}

	if err := os.WriteFile(filepath.Join(cfg.Dist, "fleetctl-darwin-arm64"), []byte("BINARY"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rec := tdo(t, h, "GET", "/dl/fleetctl-darwin-arm64", ramIP, "", ""); rec.Code != 200 || rec.Body.String() != "BINARY" {
		t.Fatalf("download: %d %s", rec.Code, rec.Body)
	}
	if rec := tdo(t, h, "GET", "/dl/fleetctl-linux-amd64", ramIP, "", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "dist.sh") {
		t.Fatalf("missing build: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/dl/fleet.env", "/dl/..%2Ffleet.env", "/dl/fleetctl-darwin-arm64.sh"} {
		if rec := tdo(t, h, "GET", p, ramIP, "", ""); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	// A device not tagged may install fleetctl, to knock with it.
	if rec := tdo(t, h, "GET", "/install.sh", outIP, "", ""); rec.Code != 200 {
		t.Errorf("install.sh for an untagged device: %d", rec.Code)
	}
	if rec := tdo(t, h, "GET", "/install.sh", taggedIP, "", ""); rec.Code != 403 {
		t.Errorf("install.sh for a tagged Tailscale device: %d", rec.Code)
	}
}

// Inside the API, a tailnet caller's role is the scope, whatever token the
// request also carries.
func TestACallerOutranksAToken(t *testing.T) {
	t.Parallel()
	f, api := setup(t)
	req := httptest.NewRequest("POST", "/v1/assign", strings.NewReader(`{"agent":"agent-03","task":"T2"}`))
	req.Header.Set("Authorization", "Bearer full")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, &Caller{Login: "ram@example.com", Role: "guest"}))
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != 403 || len(f.calls) != 0 {
		t.Fatalf("a guest with the full token: %d, calls %v", rec.Code, f.calls)
	}
}

// The install script registers fleetctl's MCP server with Claude Code: once,
// whatever the runs; again when it names another fleetctl; and never another
// server. Without claude it says what to run later. Here curl, fleetctl and
// claude are fakes on PATH, in a home of the test's own.
// fakeCurl is curl for the install scripts: what it downloads is a fleetctl
// that logs each command line to $LOG.
const fakeCurl = `#!/bin/sh
while [ $# -gt 0 ]; do case $1 in -o) out=$2; shift ;; esac; shift; done
printf '#!/bin/sh\necho "fleetctl $*" >>"$LOG"\n' >"$out"
`

// fakeClaude is claude for the install scripts: it keeps each MCP server's
// command in $STATE/<name>.
const fakeClaude = `#!/bin/sh
echo "claude $*" >>"$LOG"
case "$1 $2" in
"mcp get")
	[ -f "$STATE/$3" ] || { echo "No MCP server named \"$3\"." >&2; exit 1; }
	printf '%s:\n  Scope: User config\n  Type: stdio\n  Command: %s\n  Args: mcp\n' "$3" "$(cat "$STATE/$3")" ;;
"mcp remove")
	[ -f "$STATE/$5" ] || exit 1
	rm "$STATE/$5" ;;
"mcp add")
	[ ! -f "$STATE/$5" ] || { echo "MCP server $5 already exists in user config" >&2; exit 1; }
	echo "$7" >"$STATE/$5" ;;
esac
`

func TestTheInstallScriptRegistersTheMCPServerOnceAndReplacesAStalePath(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	_, h, _ := tailnetSetup(t)
	tmp := t.TempDir()
	script := filepath.Join(tmp, "install.sh")
	if err := os.WriteFile(script, tdo(t, h, "GET", "/install.sh", ramIP, "", "").Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	bin, noClaude, state := filepath.Join(tmp, "fake"), filepath.Join(tmp, "fake-no-claude"), filepath.Join(tmp, "mcp")
	for _, d := range []string{bin, noClaude, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{bin + "/curl": fakeCurl, noClaude + "/curl": fakeCurl, bin + "/claude": fakeClaude} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(tmp, "bin")
	logf := filepath.Join(tmp, "log")
	install := func(path string) (out, log string) {
		t.Helper()
		_ = os.Remove(logf)
		sh := exec.Command("sh", script)
		sh.Env = []string{"PATH=" + path + ":/usr/bin:/bin", "HOME=" + tmp, "FLEETCTL_DIR=" + dir, "FLEETCTL_SYSTEM_DIR=" + filepath.Join(tmp, "sys"), "LOG=" + logf, "STATE=" + state}
		b, err := sh.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh: %v\n%s", err, b)
		}
		l, _ := os.ReadFile(logf)
		return string(b), string(l)
	}
	registered := func() string {
		b, _ := os.ReadFile(filepath.Join(state, "fleet"))
		return strings.TrimSpace(string(b))
	}
	_ = os.WriteFile(filepath.Join(state, "other"), []byte("/opt/other\n"), 0o644)
	fleetctl := dir + "/fleetctl"

	out, log := install(bin)
	if !strings.Contains(out, "registered the fleet MCP server with Claude Code: "+fleetctl+" mcp") || registered() != fleetctl {
		t.Fatalf("first install: %s\nlog:\n%s", out, log)
	}
	if !strings.Contains(log, "fleetctl connect http://kali.tailnet-example.ts.net:7878\nfleetctl skill install --force\n") ||
		!strings.Contains(log, "claude mcp add --scope user fleet -- "+fleetctl+" mcp\n") {
		t.Fatalf("first install ran:\n%s", log)
	}

	out, log = install(bin)
	if !strings.Contains(out, "already has the fleet MCP server") || strings.Contains(log, "mcp add") || strings.Contains(log, "mcp remove") {
		t.Fatalf("second install: %s\nlog:\n%s", out, log)
	}

	_ = os.WriteFile(filepath.Join(state, "fleet"), []byte("/old/fleetctl\n"), 0o644)
	out, log = install(bin)
	if !strings.Contains(out, "registered the fleet MCP server") || registered() != fleetctl ||
		!strings.Contains(log, "claude mcp remove --scope user fleet\nclaude mcp add ") {
		t.Fatalf("install over a stale path: %s\nlog:\n%s", out, log)
	}
	if b, _ := os.ReadFile(filepath.Join(state, "other")); string(b) != "/opt/other\n" {
		t.Fatalf("another server changed: %q", b)
	}

	_ = os.Remove(filepath.Join(state, "fleet"))
	out, _ = install(noClaude)
	if !strings.Contains(out, "claude was not found: once Claude Code is installed, run  claude mcp add --scope user fleet -- "+fleetctl+" mcp") ||
		registered() != "" {
		t.Fatalf("install without claude: %s", out)
	}
}

// However often it runs, the script leaves one fleetctl: it replaces the one
// on PATH where it is, and removes a copy an earlier run left in its other
// place. A first run before ~/.local/bin was on PATH used /usr/local/bin, and
// Claude Code's installer puts ~/.local/bin on PATH.
func TestTheInstallScriptKeepsOneFleetctl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	_, h, _ := tailnetSetup(t)
	tmp := t.TempDir()
	script := filepath.Join(tmp, "install.sh")
	if err := os.WriteFile(script, tdo(t, h, "GET", "/install.sh", ramIP, "", "").Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	fakes, state := filepath.Join(tmp, "fake"), filepath.Join(tmp, "mcp")
	home := filepath.Join(tmp, "home")
	local, system := filepath.Join(home, ".local", "bin"), filepath.Join(tmp, "usr-local-bin")
	for _, d := range []string{fakes, state, local, system} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{fakes + "/curl": fakeCurl, fakes + "/claude": fakeClaude} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	install := func(path ...string) string {
		t.Helper()
		sh := exec.Command("sh", script)
		sh.Env = []string{"PATH=" + strings.Join(append(append([]string{fakes}, path...), "/usr/bin", "/bin"), ":"),
			"HOME=" + home, "FLEETCTL_SYSTEM_DIR=" + system, "LOG=" + filepath.Join(tmp, "log"), "STATE=" + state}
		b, err := sh.CombinedOutput()
		if err != nil {
			t.Fatalf("install.sh: %v\n%s", err, b)
		}
		return string(b)
	}
	copies := func() []string {
		var out []string
		for _, d := range []string{local, system} {
			ents, _ := os.ReadDir(d)
			for _, e := range ents {
				if strings.Contains(e.Name(), "fleetctl") {
					out = append(out, filepath.Join(d, e.Name()))
				}
			}
		}
		return out
	}
	one := func(when, want string) {
		t.Helper()
		if got := copies(); len(got) != 1 || got[0] != want {
			t.Fatalf("%s: fleetctl copies %q, want only %s", when, got, want)
		}
		if b, _ := os.ReadFile(want); !strings.Contains(string(b), `echo "fleetctl $*"`) {
			t.Fatalf("%s: %s is not the new build: %q", when, want, b)
		}
	}

	install(system)
	one("first run, ~/.local/bin not on PATH", system+"/fleetctl")
	install(local, system)
	one("~/.local/bin on PATH since", system+"/fleetctl")
	install(local, system)
	one("run again", system+"/fleetctl")

	// What an older script left: a copy in each place. The one first on
	// PATH is the one that runs, so it stays.
	if err := os.WriteFile(local+"/fleetctl", []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := install(local, system)
	one("a copy in each place", local+"/fleetctl")
	if !strings.Contains(out, "removed an older fleetctl: "+system+"/fleetctl") {
		t.Fatalf("the removal is not said:\n%s", out)
	}

	// One it may not remove is named, with what to run.
	if os.Geteuid() == 0 {
		return // root writes anywhere
	}
	if err := os.WriteFile(system+"/fleetctl", []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(system, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(system, 0o755) })
	out = install(system, local)
	if b, _ := os.ReadFile(local + "/fleetctl"); !strings.Contains(string(b), `echo "fleetctl $*"`) {
		t.Fatalf("not installed in ~/.local/bin: %q\n%s", b, out)
	}
	if !strings.Contains(out, "sudo rm "+system+"/fleetctl") {
		t.Fatalf("the copy that shadows it is not named:\n%s", out)
	}
}

// The Windows script, run by PowerShell, leaves one fleetctl.exe however
// often it runs, and nothing beside it. Windows does not overwrite a running
// exe (Claude Code keeps fleetctl mcp running), so the old one is renamed
// aside and removed, or removed by the next run if it still runs. The
// script keeps its settings to itself: irm | iex runs it in the caller's
// session.
func TestTheWindowsInstallScriptKeepsOneFleetctl(t *testing.T) {
	t.Parallel()
	pwsh, err := exec.LookPath("pwsh")
	if err != nil {
		t.Skip("no pwsh")
	}
	_, h, _ := tailnetSetup(t)
	tmp := t.TempDir()
	fakes, state, appdata := filepath.Join(tmp, "fake"), filepath.Join(tmp, "mcp"), filepath.Join(tmp, "appdata")
	for _, d := range []string{fakes, state, appdata} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	build := filepath.Join(tmp, "build")
	for p, body := range map[string]string{fakes + "/claude": fakeClaude, build: "#!/bin/sh\necho \"fleetctl $*\" >>\"$LOG\"\n"} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The download is the build; then the script as irm | iex runs it, and
	// the session's settings after it.
	run := `function Invoke-WebRequest { param([string]$Uri, [string]$OutFile, [switch]$UseBasicParsing) & /bin/cp $env:BUILD $OutFile }
$ErrorActionPreference = 'Continue'
Get-Content -Raw $env:SCRIPT | Invoke-Expression
"after: $ErrorActionPreference $(Test-Path variable:exe)"
`
	script, runner := filepath.Join(tmp, "install.ps1"), filepath.Join(tmp, "run.ps1")
	if err := os.WriteFile(script, tdo(t, h, "GET", "/install.ps1", ramIP, "", "").Body.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runner, []byte(run), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(appdata, "fleetctl")
	install := func() string {
		t.Helper()
		ps := exec.Command(pwsh, "-NoProfile", "-NonInteractive", "-File", runner)
		ps.Env = []string{"PATH=" + fakes + ":/usr/bin:/bin", "HOME=" + tmp, "LOCALAPPDATA=" + appdata, "PROCESSOR_ARCHITECTURE=AMD64",
			"BUILD=" + build, "SCRIPT=" + script, "LOG=" + filepath.Join(tmp, "log"), "STATE=" + state}
		b, err := ps.CombinedOutput()
		if err != nil {
			t.Fatalf("install.ps1: %v\n%s", err, b)
		}
		return string(b)
	}
	only := func(when string) {
		t.Helper()
		ents, _ := os.ReadDir(dir)
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		if len(names) != 1 || names[0] != "fleetctl.exe" {
			t.Fatalf("%s: %s holds %q, want only fleetctl.exe", when, dir, names)
		}
	}

	out := install()
	only("first run")
	if !strings.Contains(out, "registered the fleet MCP server with Claude Code: "+filepath.Join(dir, "fleetctl.exe")+" mcp") {
		t.Fatalf("first run:\n%s", out)
	}
	if !strings.Contains(out, "after: Continue False") {
		t.Fatalf("the script changed the caller's session:\n%s", out)
	}
	install()
	only("run again")
	// What a run left while the old one still ran, and a cut download.
	for _, n := range []string{"fleetctl.exe.old-638000000000000000", "fleetctl.exe.new"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out = install()
	only("after a run that could not remove the old one")
	if !strings.Contains(out, "already has the fleet MCP server") {
		t.Fatalf("third run re-registered:\n%s", out)
	}
}

// The Windows script does the same in PowerShell, and quotes the -- so a
// script shim for claude still gets it.
func TestTheWindowsInstallScriptRegistersTheMCPServer(t *testing.T) {
	t.Parallel()
	_, h, _ := tailnetSetup(t)
	ps := tdo(t, h, "GET", "/install.ps1", ramIP, "", "").Body.String()
	for _, want := range []string{
		"& $exe skill install --force\n",
		"if (Get-Command claude -ErrorAction SilentlyContinue) {",
		"$got = (& claude mcp get fleet 2>$null | Out-String)",
		"if ($got -match ('(?m)Command: ' + [regex]::Escape($exe) + '\\s*$')) {",
		"& claude mcp remove --scope user fleet 2>$null | Out-Null\n      & claude mcp add --scope user fleet '--' $exe mcp | Out-Null",
		`Write-Host "claude was not found: once Claude Code is installed, run  $add"`,
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("install.ps1 lacks %q", want)
		}
	}
	if strings.Index(ps, "skill install") > strings.Index(ps, "claude mcp add") {
		t.Error("install.ps1 registers the MCP server before it connects and installs the skills")
	}
}
