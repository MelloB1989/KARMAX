package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const linkExample = `
home: /home/op
relay_listen: 0.0.0.0:7879
otlp_listen: 127.0.0.1:4318
hosts:
  orch: {exec: [docker]}
  lan-1: {exec: [docker, --context, lan-1], fleetd_url: "http://192.0.2.10:7879"}
  runner-1:
    link: ssh
    code: mirror
    ssh: {target: fleet@runner-1.example.com, identity: ~/.ssh/fleet_runner}
orchestrator: {host: orch, token_env: CLAUDE_TOKEN_KARMAX}
agents:
  agent-01: {host: lan-1, token_env: CLAUDE_TOKEN_AGENT_01}
  agent-02: {host: runner-1, token_env: CLAUDE_TOKEN_AGENT_02}
sync:
  repos: [KARMAX]
`

func TestLinkDefaults(t *testing.T) {
	c, err := Parse([]byte(linkExample))
	if err != nil {
		t.Fatal(err)
	}
	h := c.Hosts["runner-1"]
	if !h.SSHLink() || !h.Mirror() || h.SSH.Port != 22 || h.SSH.Bind != "172.17.0.1" ||
		h.SSH.Identity != "/home/op/.ssh/fleet_runner" || h.SSH.DockerSocket != "/var/run/docker.sock" {
		t.Errorf("runner-1 = %+v ssh %+v", h, h.SSH)
	}
	if want := []string{"docker", "-H", "unix:///home/op/.karmax/fleet/links/runner-1/docker.sock"}; !slices.Equal(h.Exec, want) {
		t.Errorf("exec = %v, want %v", h.Exec, want)
	}
	if h.FleetdURL != "http://172.17.0.1:7879" || h.OTLPURL != "http://172.17.0.1:4318" {
		t.Errorf("urls: fleetd %q otlp %q", h.FleetdURL, h.OTLPURL)
	}
	lan := c.Hosts["lan-1"]
	if lan.SSHLink() || lan.Mirror() || lan.SSH != nil || lan.FleetdURL != "http://192.0.2.10:7879" {
		t.Errorf("lan-1 changed: %+v", lan)
	}
	if c.Sync.Every != 2*time.Minute || !slices.Equal(c.MirrorHosts(), []string{"runner-1"}) {
		t.Errorf("sync %+v mirrors %v", c.Sync, c.MirrorHosts())
	}
	want := []Forward{{Bind: "172.17.0.1:7879", To: "127.0.0.1:7879"}, {Bind: "172.17.0.1:4318", To: "127.0.0.1:4318"}}
	if got := c.Forwards("runner-1"); !slices.Equal(got, want) {
		t.Errorf("forwards = %v, want %v", got, want)
	}
	if c.Forwards("lan-1") != nil {
		t.Error("a lan host has forwards")
	}
}

func TestLinkForwardAPI(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(linkExample, "identity: ~/.ssh/fleet_runner", "forward_api: true, bind: 192.0.2.1", 1)))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Forwards("runner-1")
	if len(got) != 3 || got[2] != (Forward{Bind: "192.0.2.1:7878", To: "127.0.0.1:7878"}) {
		t.Errorf("forwards = %v", got)
	}
}

func TestLinkValidate(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{
		{"link: ssh\n", "exec: [docker]\n    link: wire\n", `link "wire"`},
		{"code: mirror", "code: nfs", `code "nfs"`},
		{"link: ssh\n", "exec: [docker]\n", "mirror needs link: ssh"},
		{"target: fleet@runner-1.example.com", "target: 'fleet@runner-1 -oProxyCommand=x'", "want user@host"},
		{"identity: ~/.ssh/fleet_runner", "identity: keys/runner", "absolute path"},
		{"identity: ~/.ssh/fleet_runner", "bind: 0.0.0.0", "never 0.0.0.0"},
		{"identity: ~/.ssh/fleet_runner", "port: 70000", "ssh.port"},
		{"relay_listen: 0.0.0.0:7879\n", "", "relay_listen"},
		{"repos: [KARMAX]", "repos: [../etc]", "sync: repos"},
		{"repos: [KARMAX]", "every: 1s", "sync: every"},
		{"lan-1: {exec: [docker, --context, lan-1],", "lan-1: {exec: [docker, --context, lan-1], ssh: {target: x},", "link is not ssh"},
	} {
		_, err := Parse([]byte(strings.Replace(linkExample, tc.from, tc.to, 1)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s → %s: err %v, want %q", tc.from, tc.to, err, tc.want)
		}
	}
}

func TestLinkOrchestratorHost(t *testing.T) {
	y := strings.Replace(linkExample, "orchestrator: {host: orch", "orchestrator: {host: runner-1", 1)
	if _, err := Parse([]byte(y)); err == nil || !strings.Contains(err.Error(), "orchestrator") {
		t.Errorf("err = %v", err)
	}
}
