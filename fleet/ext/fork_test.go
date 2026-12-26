package ext_test

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fork is a module of its own beside this one: testdata/fork builds both
// programs through its go.work, and its fleetd serves its extension.
func TestAForkBuildsAndServesItsExtension(t *testing.T) {
	if testing.Short() {
		t.Skip("builds two programs")
	}
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", dir+string(filepath.Separator), "./cmd/fleetctl", "./cmd/fleetd")
	build.Dir = filepath.Join("testdata", "fork")
	build.Env = append(os.Environ(), "GOWORK=", "GOFLAGS=") // its own go.work, whatever ours is
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	addr, relay := freeAddr(t), freeAddr(t)
	conf := write("fleet.yaml", fmt.Sprintf(`home: %s
env_file: %s
state_dir: %s
listen: %s
relay_listen: %s
hosts: {here: {exec: ["false"]}}
orchestrator: {host: here, token_env: ORCH}
agents:
  agent-01: {host: here, token_env: A1}
karmax: {notify: false}
host_files: {lan_listen: "off"}
`, dir, filepath.Join(dir, "env"), dir, addr, relay))
	write("env", "FLEET_TOKEN=full\nFLEET_RELAY_TOKEN=relay\nORCH=o\nA1=a\n")
	run := func(args ...string) *exec.Cmd {
		c := exec.Command(filepath.Join(dir, "fleetd"), append([]string{"-config", conf}, args...)...)
		// Nothing of a fleet that this test may run in, and no way out to the
		// network for its made-up accounts.
		c.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1", "NO_PROXY="}
		return c
	}

	write("customize.yaml", "extensions:\n  releases:\n    name: [v1]\n")
	if out, err := run("-check").CombinedOutput(); err == nil || !strings.Contains(string(out), "line 3: field name not found") {
		t.Fatalf("-check of a mistyped key: %v\n%s", err, out)
	}
	write("customize.yaml", `groups:
  crew: {logins: [ada@example.com], allow: [{api: releases.view}]}
extensions:
  releases: {names: [v1.4, v1.5]}
`)
	if out, err := run("-check").CombinedOutput(); err != nil {
		t.Fatalf("-check: %v\n%s", err, out)
	}

	log, err := os.Create(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	d := run()
	d.Stdout, d.Stderr = log, log
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Process.Kill(); _ = d.Wait() }()
	for path, want := range map[string]string{
		"/v1/x":                `"name":"releases"`,
		"/v1/x/releases/board": `{"for":"","names":["v1.4","v1.5"]}`,
	} {
		var got string
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end) && !strings.Contains(got, want); time.Sleep(100 * time.Millisecond) {
			got = get("http://"+addr+path, "full")
		}
		if !strings.Contains(got, want) {
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("%s: %s\n%s", path, got, b)
		}
	}
}

func get(url, token string) string {
	r, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err.Error()
	}
	r.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		return err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}
