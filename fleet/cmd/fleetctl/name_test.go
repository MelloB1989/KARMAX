package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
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
