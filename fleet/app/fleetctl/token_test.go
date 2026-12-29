package fleetctl

import (
	"os"
	"path/filepath"
	"testing"
)

// A token in the environment, or in the file it names, is the only one: fleetctl never reads the env file's full token then.
func TestATokenInTheEnvironmentNeverFallsBackToTheEnvFile(t *testing.T) {
	dir := t.TempDir()
	yml := "home: /home/op\nimage: img:2\nstate_dir: " + dir + "\nenv_file: " + dir + "/env\nlisten: 127.0.0.1:7878\n" +
		"hosts:\n  h1: {exec: [docker]}\norchestrator: {host: h1, native: true}\nagents:\n  agent-01: {host: h1, token_env: T1}\n"
	_ = os.WriteFile(filepath.Join(dir, "fleet.yaml"), []byte(yml), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "env"), []byte("FLEET_TOKEN=the-full-token\n"), 0o600)
	lead := filepath.Join(dir, "shop.token")
	_ = os.WriteFile(lead, []byte("a-lead-token\n"), 0o600)
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "fleet.yaml"))
	t.Setenv("FLEETD_URL", "")
	t.Setenv("FLEET_AGENT_KEY", "")
	t.Setenv("FLEET_SANDBOX_KEY", "")
	t.Setenv("FLEET_TOKEN", "") // each is put back as it was when the test ends; unset below
	t.Setenv("FLEET_TOKEN_FILE", "")
	for _, c := range []struct {
		name      string
		env       map[string]string
		want, url string
	}{
		{"file", map[string]string{"FLEET_TOKEN_FILE": lead}, "a-lead-token", "http://127.0.0.1:7878"},
		{"set empty", map[string]string{"FLEET_TOKEN": ""}, "", "http://127.0.0.1:7878"},
		{"empty file name", map[string]string{"FLEET_TOKEN_FILE": ""}, "", "http://127.0.0.1:7878"},
		{"token wins over its file", map[string]string{"FLEET_TOKEN": "given", "FLEET_TOKEN_FILE": lead}, "given", "http://127.0.0.1:7878"},
	} {
		t.Run(c.name, func(t *testing.T) {
			os.Unsetenv("FLEET_TOKEN")
			os.Unsetenv("FLEET_TOKEN_FILE")
			for k, v := range c.env {
				t.Setenv(k, v)
			}
			cl, err := newClient()
			if err != nil {
				t.Fatal(err)
			}
			if cl.Token != c.want || cl.Base != c.url {
				t.Fatalf("token %q base %q, want %q %q", cl.Token, cl.Base, c.want, c.url)
			}
		})
	}
	// With neither set, a fleet host's fleetctl takes the env file's.
	os.Unsetenv("FLEET_TOKEN")
	os.Unsetenv("FLEET_TOKEN_FILE")
	if cl, err := newClient(); err != nil || cl.Token != "the-full-token" {
		t.Fatalf("the fleet host's own: %+v %v", cl, err)
	}
	t.Setenv("FLEET_TOKEN_FILE", filepath.Join(dir, "gone"))
	if _, err := newClient(); err == nil {
		t.Fatal("a token file that is not there")
	}
}

// Only an address from fleet.yaml is asked who holds its port; FLEETD_URL's is used as it is.
func TestTheAddressFromFleetYAMLIsMarkedAsSuch(t *testing.T) {
	dir := t.TempDir()
	putFile(t, filepath.Join(dir, "fleet.yaml"), "home: /home/op\nimage: img:2\nstate_dir: "+dir+"\nenv_file: "+dir+"/env\nlisten: 127.0.0.1:7878\n"+
		"hosts:\n  h1: {exec: [docker]}\norchestrator: {host: h1, native: true}\nagents:\n  agent-01: {host: h1, token_env: T1}\n", 0o600)
	t.Setenv("FLEET_CONFIG", filepath.Join(dir, "fleet.yaml"))
	for _, k := range []string{"FLEET_AGENT_KEY", "FLEET_SANDBOX_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("FLEET_TOKEN", "made-up-token")
	for _, u := range []string{"", "http://127.0.0.1:7878"} {
		t.Setenv("FLEETD_URL", u)
		if c, err := newClient(); err != nil || c.Base != "http://127.0.0.1:7878" || c.Fleetd != (u == "") {
			t.Errorf("FLEETD_URL=%q: %+v, %v", u, c, err)
		}
	}
}
