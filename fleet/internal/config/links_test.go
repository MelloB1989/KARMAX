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
    ssh: {target: fleet@runner-1.example.com, identity: ~/.ssh/fleet_runner, code_user: git, agent_user: agent,
      host_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'}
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
	if h.SSH.MirrorDir != "/srv/fleet/mirror" || h.SSH.CodeUser != "git" || h.SSH.AgentUser != "agent" {
		t.Errorf("mirror_dir %q code_user %q", h.SSH.MirrorDir, h.SSH.CodeUser)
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
		{"code_user: git", "code_user: git, mirror_dir: /home/op/code/.mirror", "outside code"},
		{"code_user: git", "code_user: git, mirror_dir: srv", "absolute path"},
		{", code_user: git", "", "ssh.code_user"},
		{", agent_user: agent", "", "ssh.agent_user"},
		{"code_user: git", "code_user: fleet", "own uid"},
		{"agent_user: agent", "agent_user: fleet", "own uid"},
		{"code_user: git", "code_user: root", "root"},
		{"agent_user: agent", "agent_user: root", "root"},
		{"code_user: git", "code_user: agent", "agents cannot act as"},
		{"AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl", "not*base64", "ssh.host_key"},
		{"agent_user: agent,\n      host_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'", "agent_user: agent", "trust_first_use: true"},
		{"repos: [KARMAX]", "every: 1s", "sync: every"},
		{"lan-1: {exec: [docker, --context, lan-1],", "lan-1: {exec: [docker, --context, lan-1], ssh: {target: x},", "link is not ssh"},
	} {
		_, err := Parse([]byte(strings.Replace(linkExample, tc.from, tc.to, 1)))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s → %s: err %v, want %q", tc.from, tc.to, err, tc.want)
		}
	}
}

// An unpinned host links only with trust_first_use set.
func TestLinkTrustFirstUse(t *testing.T) {
	y := strings.Replace(linkExample, "host_key: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl'", "trust_first_use: true", 1)
	c, err := Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Hosts["runner-1"].SSH; s.HostKey != "" || !s.TrustFirstUse {
		t.Errorf("ssh = %+v", s)
	}
}

// Without user@, ssh logs in as fleetd's own user: code_user may not be it.
func TestLinkDefaultSSHUser(t *testing.T) {
	me := sshUser("runner-1.example.com")
	if me == "" || me == "root" || me == "agent" {
		t.Skip("no usable user of our own")
	}
	y := strings.Replace(linkExample, "target: fleet@runner-1.example.com", "target: runner-1.example.com", 1)
	y = strings.Replace(y, "code_user: git", "code_user: "+me, 1)
	if _, err := Parse([]byte(y)); err == nil || !strings.Contains(err.Error(), "ssh user") {
		t.Errorf("code_user %q, ssh's default user: err = %v", me, err)
	}
}

func TestParseHostKey(t *testing.T) {
	const k = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"
	for _, tc := range []struct{ in, want string }{
		{k, k},
		{"runner-1.example.com " + k + " root@runner-1", k},
		{"[192.0.2.7]:2222 " + k, k},
		{"ssh-ed25519", ""},
		{"ssh-ed25519 ***", ""},
		{"AAAA ssh-ed25519", ""},
	} {
		got, err := ParseHostKey(tc.in)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("ParseHostKey(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestLinkOrchestratorHost(t *testing.T) {
	y := strings.Replace(linkExample, "orchestrator: {host: orch", "orchestrator: {host: runner-1", 1)
	if _, err := Parse([]byte(y)); err == nil || !strings.Contains(err.Error(), "orchestrator") {
		t.Errorf("err = %v", err)
	}
}

// plainYAML has no host on link: ssh.
const plainYAML = `
home: /home/op
relay_listen: 0.0.0.0:7879
otlp_listen: 127.0.0.1:4318
hosts:
  orch: {exec: [docker]}
  lan-1: {exec: [docker, --context, lan-1], fleetd_url: "http://192.0.2.10:7879", otlp_url: "http://192.0.2.10:4318"}
  lan-2: {exec: [ssh, build-1, docker]}
orchestrator: {host: orch, token_env: CLAUDE_TOKEN_KARMAX}
agents:
  agent-01: {host: lan-1, token_env: CLAUDE_TOKEN_AGENT_01}
  agent-02: {host: lan-2, token_env: CLAUDE_TOKEN_AGENT_02}
`

// A fleet.yaml without link, code or sync parses exactly as it did: the same
// exec prefixes, URLs and thresholds, and no link anywhere.
func TestNothingChangesWithoutLinks(t *testing.T) {
	c, err := Parse([]byte(plainYAML))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Host{
		"orch":  {Exec: []string{"docker"}},
		"lan-1": {Exec: []string{"docker", "--context", "lan-1"}, FleetdURL: "http://192.0.2.10:7879", OTLPURL: "http://192.0.2.10:4318"},
		"lan-2": {Exec: []string{"ssh", "build-1", "docker"}},
	}
	for name, w := range want {
		h := c.Hosts[name]
		if !slices.Equal(h.Exec, w.Exec) || h.FleetdURL != w.FleetdURL || h.OTLPURL != w.OTLPURL ||
			h.HostLink != (HostLink{}) || h.SSHLink() || h.Mirror() || c.Forwards(name) != nil {
			t.Errorf("%s = %+v, want %+v and no link", name, h, w)
		}
	}
	if len(c.MirrorHosts()) != 0 || len(c.Sync.Repos) != 0 {
		t.Errorf("mirrors %v, sync %+v", c.MirrorHosts(), c.Sync)
	}
	// Timing: the tick and every threshold are what the same file gave before links existed.
	base, err := Parse([]byte(plainYAML + "sync: {every: 5m}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Thresholds != base.Thresholds {
		t.Errorf("thresholds moved with sync: %+v vs %+v", c.Thresholds, base.Thresholds)
	}
}

func TestSyncSource(t *testing.T) {
	parse := func(sync string) (*Config, error) { return Parse([]byte(plainYAML + "sync: {" + sync + "}\n")) }
	c, err := parse(`source: "git@example.com:org/{repo}.git", sources: {shop: "https://example.com/old/store.git"}`)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := c.Sync.SourceOf("api"), c.Sync.SourceOf("shop"); a != "git@example.com:org/api.git" || b != "https://example.com/old/store.git" || !c.Sync.Freshens() {
		t.Errorf("sources %q %q, fresh %v", a, b, c.Sync.Freshens())
	}
	if c, err := parse("fresh: false"); err != nil || c.Sync.Freshens() || c.Sync.SourceOf("api") != "" {
		t.Errorf("fresh: false = %+v, %v", c, err)
	}
	for in, want := range map[string]string{
		`source: "git@example.com:org/one.git"`: "want {repo}",
		`source: "/srv/{repo}.git"`:             "sync: source",
		`sources: {shop: "file:///srv/s.git"}`:  "sync: sources: shop",
	} {
		if _, err := parse(in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}

func TestLinkDirFitsASocket(t *testing.T) {
	c := &Config{StateDir: "/home/op/.karmax/fleet"}
	if d := c.LinkDir("runner-1"); d != "/home/op/.karmax/fleet/links/runner-1" {
		t.Errorf("short state dir: %s", d)
	}
	c.StateDir = "/Users/op/Library/Application Support/a-rather-long-directory-name/karmax/fleet/state"
	d := c.LinkDir("runner-1")
	if len(d+"/docker.sock") > sunPath || !strings.HasPrefix(d, "/tmp/fleetd-") {
		t.Errorf("long state dir: %s (%d bytes)", d, len(d))
	}
	if d2 := (&Config{StateDir: c.StateDir}).LinkDir("runner-2"); d2 == d {
		t.Error("two hosts share a link dir")
	}
}

// sync.branches takes patterns; hosts.<name>.karmax defaults to true; sync.repos decides Mirrored.
func TestHostScopeConfig(t *testing.T) {
	t.Parallel()
	c, err := Parse([]byte("home: /h\nhosts: {a: {exec: [docker]}, b: {exec: [docker], karmax: false}}\norchestrator: {none: true}\nsync: {repos: [app], branches: [release-*, team/**]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !c.KarmaxOn("a") || c.KarmaxOn("b") || !c.KarmaxOn("gone") {
		t.Errorf("KarmaxOn a, b, gone = %v %v %v", c.KarmaxOn("a"), c.KarmaxOn("b"), c.KarmaxOn("gone"))
	}
	if !c.Sync.Mirrored("app") || c.Sync.Mirrored("other") || !(Sync{}).Mirrored("other") {
		t.Error("Mirrored")
	}
	if _, err := Parse([]byte("home: /h\nhosts: {a: {exec: [docker]}}\norchestrator: {none: true}\nsync: {branches: ['[']}\n")); err == nil || !strings.Contains(err.Error(), "sync: branches") {
		t.Errorf("a bad pattern: %v", err)
	}
}
