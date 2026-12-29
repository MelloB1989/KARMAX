package hosts

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	urlA = "http://192.0.2.10:7878"
	urlB = "http://192.0.2.20:7878"
)

// oldFiles is a folder as an older fleetctl left it: two fleets, one with a
// name, each with a token and the TUI's choices. The default book is there.
func oldFiles(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, "cfg")
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "server"))
	put(t, filepath.Join(dir, "server"), urlA+"\n")
	put(t, filepath.Join(dir, "fleets.json"), `{
  "fleets": [
    {"tailnet": "`+netA+`", "url": "`+urlA+`", "host": "box-a", "reached": "2026-12-01T10:00:00Z", "label": "home office", "profile": "a1a1"},
    {"tailnet": "`+netB+`", "url": "`+urlB+`", "host": "box-b"}
  ]
}
`)
	for tn, tok := range map[string]string{netA: "op-a", netB: "op-b"} {
		put(t, filepath.Join(dir, "fleets", tn, TokenFile), tok+"\n")
		put(t, filepath.Join(dir, "fleets", tn, DeskUIFile), `{"active":"`+tn+`"}`)
	}
	return dir
}

func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T) *Book {
	t.Helper()
	b, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tree is every file under dir with its content.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		out[strings.TrimPrefix(p, dir+"/")] = string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func tokenOf(t *testing.T, b *Book, id string) string {
	t.Helper()
	p, err := b.StateFile(id, TokenFile)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ReadOperatorToken(p)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func TestTheSavedFleetsAreTakenOver(t *testing.T) {
	dir := oldFiles(t)
	before := tree(t, dir)
	b := open(t)
	got := b.List()
	if len(got) != 2 || got[0].Name != "home-office" || got[1].Name != "box-b" || got[0].URL != urlA || got[0].Tailnet != netA ||
		got[0].Profile != "a1a1" || got[0].Seen.IsZero() || got[0].Reach != ReachTailnet || got[0].ID == got[1].ID {
		t.Fatalf("%+v", got)
	}
	if a, bb := tokenOf(t, b, got[0].ID), tokenOf(t, b, got[1].ID); a != "op-a" || bb != "op-b" {
		t.Fatalf("tokens %q %q", a, bb)
	}
	if p, _ := b.StateFile(got[0].ID, DeskUIFile); before[strings.TrimPrefix(p, dir+"/")] != `{"active":"`+netA+`"}` {
		t.Fatalf("the desk's choices are not at %s", p)
	}
	// What an older fleetctl reads is as it was, and a second start changes nothing at all.
	after := tree(t, dir)
	for p, s := range before {
		if after[p] != s {
			t.Errorf("%s changed: %q", p, after[p])
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, hostsJSON)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v, %v", fi, err)
	}
	open(t).List()
	if again := tree(t, dir); !reflect.DeepEqual(after, again) {
		t.Fatalf("a second start: %v, not %v", again, after)
	}
}

// Cut anywhere, fleets.json gives all its hosts or none, is not changed, and counts once it is whole.
func TestAHalfWrittenFleetsFile(t *testing.T) {
	dir := oldFiles(t)
	p := filepath.Join(dir, "fleets.json")
	whole, _ := os.ReadFile(p)
	for n := 0; n < len(whole)-2; n++ {
		put(t, p, string(whole[:n]))
		if got := open(t).List(); len(got) != 0 {
			t.Fatalf("cut at %d: %+v", n, got)
		}
		if b, _ := os.ReadFile(p); string(b) != string(whole[:n]) {
			t.Fatalf("cut at %d: the file was changed", n)
		}
	}
	put(t, p, string(whole))
	if got := open(t).List(); len(got) != 2 {
		t.Fatalf("whole again: %+v", got)
	}
}

func TestADamagedBookIsAnErrorAndStays(t *testing.T) {
	dir := oldFiles(t)
	p := filepath.Join(dir, hostsJSON)
	for _, bad := range []string{"", "{", `{"hosts":[{"id":"../../x","name":"a"}]}`, `{"hosts":[{"id":"","name":"a"}]}`,
		`{"hosts":[{"id":"0123456789abcdef"},{"id":"0123456789abcdef"}]}`, `{"hosts":[{"id":"0123456789abcdef","shared":true}]}`} {
		put(t, p, bad)
		if _, err := Open(""); err == nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%q: %v", bad, err)
		}
		if err := SaveFleet(Fleet{Tailnet: netA, URL: urlB}); err == nil {
			t.Errorf("%q was saved over", bad)
		}
		if b, _ := os.ReadFile(p); string(b) != bad {
			t.Errorf("%q became %q", bad, b)
		}
	}
}

// TestHelperOpen is a process of its own that opens the book, for the test below.
func TestHelperOpen(t *testing.T) {
	if os.Getenv("HOSTS_TEST_OPEN") == "" {
		return
	}
	b := open(t)
	for _, n := range strings.Fields(os.Getenv("HOSTS_TEST_OPEN")) {
		if err := SaveFleet(Fleet{Tailnet: n + ".ts.net", URL: "http://" + n + ":7878", Host: n}); err != nil {
			t.Fatal(err)
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(b.List())
}

func TestTwoProcessesTakeOverAtOnce(t *testing.T) {
	dir := oldFiles(t)
	var cmds []*exec.Cmd
	for _, names := range []string{"box-c box-d box-e", "box-f box-g box-h"} {
		c := exec.Command(os.Args[0], "-test.run", "^TestHelperOpen$")
		c.Env = append(os.Environ(), "HOSTS_TEST_OPEN="+names, "FLEETCTL_SERVER_FILE="+filepath.Join(dir, "server"))
		cmds = append(cmds, c)
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]int{}
	for _, h := range open(t).List() {
		seen[h.URL]++
	}
	if len(seen) != 8 || seen[urlA] != 1 || seen[urlB] != 1 {
		t.Fatalf("%v", seen)
	}
}

func TestARemovedHostDoesNotComeBack(t *testing.T) {
	dir := oldFiles(t)
	b := open(t)
	a := b.List()[0]
	if err := b.Remove(a.ID); err != nil {
		t.Fatal(err)
	}
	for p, s := range tree(t, dir) {
		if strings.Contains(s, "op-a") || strings.Contains(p, netA) || p == "fleets.json" && strings.Contains(s, urlA) {
			t.Errorf("%s still has it: %q", p, s)
		}
	}
	if got := open(t).List(); len(got) != 1 || got[0].Tailnet != netB || tokenOf(t, b, got[0].ID) != "op-b" {
		t.Fatalf("%+v", got)
	}
	// One that an older fleetctl saves later is taken over then.
	put(t, filepath.Join(dir, "fleets.json"), `{"fleets":[{"tailnet":"example-c.ts.net","url":"http://192.0.2.30:7878","host":"box-c"}]}`)
	if got := open(t).List(); len(got) != 2 || got[1].Name != "box-c" {
		t.Fatalf("%+v", got)
	}
}

// Saved again under its old name and address, a host is a new one: no token.
func TestAHostAddedAgainHasNoToken(t *testing.T) {
	oldFiles(t)
	b := open(t)
	old := b.List()[0]
	if err := b.Remove(old.ID); err != nil {
		t.Fatal(err)
	}
	if err := SaveFleet(Fleet{Tailnet: netA, URL: urlA, Host: "box-a", Label: "home office"}); err != nil {
		t.Fatal(err)
	}
	h, err := b.Find("home-office")
	if err != nil || h.ID == old.ID || tokenOf(t, b, h.ID) != "" {
		t.Fatalf("%+v, %v", h, err)
	}
}

func TestSeveralHostsOnOneTailnetShareNoToken(t *testing.T) {
	oldFiles(t)
	newTailscale(t, netA, map[string][]device{netA: nil})
	if err := SaveFleet(Fleet{Tailnet: netA, URL: "http://192.0.2.11:7878", Host: "box-a2", Device: "n2"}); err != nil {
		t.Fatal(err)
	}
	b := open(t)
	if got := b.List(); len(got) != 3 {
		t.Fatalf("%+v", got)
	}
	if f, _ := FleetOn(netA); f.Host != "box-a2" || len(LoadFleets()) != 2 || len(AllFleets()) != 3 {
		t.Fatalf("the default is %+v", f)
	}
	for base, want := range map[string]string{urlA: "op-a", "http://192.0.2.11:7878": "", "http://192.0.2.99:7878": ""} {
		if tok, err := (&Conn{Base: base, Tailnet: netA}).FleetOperatorToken(); err != nil || tok != want {
			t.Errorf("%s: %q, %v", base, tok, err)
		}
	}
	// The environment's token names a tailnet, not one of its two hosts.
	t.Setenv(OperatorTokenEnv, "op-env")
	t.Setenv(OperatorTokenTailnetEnv, netA)
	old := TokenNote
	TokenNote = func(string) {}
	t.Cleanup(func() { TokenNote = old })
	if tok, err := (&Conn{Base: "http://192.0.2.11:7878", Tailnet: netA}).FleetOperatorToken(); err != nil || tok != "" {
		t.Errorf("the environment's: %q, %v", tok, err)
	}
}

// The device decides: at a new address it is the same host, and another
// device at the old address is another host.
func TestAHostIsItsDevice(t *testing.T) {
	oldFiles(t)
	b := open(t)
	save := func(url, dev string, trusted bool) Host {
		t.Helper()
		if err := SaveFleet(Fleet{Tailnet: netA, URL: url, Host: "box-a", Device: dev, Trusted: trusted, Named: true}); err != nil {
			t.Fatal(err)
		}
		f, _ := FleetOn(netA)
		i := slices.IndexFunc(b.List(), func(h Host) bool { return h.ID == f.ID })
		return b.List()[i]
	}
	first := save(urlA, "n1", true)
	if moved := save("http://192.0.2.12:7878", "n1", true); moved.ID != first.ID || tokenOf(t, b, moved.ID) != "op-a" || len(b.List()) != 2 {
		t.Fatalf("moved: %+v", moved)
	}
	// The person saves it anew after its own device signed in again.
	if again := save("http://192.0.2.12:7878", "n9", true); again.ID != first.ID || tokenOf(t, b, again.ID) != "op-a" {
		t.Fatalf("signed in again: %+v", again)
	}
	if other := save("http://192.0.2.12:7878", "n66", false); other.ID == first.ID || tokenOf(t, b, other.ID) != "" {
		t.Fatalf("a stranger's device: %+v", other)
	}
}

func TestNamesAndFind(t *testing.T) {
	oldFiles(t)
	b := open(t)
	l := b.List()
	for q, want := range map[string]string{"home-office": l[0].ID, "HOME-office": l[0].ID, "hom": l[0].ID, "box": l[1].ID, l[1].ID: l[1].ID} {
		if h, err := b.Find(q); err != nil || h.ID != want {
			t.Errorf("Find(%q) = %+v, %v", q, h, err)
		}
	}
	for _, bad := range []string{"", "a b", "a/b", "-x", "a\x1b[2J", strings.Repeat("x", 61), "BOX-B"} {
		if err := b.Rename(l[0].ID, bad); err == nil {
			t.Errorf("Rename to %q", bad)
		}
	}
	if err := b.Rename(l[0].ID, "box-a"); err != nil {
		t.Fatal(err)
	}
	if h, err := b.Find("box"); err == nil || !strings.Contains(err.Error(), "box-a, box-b") {
		t.Errorf("%+v, %v", h, err)
	}
	if f, _ := FleetOn(netA); f.Label != "box-a" {
		t.Errorf("fleets calls it %q", f.Label)
	}
	for _, bad := range []string{"", "../x", "a/b", "..", "."} {
		if p, err := b.StateFile(l[0].ID, bad); err == nil {
			t.Errorf("StateFile(%q) = %s", bad, p)
		}
	}
}

func TestAReadUnderTheLockDoesNotWaitForItself(t *testing.T) {
	oldFiles(t)
	done := make(chan int, 1)
	go func() { defer LockFleets()(); done <- len(LoadFleets()) }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	select {
	case n := <-done:
		if n != 2 {
			t.Fatal(n)
		}
	case <-ctx.Done():
		t.Fatal("it waits for its own lock")
	}
}
