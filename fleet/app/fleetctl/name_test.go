package fleetctl

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// namedFleetd answers whoami with code, and /install.yaml with yaml ("404" none).
func namedFleetd(t *testing.T, code *int, yaml *string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/whoami" && *code == 200:
			_, _ = io.WriteString(w, `{"scope":"full","name":"op@example.com"}`)
		case r.URL.Path == "/v1/whoami":
			http.Error(w, `{"error":"not yet"}`, *code)
		case r.URL.Path == "/install.yaml" && *yaml != "404":
			if r.Header.Get("Authorization") != "" {
				t.Error("a token was sent for install.yaml")
			}
			_, _ = io.WriteString(w, *yaml)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestConnectKeepsTheFleetsName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "none.yaml"))
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	if got := fleetName(""); got != "KARMAX" {
		t.Fatalf("before connect: %q", got)
	}
	code, yaml := 200, ""
	u := namedFleetd(t, &code, &yaml)
	for _, c := range []struct{ yaml, want string }{
		{"client:\n  name: Nyx\n", "Nyx"},
		{"client:\n  name: Ira\n  later: [a, b]\n", "Ira"}, // a key of a newer fleet
		{"", "KARMAX"},
		{"client:\n  name: \"N\\eyx\\u202e\"\n", "Nyx"}, // nothing else reaches a terminal
		{"client: [", "KARMAX"},
		{"client:\n  name: Nyx\n", "Nyx"},
		{"404", "KARMAX"}, // a fleetd without the route
	} {
		yaml = c.yaml
		captureStdout(t, func() error { return run("connect", []string{u}) })
		if got := fleetName(""); got != c.want {
			t.Errorf("%q: name %q, want %q", c.yaml, got, c.want)
		}
	}
}

// A device not tagged yet is refused, but the install that knocked keeps the name.
func TestARefusedConnectKeepsTheNameOfAFirstFleet(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "none.yaml"))
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	code, yaml := 403, "client:\n  name: Nyx\n"
	if err := run("connect", []string{namedFleetd(t, &code, &yaml)}); err == nil {
		t.Fatal("connected while refused")
	}
	if got := fleetName(""); got != "Nyx" {
		t.Errorf("name %q", got)
	}
	code = 200
	captureStdout(t, func() error { return run("connect", []string{namedFleetd(t, &code, &yaml)}) })
	other := "client:\n  name: Ira\n"
	code2 := 403
	if err := run("connect", []string{namedFleetd(t, &code2, &other)}); err == nil {
		t.Fatal("connected while refused")
	}
	if got := fleetName(""); got != "Nyx" {
		t.Errorf("a fleet that refused renamed the saved one: %q", got)
	}
}

func TestEachFleetHasItsOwnName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	keepInstall(netA, []byte("client: {name: Nyx}"))
	keepInstall(netB, []byte("client: {name: Ira}"))
	if a, b := fleetName(netA), fleetName(netB); a != "Nyx" || b != "Ira" {
		t.Errorf("names %q, %q", a, b)
	}
	p, err := installFile(netA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("client: {name: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := fleetName(netA); got != "KARMAX" {
		t.Errorf("a broken file: %q", got)
	}
}

func TestRefreshNameTakesTheFleetsPresentName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEETD_URL", "")
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "none.yaml"))
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	code, yaml := 200, ""
	c := &hosts.Conn{Base: namedFleetd(t, &code, &yaml), Token: "secret", Tailnet: netA}
	keepInstall(netB, []byte("client: {name: Other}"))
	for _, s := range []struct{ yaml, want string }{
		{"client: {name: Nyx}", "Nyx"},
		{"404", "Nyx"},       // an error keeps it
		{"client: [", "Nyx"}, // so does a broken answer
		{"client: {name: Ira}", "Ira"},
		{"", "KARMAX"}, // an empty 200 is no name
	} {
		yaml = s.yaml
		if got := refreshName(context.Background(), c); got != s.want || fleetName(netA) != s.want {
			t.Errorf("%q: %q, kept %q, want %q", s.yaml, got, fleetName(netA), s.want)
		}
	}
	yaml = "client: {name: Nyx}"
	refreshName(context.Background(), c)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	yaml = ""
	if got := refreshName(ctx, c); got != "Nyx" {
		t.Errorf("cut off: %q", got)
	}
	if got := fleetName(netB); got != "Other" {
		t.Errorf("another fleet's name became %q", got)
	}
	// FLEETD_URL's fleetd is not the saved one: nothing of it is kept.
	yaml = "client: {name: Nyx}"
	refreshName(context.Background(), &hosts.Conn{Base: c.Base})
	if got := fleetName(""); got != "KARMAX" {
		t.Errorf("an unsaved fleetd's name was kept: %q", got)
	}
}

func TestOnFleetdsHostTheNameIsCustomizeYAMLs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FLEETD_URL", "")
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "fleet.yaml"))
	t.Setenv("FLEETCTL_SERVER_FILE", filepath.Join(dir, "cfg", "server"))
	putFile(t, filepath.Join(dir, "fleet.yaml"), "", 0o600)
	keepInstall("", []byte("client: {name: Other}"))
	code, yaml := 200, "client: {name: Wrong}"
	c := &hosts.Conn{Base: namedFleetd(t, &code, &yaml)} // loopback
	custom := filepath.Join(dir, "customize.yaml")
	check := func(want string) {
		t.Helper()
		if got := shownName(c); got != want {
			t.Errorf("name %q, want %q", got, want)
		}
		if got := refreshName(context.Background(), c); got != want {
			t.Errorf("refreshed to %q, want %q", got, want)
		}
	}
	check("KARMAX")
	putFile(t, custom, "client:\n  name: Nyx\n", 0o600)
	check("Nyx")
	putFile(t, custom, "client: [", 0o600)
	check("KARMAX")
	if got := shownName(&hosts.Conn{Base: "http://192.0.2.10:7878", Tailnet: netA}); got != "KARMAX" {
		t.Errorf("a fleet elsewhere: %q", got)
	}
}
