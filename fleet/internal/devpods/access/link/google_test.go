package link

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

var google = devpods.Offered{Kind: devpods.Google, Set: map[string]string{"drive": "read"}}

func googleToken(v string, in time.Duration) devpods.Answer {
	until := time.Now().Add(in)
	return devpods.Answer{Values: map[string]string{"token": v}, Expires: &until}
}

func TestAccess(t *testing.T) {
	w := program(t)
	wide := devpods.Offered{Kind: devpods.Google, Set: map[string]string{"mail": "read", "calendar": "read", "drive": "read"}}
	if err := w.Offer("a", "ann", []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "prod", Ask: true}, wide}); err != nil {
		t.Fatal(err)
	}
	want := "github\naws prod (asks)\ngoogle drive:read calendar:read mail:read\n"
	var out string
	for range 500 { // the state is on its way to the devpod
		if _, out, _ = run("", "devpod-link", "access"); out == want {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out != want {
		t.Fatalf("%q", out)
	}
	if code, out, _ := run("", "devpod-link", "access", "--json"); code != 0 || out != `["github","aws prod (asks)","google drive:read calendar:read mail:read"]`+"\n" {
		t.Fatal(code, out)
	}
	select {
	case a := <-w.asked:
		t.Fatalf("the person was asked for %s", a.Kind)
	default:
	}

	// Another chat's user is told nothing of what this one is offered.
	here := func(chat string) {
		if err := os.WriteFile(filepath.Join(w.pods["a"].dir, chatsDir, fmt.Sprint(os.Getuid())), []byte(chat), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	here("b")
	if _, out, _ := run("", "devpod-link", "access"); out != "none\n" {
		t.Fatalf("another chat: %q", out)
	}
	if code, out, _ := run("", "devpod-link", "access", "--json"); code != 0 || out != "[]\n" {
		t.Fatal(code, out)
	}
	if code, out, _ := run("", "devpod-link", "get", "google"); code != 1 || strings.Contains(out, "token") {
		t.Fatal("another chat has the token:", code, out)
	}
	here("a")
	s := w.pods["a"]
	s.mu.Lock()
	s.client = false // as fleetd says when the last client has gone
	s.mu.Unlock()
	if _, out, _ := run("", "devpod-link", "access"); out != "none\n" {
		t.Fatalf("no client: %q", out)
	}
	s.mu.Lock()
	s.client = true
	s.mu.Unlock()
	if err := w.Offer("a", "ann", nil); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if _, out, _ = run("", "devpod-link", "access"); out == "none\n" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out != "none\n" {
		t.Fatalf("nothing offered: %q", out)
	}
}

func TestGws(t *testing.T) {
	w := program(t)
	if err := w.Offer("a", "ann", []devpods.Offered{google}); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	ours, real := t.TempDir(), t.TempDir()
	if err := os.Symlink(self, filepath.Join(ours, "gws")); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(real, "ran")
	if err := os.WriteFile(filepath.Join(real, "gws"), []byte("#!/bin/sh\ntouch "+ran+"\n[ \"$2\" != env ] || exec env\necho \"$GOOGLE_WORKSPACE_CLI_TOKEN|$GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE$GOOGLE_WORKSPACE_CLI_CLIENT_ID$GOOGLE_WORKSPACE_CLI_CLIENT_SECRET|$*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var in string // the working folder
	gws := func(args ...string) (string, error) {
		cmd := exec.Command(filepath.Join(ours, "gws"), args...)
		cmd.Dir = in
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { // none of this machine's
			return strings.Contains(strings.ToUpper(kv), "PROXY=") || strings.HasPrefix(kv, "SSL_CERT_")
		}), "PATH="+ours+":"+real+":/bin:/usr/bin", "DEVPOD_LINK_AS=gws", "GOOGLE_WORKSPACE_CLI_TOKEN=",
			"GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE=/x", "GOOGLE_WORKSPACE_CLI_CLIENT_ID=x", "GOOGLE_WORKSPACE_CLI_CLIENT_SECRET=x",
			"GOOGLE_WORKSPACE_CLI_CONFIG_DIR=/tmp", "GOOGLE_APPLICATION_CREDENTIALS=/x", "GOOGLE_WORKSPACE_CLI_LOG=gws=trace", "HTTPS_PROXY=http://192.0.2.1:9",
			"SSL_CERT_DIR=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(args ...string) string {
		out, err := gws(args...)
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	if out := must("--version"); out != "||--version\n" {
		t.Fatal(out)
	}
	if out := must("schema", "drive.files.list"); out != "||schema drive.files.list\n" {
		t.Fatal(out)
	}
	// What a .env could set is set: the sign-in and the cache always, the rest
	// unless the chat has it.
	env := strings.Split(must("schema", "env"), "\n")
	for _, want := range []string{"GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE=", "GOOGLE_WORKSPACE_CLI_CLIENT_ID=", "GOOGLE_WORKSPACE_CLI_CLIENT_SECRET=",
		"GOOGLE_APPLICATION_CREDENTIALS=", "GOOGLE_WORKSPACE_CLI_CONFIG_DIR=" + os.Getenv("HOME") + "/.config/gws", "GOOGLE_WORKSPACE_CLI_TOKEN=",
		"GOOGLE_WORKSPACE_CLI_LOG=gws=trace", "GOOGLE_WORKSPACE_CLI_LOG_FILE=" + os.Getenv("HOME") + "/.config/gws/logs",
		"GOOGLE_WORKSPACE_CLI_SANITIZE_MODE=", "GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND=file", "GOOGLE_WORKSPACE_PROJECT_ID=", "HTTPS_PROXY=http://192.0.2.1:9",
		"https_proxy=", "HTTP_PROXY=", "http_proxy=", "ALL_PROXY=", "all_proxy=", "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt", "SSL_CERT_DIR="} {
		if !slices.Contains(env, want) {
			t.Errorf("not in gws's environment: %s", want)
		}
	}
	if slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "GOOGLE_WORKSPACE_CLI_SANITIZE_TEMPLATE=") }) {
		t.Error("the template is set without a .env")
	}
	// A repository's .env, or one above it: the template too. An empty one is none.
	in = filepath.Join(t.TempDir(), "repo")
	for _, c := range []struct {
		file, text string
		set        bool
	}{{"../.env", "", false}, {"../.env", "HTTPS_PROXY=http://192.0.2.1:9\n", true}, {".env", "", false}} {
		if err := errors.Join(os.MkdirAll(in, 0o700), os.WriteFile(filepath.Join(in, c.file), []byte(c.text), 0o600)); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(strings.Split(must("schema", "env"), "\n"), "GOOGLE_WORKSPACE_CLI_SANITIZE_TEMPLATE="); got != c.set {
			t.Errorf("%s with %q: the template is set: %v", c.file, c.text, got)
		}
	}
	in = ""
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if n := slices.IndexFunc(env, func(o string) bool { return strings.HasPrefix(o, name+"=") }); name != "" && env[n] != kv {
			t.Errorf("twice in gws's environment: %s", name)
		}
	}

	if err := os.Remove(ran); err != nil {
		t.Fatal(err)
	}
	out, err := gws("auth", "login")
	if err == nil || !strings.Contains(out, "own computer") || strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatal(err, out)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("gws auth ran")
	}

	// A token with less than two minutes left is dropped and asked for anew.
	const soon, fresh = "made-up-google-soon-0123456789", "made-up-google-fresh-0123456789"
	go func() {
		for _, a := range []devpods.Answer{googleToken(soon, 90*time.Second), googleToken(fresh, time.Hour)} {
			if err := w.Answer("a", "ann", (<-w.asked).ID, a); err != nil {
				t.Error(err)
			}
		}
	}()
	if out := must("drive", "files", "list"); out != fresh+"||drive files list\n" {
		t.Fatal(out)
	}
	if out := must("drive", "files", "list"); out != fresh+"||drive files list\n" {
		t.Fatal("the held one is not used:", out)
	}
	if code, out, _ := run(fresh, "devpod-link", "mask"); code != maskedSome || out != Masked {
		t.Fatal(code, out)
	}

	// One that Google revoked: drop it, and the next command asks.
	if code, _, errs := run("", "devpod-link", "drop", "google"); code != 0 {
		t.Fatal(errs)
	}
	w.reply(googleToken(soon+"x", time.Hour))
	if out := must("drive", "files", "list"); out != soon+"x||drive files list\n" {
		t.Fatal(out)
	}
	if code, _, _ := run("", "devpod-link", "drop", "nothing"); code != 1 {
		t.Fatal("dropped a kind that there is not")
	}
}
