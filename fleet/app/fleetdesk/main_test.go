//go:build unix

package fleetdesk

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/deskhost"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

const testToken = "a-token-that-is-made-up-for-this-test"

// home is a HOME of the test's own, with no Tailscale and no service manager on PATH.
func home(t *testing.T) string {
	t.Helper()
	h := t.TempDir()
	t.Setenv("HOME", h)
	t.Setenv("PATH", filepath.Join(h, "bin"))
	return h
}

func fleetdesk(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(context.Background(), args, &out, &out)
	return out.String(), err
}

// fakeHost answers as a host whose state is in HOME, and keeps the changes it got.
func fakeHost(t *testing.T, h string, code int, answer any) *[]fleetapi.AccessChange {
	t.Helper()
	var got []fleetapi.AccessChange
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken || r.URL.Path != "/v1/access" {
			t.Errorf("%s %s with %d letters of a token", r.Method, r.URL, len(r.Header.Get("Authorization")))
		}
		if r.Method == http.MethodPost {
			var c fleetapi.AccessChange
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &c); err != nil {
				t.Error(err)
			}
			got = append(got, c)
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(s.Close)
	dir := filepath.Join(h, ".config", "fleetdesk", "host")
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "owner.token"), []byte(testToken), 0o600),
		os.WriteFile(filepath.Join(dir, "listen"), []byte(strings.TrimPrefix(s.URL, "http://")), 0o600)); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Create(filepath.Join(dir, "lock")) // as a host that runs holds it
	if err == nil {
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lock.Close() })
	return &got
}

// The token goes to a host that runs, never to whatever else has its port.
func TestTheTokenIsSentOnlyToAHostThatRuns(t *testing.T) {
	h, asked := home(t), false
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked = true }))
	defer s.Close()
	dir := filepath.Join(h, ".config", "fleetdesk", "host")
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "owner.token"), []byte(testToken), 0o600),
		os.WriteFile(filepath.Join(dir, "listen"), []byte(strings.TrimPrefix(s.URL, "http://")), 0o600)); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		for _, args := range [][]string{{"host", "ls"}, {"host", "deny", "x"}, {"host", "forget", "x"}, {"host", "allow", "x", "--yes"}} {
			if _, err := fleetdesk(args...); err == nil || !strings.Contains(err.Error(), "does not run") {
				t.Errorf("%s, %v: %v", when, args, err)
			}
		}
	}
	check("no lock was ever made")
	if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check("the lock is free")
	if asked {
		t.Error("something else on the port was asked")
	}
}

func TestHostWordsReachTheHost(t *testing.T) {
	h := home(t)
	got := fakeHost(t, h, 200, fleetapi.AccessList{
		Devices: []fleetapi.Device{{StableID: "n-1", Name: "laptop.example.ts.net", Login: "ada@example.com", Role: fleetapi.RoleAdmin, TaggedBy: deskhost.ByOwner},
			{StableID: "n-2", Name: "old.example.ts.net", Login: "ada@example.com", Role: deskhost.RoleDenied}},
		Knocks: []fleetapi.Knock{{StableID: "n-3", Name: "x\x1b]0;hi\a", Login: "grace@example.com"}}})
	if out, err := fleetdesk("host", "allow", "tablet"); err == nil || !strings.Contains(err.Error(), "--yes") || len(*got) > 0 {
		t.Fatalf("allow without --yes: %q %v", out, err)
	}
	for _, k := range []struct{ args, op string }{{"allow tablet --yes", "admin"}, {"deny tablet", "deny"}, {"forget tablet", "revoke"}} {
		*got = nil
		if _, err := fleetdesk(append([]string{"host"}, strings.Fields(k.args)...)...); err != nil || len(*got) != 1 || (*got)[0].Op != k.op || (*got)[0].Device != "tablet" {
			t.Errorf("%s: %+v %v", k.args, *got, err)
		}
	}
	out, err := fleetdesk("host", "ls")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"yours   laptop", "denied  old", "asked   x?]0;hi?"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q in:\n%s", w, out)
		}
	}
	if strings.Contains(out, testToken) {
		t.Error("the token is printed")
	}
}

func TestHostWordsThatFail(t *testing.T) {
	h := home(t)
	if _, err := fleetdesk("host", "deny", "x"); err == nil || !strings.Contains(err.Error(), "no host ran here yet") {
		t.Errorf("before the first start: %v", err)
	}
	fakeHost(t, h, 404, map[string]string{"error": "no such device"})
	if _, err := fleetdesk("host", "deny", "x"); err == nil || err.Error() != "no such device" {
		t.Errorf("the host's words: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h, ".config", "fleetdesk", "host", "listen"), []byte("127.0.0.1:1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fleetdesk("host", "ls"); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Errorf("a host that is off: %v", err)
	}
	for _, args := range []string{"nonsense", "host nonsense", "host deny", "host deny a b", "host deny --all", "host ls x", "host --port 0", "host --port 70000", "host --port 1 x"} {
		if _, err := fleetdesk(strings.Fields(args)...); err == nil {
			t.Errorf("%s: no error", args)
		}
	}
}

func TestHostServesWithItsFlags(t *testing.T) {
	h := home(t)
	was := serve
	defer func() { serve = was }()
	var got deskhost.Options
	serve = func(_ context.Context, o deskhost.Options) error { got = o; return nil }
	if _, err := fleetdesk("host"); err != nil || got.Port != deskhost.DefaultPort || got.NoOwnerRule || got.Dir != filepath.Join(h, ".config", "fleetdesk", "host") {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := fleetdesk("host", "--port", "7000", "--no-owner-rule"); err != nil || got.Port != 7000 || !got.NoOwnerRule {
		t.Errorf("%+v %v", got, err)
	}
}

func TestInstallWritesAUserService(t *testing.T) {
	path := os.Getenv("PATH")
	h := home(t)
	log := filepath.Join(h, "log")
	t.Setenv("PATH", path) // the scripts are written with its programs
	for _, n := range []string{"systemctl", "launchctl"} {
		testexec.WriteScript(t, filepath.Join(h, "bin", n), "#!/bin/sh\necho \"$0 $*\" >> '"+log+"'\n")
	}
	t.Setenv("PATH", filepath.Join(h, "bin"))
	out, err := fleetdesk("host", "install", "--port", "7000", "--no-owner-rule")
	if err != nil {
		t.Fatal(out, err)
	}
	file, last := filepath.Join(h, ".config/systemd/user", unitName), "restart "+unitName
	if runtime.GOOS == "darwin" {
		file, last = filepath.Join(h, "Library/LaunchAgents", agentID+".plist"), "bootstrap"
	}
	b, err := os.ReadFile(file)
	ran, _ := os.ReadFile(log)
	if err != nil || !strings.Contains(string(b), "7000") || !strings.Contains(string(b), "--no-owner-rule") || !strings.Contains(string(ran), last) {
		t.Errorf("%v\n%s\nran:\n%s", err, b, ran)
	}
}

func TestServiceFilesQuoteTheirWords(t *testing.T) {
	argv := []string{`/home/op/my bin/100%/$x"y`, "host", "$HOME"}
	unit := systemdUnit(argv, "/a b:/c%d", "C.UTF-8")
	for _, w := range []string{`ExecStart="/home/op/my bin/100%%/$x\"y" "host" "$$HOME"` + "\n", `Environment="PATH=/a b:/c%%d"` + "\n"} {
		if !strings.Contains(unit, w) {
			t.Errorf("no %s in\n%s", w, unit)
		}
	}
	plist := launchAgent([]string{"/a<b>&c", "host"}, "/p", "en_US.UTF-8", "/l")
	d, found := xml.NewDecoder(strings.NewReader(plist)), false
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if c, ok := tok.(xml.CharData); ok && string(c) == "/a<b>&c" {
			found = true
		}
	}
	if !found {
		t.Errorf("the program is not in\n%s", plist)
	}
}
