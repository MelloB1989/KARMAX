package fleetctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

const (
	netA = "example-a.ts.net"
	netB = "example-b.ts.net"
	netC = "example-c.ts.net"
)

// No test copies the machine's real operator token.
func init() {
	hosts.LegacyTokenFile = func() string { return filepath.Join(os.TempDir(), "fleetctl-tests-none", "operator.token") }
}

// twoFleets is laptopEnv with HOME inside it and fleets A and B saved at urlA and urlB.
func twoFleets(t *testing.T, urlA, urlB string) string {
	t.Helper()
	dir := laptopEnv(t)
	t.Setenv("HOME", dir)
	for _, f := range []hosts.Fleet{{Tailnet: netA, URL: urlA, Host: "build-a"}, {Tailnet: netB, URL: urlB, Host: "runner-b"}} {
		if err := hosts.SaveFleet(f); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func putFile(t *testing.T, p, s string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// legacyFiles writes the single files an older fleetctl kept, and points hosts.LegacyTokenFile at its token.
func legacyFiles(t *testing.T, dir string) {
	t.Helper()
	putFile(t, filepath.Join(dir, "cfg", hosts.DeskUIFile), `{"active":"ws-a"}`, 0o600)
	putFile(t, filepath.Join(dir, "cfg", hosts.FilesUIFile), `{"shown":"~"}`, 0o600)
	tok := filepath.Join(dir, ".karmax", "fleet", "operator.token")
	putFile(t, tok, "op-legacy\n", 0o600)
	old := hosts.LegacyTokenFile
	hosts.LegacyTokenFile = func() string { return tok }
	t.Cleanup(func() { hosts.LegacyTokenFile = old })
}

func writeServer(t *testing.T, dir, u string) {
	t.Helper()
	putFile(t, filepath.Join(dir, "cfg", "server"), u+"\n", 0o644)
}

// readOr is p's content, "" when there is none.
func readOr(p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

func fileOf(t *testing.T, tailnet, name string) string {
	t.Helper()
	p, err := hosts.FleetFile(tailnet, name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func migrate(t *testing.T) {
	t.Helper()
	if err := hosts.MigrateSingleFiles(); err != nil {
		t.Fatal(err)
	}
}

// noneOf: no fleet of tailnets has any of the single files.
func noneOf(t *testing.T, tailnets ...string) {
	t.Helper()
	for _, tn := range tailnets {
		for _, n := range []string{hosts.DeskUIFile, hosts.FilesUIFile, hosts.TokenFile} {
			if got := readOr(fileOf(t, tn, n)); got != "" {
				t.Fatalf("%s got %s %q", tn, n, got)
			}
		}
	}
}

func TestFleetKeyIsOneSafePathElement(t *testing.T) {
	for in, want := range map[string]string{netA: netA, "alice@example.com": "alice@example.com", "Example_Org": "Example_Org"} {
		if got := hosts.FleetKey(in); got != want {
			t.Errorf("fleetKey(%q) = %q, want %q", in, got, want)
		}
	}
	seen := map[string]string{}
	for _, in := range []string{"Example Org", "a/b", "a_b", "../x", "..", ".", "", `a\b`, "a:b", netA} {
		k := hosts.FleetKey(in)
		if k == "" || k == "." || k == ".." || strings.ContainsAny(k, `/\:`) || filepath.Base(k) != k {
			t.Errorf("fleetKey(%q) = %q: not one safe element", in, k)
		}
		if prev, ok := seen[k]; ok {
			t.Errorf("%q and %q share %q", prev, in, k)
		}
		seen[k] = in
	}
	if k := hosts.FleetKey("Example Org"); !strings.HasPrefix(k, "Example_Org-") || len(k) != len("Example_Org-")+8 {
		t.Errorf("a changed name keeps its letters and gains 8 hex: %q", k)
	}
}

func TestEachFleetHasItsOwnFiles(t *testing.T) {
	cfg := filepath.Join(laptopEnv(t), "cfg")
	dA, fA := hosts.StatePaths(netA)
	dB, _ := hosts.StatePaths(netB)
	d0, f0 := hosts.StatePaths("")
	for got, want := range map[string]string{
		dA: filepath.Join(cfg, "fleets", netA, "desk-ui.json"), fA: filepath.Join(cfg, "fleets", netA, "files-ui.json"),
		dB: filepath.Join(cfg, "fleets", netB, "desk-ui.json"),
		d0: filepath.Join(cfg, "desk-ui.json"), f0: filepath.Join(cfg, "files-ui.json"),
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestTheSingleFilesGoToTheServersFleet(t *testing.T) {
	dir := twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	legacyFiles(t, dir)
	writeServer(t, dir, "http://192.0.2.10:7878")
	migrate(t)
	if readOr(fileOf(t, netA, hosts.DeskUIFile)) != `{"active":"ws-a"}` || readOr(fileOf(t, netA, hosts.FilesUIFile)) != `{"shown":"~"}` || readOr(fileOf(t, netA, hosts.TokenFile)) != "op-legacy\n" {
		t.Fatal("A did not get the single files")
	}
	if fi, err := os.Stat(fileOf(t, netA, hosts.TokenFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("A's token %v %v", fi, err)
	}
	noneOf(t, netB)
	if readOr(filepath.Join(dir, "cfg", hosts.DeskUIFile)) == "" {
		t.Fatal("the single files were moved, not copied (an older fleetctl still reads them)")
	}
}

func TestTheSingleFilesGoToTheOnlyFleet(t *testing.T) {
	dir := laptopEnv(t)
	legacyFiles(t, dir)
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netA, URL: "http://192.0.2.10:7878", Host: "build-a"}); err != nil {
		t.Fatal(err)
	}
	migrate(t)
	if got := readOr(fileOf(t, netA, hosts.TokenFile)); got != "op-legacy\n" {
		t.Fatalf("A's token %q", got)
	}
}

func TestTheSingleFilesStayWhenNoFleetIsTheirs(t *testing.T) {
	dir := twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	legacyFiles(t, dir)
	migrate(t)
	noneOf(t, netA, netB)
	writeServer(t, dir, "http://192.0.2.10:7878") // the decision is final
	migrate(t)
	noneOf(t, netA, netB)
}

func TestTwoFleetsOnOneURLGetNoSingleFiles(t *testing.T) {
	const u = "http://fleet.example.com:7878"
	dir := twoFleets(t, u, u)
	legacyFiles(t, dir)
	writeServer(t, dir, u)
	migrate(t)
	noneOf(t, netA, netB)
}

// Connecting to B first, with A's server saved by an older fleetctl: the files stay A's.
func TestConnectingElsewhereFirstLeavesTheFilesWithTheOldServer(t *testing.T) {
	dir := laptopEnv(t)
	legacyFiles(t, dir)
	writeServer(t, dir, "http://192.0.2.10:7878")
	b := newTailnetFleetd(t, "office", "full")
	newSwitchingTailscaled(t, map[string][]fakePeer{netB: {{name: "runner-b", ip: "127.0.0.1"}}}, netB)
	captureStdout(t, func() error { return run("connect", []string{b.srv.URL}) })
	if err := hosts.SaveFleet(hosts.Fleet{Tailnet: netA, URL: "http://192.0.2.10:7878", Host: "build-a"}); err != nil {
		t.Fatal(err)
	}
	migrate(t)
	if got := readOr(fileOf(t, netA, hosts.TokenFile)); got != "op-legacy\n" {
		t.Fatalf("A's token %q", got)
	}
	noneOf(t, netB)
	if l, ok := hosts.LastFleet(); !ok || l.Tailnet != netB {
		t.Fatalf("last %+v", l)
	}
}

func TestTheSingleFilesMoveOnce(t *testing.T) {
	dir := twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	legacyFiles(t, dir)
	writeServer(t, dir, "http://192.0.2.10:7878")
	fd, err := hosts.FleetDir(netA)
	if err != nil {
		t.Fatal(err)
	}
	putFile(t, filepath.Join(fd, hosts.DeskUIFile), `{"active":"ws-kept"}`, 0o600)
	migrate(t)
	if d, tok := readOr(filepath.Join(fd, hosts.DeskUIFile)), readOr(filepath.Join(fd, hosts.TokenFile)); d != `{"active":"ws-kept"}` || tok != "op-legacy\n" {
		t.Fatalf("desk %q token %q", d, tok)
	}
	if err := os.Remove(filepath.Join(fd, hosts.TokenFile)); err != nil {
		t.Fatal(err)
	}
	migrate(t)
	if tok := readOr(filepath.Join(fd, hosts.TokenFile)); tok != "" {
		t.Fatalf("a token taken away came back: %q", tok)
	}
}

func TestNoTailscaleUsesTheLastFleet(t *testing.T) {
	a, b := newTailnetFleetd(t, "home", "full"), newTailnetFleetd(t, "office", "full")
	dir := twoFleets(t, a.srv.URL, b.srv.URL)
	writeServer(t, dir, a.srv.URL)
	hosts.SaveLast(netB)
	if c, err := newClient(); err != nil || c.Base != b.srv.URL || c.Tailnet != netB {
		t.Fatalf("the last fleet: %+v %v", c, err)
	}
	hosts.SaveLast("")
	if c, err := newClient(); err != nil || c.Base != a.srv.URL || c.Tailnet != netA {
		t.Fatalf("the server's fleet: %+v %v", c, err)
	}
}

func TestACommandOnATailnetRemembersItsFleet(t *testing.T) {
	twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil}, netA)
	if _, err := newClient(); err != nil {
		t.Fatal(err)
	}
	if l, ok := hosts.LastFleet(); !ok || l.Tailnet != netA {
		t.Fatalf("last %+v", l)
	}
}
