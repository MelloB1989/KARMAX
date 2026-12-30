// Package render turns fleet.yaml and the env file into what Docker runs:
// one 0600 env file per container (its own token, nothing else's), one
// compose file per host, and each agent's CLAUDE.md.
//
// Tokens go only into the env files, which are refused a directory anyone
// but you can read. They are never in a compose file, an image or argv.
package render

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"text/template"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

//go:embed brief.md.tmpl
var briefTmpl string

//go:embed orchestrator.md.tmpl
var orchTmpl string

//go:embed sandbox.md.tmpl
var sandboxTmpl string

var (
	brief        = template.Must(template.New("brief").Parse(briefTmpl))
	orchBrief    = template.Must(template.New("orchestrator").Parse(orchTmpl))
	sandboxBrief = template.Must(template.New("sandbox").Parse(sandboxTmpl))
)

// OrchestratorBrief is the fleet's paragraph for the orchestrator.
func OrchestratorBrief(c *config.Config) (string, error) {
	type row struct {
		Name, Host, Models string
		Local              bool
		Slots              int
	}
	var rows []row
	for _, n := range c.AgentNames() {
		a := c.Agents[n]
		rows = append(rows, row{Name: n, Host: a.Host, Models: strings.Join(a.Models, ", "), Local: a.Host == c.Orchestrator.Host, Slots: max(a.Slots, 1)})
	}
	var b strings.Builder
	err := orchBrief.Execute(&b, map[string]any{"Agents": rows, "Report": c.Orchestrator.Report, "Name": c.Orchestrator.Name,
		"BuildHost": buildHost(c.Build.DockerHost)})
	return b.String(), err
}

// OrchestratorBriefPath is where the orchestrator's session reads the fleet's
// paragraph: .claude/CLAUDE.md in its workdir, beside the CLAUDE.md the
// session owns. KARMAX names that workdir agent_<id>, every character that
// is not a letter or digit made an underscore.
func OrchestratorBriefPath(c *config.Config) string {
	if c.Orchestrator.KarmaxAgent == "" {
		return ""
	}
	key := []byte("agent:" + c.Orchestrator.KarmaxAgent)
	for i, ch := range key {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9') {
			key[i] = '_'
		}
	}
	return filepath.Join(c.Home, ".karmax", "sessions", string(key), ".claude", "CLAUDE.md")
}

// Brief renders an agent's CLAUDE.md.
func Brief(c *config.Config, name string) (string, error) {
	a, ok := c.Agents[name]
	if !ok {
		return "", fmt.Errorf("no agent %q", name)
	}
	if a.Sandbox {
		var b strings.Builder
		err := sandboxBrief.Execute(&b, map[string]any{"Agent": name, "Host": a.Host, "Slots": max(a.Slots, 1), "Voice": a.Voice})
		return b.String(), err
	}
	var local, remote []string
	for _, n := range c.AgentNames() {
		// A sandbox is no peer: it hears from its guest only.
		if n == name || c.Agents[n].Sandbox {
			continue
		}
		if c.Agents[n].Host == a.Host {
			local = append(local, n)
		} else {
			remote = append(remote, n)
		}
	}
	var b strings.Builder
	err := brief.Execute(&b, map[string]any{
		"Agent": name, "Host": a.Host, "Code": c.Code, "Orchestrator": c.Orchestrator.Name,
		"OrchestratorLocal": !c.Orchestrator.None && c.Orchestrator.Host == a.Host, "Local": local, "Remote": remote,
		"BuildHost": buildHost(c.Build.DockerHost), "GitHubOwners": c.GitHub.OwnerNames(),
		"GitHubPackages": c.GitHub.PackagesTokenEnv != "", "Slots": max(a.Slots, 1), "Voice": a.Voice,
		"Karmax": c.KarmaxOn(a.Host),
	})
	return b.String(), err
}

// voiceEnv tells agent-run a voice that is not the default: the default's
// compose file stays as it was, so nothing is recreated for it.
func voiceEnv(env map[string]string, a config.Agent) {
	if a.Voice != "" && a.Voice != config.VoiceMegacave {
		env["FLEET_VOICE"] = a.Voice
	}
}

// buildHost is the machine in a DOCKER_HOST like ssh://user@host:port.
func buildHost(dockerHost string) string {
	h := strings.TrimPrefix(dockerHost, "ssh://")
	if i := strings.LastIndex(h, "@"); i >= 0 {
		h = h[i+1:]
	}
	if i := strings.Index(h, ":"); i >= 0 {
		h = h[:i]
	}
	return h
}

// Render writes everything under dir.
func Render(c *config.Config, env map[string]string, dir string) error {
	if err := privateDir(dir); err != nil {
		return err
	}
	if err := privateDir(filepath.Join(dir, "agents")); err != nil {
		return err
	}
	var need []string
	if !c.Orchestrator.Native {
		need = append(need, c.Orchestrator.TokenEnv)
	}
	for _, n := range c.AgentNames() {
		if !c.Agents[n].LeftOut {
			need = append(need, c.Agents[n].TokenEnv)
		}
	}
	if c.Build.DockerHost != "" {
		need = append(need, c.Build.KeyEnv)
	}
	if c.GitHub.TokenEnv != "" {
		need = append(need, c.GitHub.TokenEnv)
	}
	for _, o := range c.GitHub.OwnerNames() {
		need = append(need, c.GitHub.Owners[o])
	}
	if c.GitHub.PackagesTokenEnv != "" {
		need = append(need, c.GitHub.PackagesTokenEnv)
	}
	if c.Console != nil {
		need = append(need, c.Console.TokenEnv)
	}
	var missing []string
	for _, k := range need {
		if strings.TrimSpace(env[k]) == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the env file %s lacks %s (run `claude setup-token` while logged into each subscription)",
			c.EnvFile, strings.Join(missing, ", "))
	}

	for _, n := range c.AgentNames() {
		if c.Agents[n].LeftOut { // the login it had is not kept
			if err := os.Remove(filepath.Join(dir, "agents", n+".env")); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if c.Agents[n].Sandbox {
			if err := writeEnv(filepath.Join(dir, "agents", n+".env"), sandboxEnv(c, env, n)); err != nil {
				return err
			}
			continue
		}
		kv := map[string]string{
			"CLAUDE_CODE_OAUTH_TOKEN": env[c.Agents[n].TokenEnv],
			"FLEET_TOKEN":             env[c.RelayTokenEnv],
			// Says which agent this is (identity): the relay token cannot.
			"FLEET_AGENT_KEY": identity.Key(env[c.TokenEnv], n),
		}
		// The telemetry receiver takes the relay token; the header holds a
		// secret, so it lives here and not in the compose file.
		if c.Hosts[c.Agents[n].Host].OTLPURL != "" && env[c.RelayTokenEnv] != "" {
			kv["OTEL_EXPORTER_OTLP_HEADERS"] = "Authorization=Bearer%20" + env[c.RelayTokenEnv]
		}
		if c.Build.DockerHost != "" && c.Secrets.BuildKeyForAgents() {
			kv["FLEET_BUILD_KEY"] = env[c.Build.KeyEnv]
		}
		if c.GitHub.TokenEnv != "" {
			kv["GH_TOKEN"] = env[c.GitHub.TokenEnv]
		}
		for _, o := range c.GitHub.OwnerNames() {
			kv[config.OwnerTokenVar(o)] = env[c.GitHub.Owners[o]]
		}
		if c.GitHub.PackagesTokenEnv != "" {
			kv["GITHUB_TOKEN"] = env[c.GitHub.PackagesTokenEnv]
		}
		if err := writeEnv(filepath.Join(dir, "agents", n+".env"), kv); err != nil {
			return err
		}
	}
	if !c.Orchestrator.Native {
		if err := writeEnv(filepath.Join(dir, "agents", c.Orchestrator.Container+".env"), map[string]string{
			"CLAUDE_CODE_OAUTH_TOKEN": env[c.Orchestrator.TokenEnv],
			"FLEET_TOKEN":             env[c.TokenEnv],
			"KARMAX_API_TOKEN":        env["KARMAX_API_TOKEN"],
		}); err != nil {
			return err
		}
	}

	if p := OrchestratorBriefPath(c); p != "" {
		b, err := OrchestratorBrief(c)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			return err
		}
	}

	if err := writeConsole(c, env, dir); err != nil {
		return err
	}

	for _, h := range c.HostNames() {
		if err := writeSandboxNet(c, h, dir); err != nil {
			return err
		}
		file := filepath.Join(dir, "compose."+h+".yaml")
		if !Runs(c, h) {
			// Nothing to run there: no file, and none left from an earlier
			// render for `fleetctl up` to start.
			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		doc, err := Compose(c, h, dir)
		if err != nil {
			return err
		}
		if err := os.WriteFile(file, doc, 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, StampFile), []byte(Stamp()+"\n"), 0o600)
}

// LeftOutProfile is the compose profile of an agent without a login (config.Agent.LeftOut).
const LeftOutProfile = "left-out"

// StampFile, in a render dir, holds the Stamp of the fleetctl that rendered it.
const StampFile = "fleetctl.stamp"

// Stamp names this build and its templates, so a render made by another
// fleetctl is told apart.
func Stamp() string {
	build := "unknown"
	if bi, ok := debug.ReadBuildInfo(); ok {
		build = bi.Main.Version
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" || s.Key == "vcs.modified" {
				build += " " + s.Key + "=" + s.Value
			}
		}
	}
	h := sha256.New()
	for _, t := range []string{briefTmpl, orchTmpl, sandboxTmpl, sandboxNetTmpl, sandboxUnitTmpl} {
		fmt.Fprintf(h, "%d:%s", len(t), t)
	}
	return fmt.Sprintf("%s templates=%x", build, h.Sum(nil)[:8])
}

// privateDir makes dir 0700, refusing one that others can already read.
func privateDir(dir string) error {
	st, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return os.MkdirAll(dir, 0o700)
	}
	if err != nil {
		return err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is readable by others (%v); tokens are rendered only into a 0700 directory — chmod 700 it", dir, st.Mode().Perm())
	}
	return nil
}

func writeEnv(path string, kv map[string]string) error {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# Rendered by fleetctl render. Secrets: keep 0600.\n")
	for _, k := range keys {
		if kv[k] == "" {
			continue
		}
		if strings.ContainsAny(kv[k], "\n\r") {
			return fmt.Errorf("%s: %s has a newline", path, k)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, kv[k])
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type service struct {
	Image         string            `yaml:"image"`
	ContainerName string            `yaml:"container_name"`
	Hostname      string            `yaml:"hostname,omitempty"`
	PID           string            `yaml:"pid,omitempty"`
	DependsOn     []string          `yaml:"depends_on,omitempty"`
	Restart       string            `yaml:"restart"`
	Init          *bool             `yaml:"init,omitempty"`
	Entrypoint    []string          `yaml:"entrypoint,omitempty"`
	Command       []string          `yaml:"command,omitempty"`
	EnvFile       []string          `yaml:"env_file,omitempty"`
	Environment   map[string]string `yaml:"environment,omitempty"`
	ExtraHosts    []string          `yaml:"extra_hosts,omitempty"`
	Volumes       []string          `yaml:"volumes,omitempty"`
	Tmpfs         []string          `yaml:"tmpfs,omitempty"`
	CPUs          string            `yaml:"cpus,omitempty"`
	MemLimit      string            `yaml:"mem_limit,omitempty"`
	StopGrace     string            `yaml:"stop_grace_period,omitempty"`
	Networks      []string          `yaml:"networks,omitempty"`
	Profiles      []string          `yaml:"profiles,omitempty"`
}

type composeDoc struct {
	Name     string             `yaml:"name"`
	Services map[string]service `yaml:"services"`
	Volumes  map[string]any     `yaml:"volumes"`
	Networks map[string]any     `yaml:"networks,omitempty"`
}

// Runs reports whether a host has any container to run: an agent, or the
// orchestrator's karmax-brain.
func Runs(c *config.Config, host string) bool {
	return len(c.AgentsOn(host)) > 0 || (c.Orchestrator.Host == host && !c.Orchestrator.Native)
}

// Compose is one host's compose file: the anchor every container shares a
// PID namespace with, the host's agents, and on the orchestrator's host the
// karmax-brain container its harness sessions run in.
func Compose(c *config.Config, host, dir string) ([]byte, error) {
	h := c.Hosts[host]
	doc := composeDoc{Name: "fleet", Services: map[string]service{}, Volumes: map[string]any{
		"fleet-peers": map[string]any{}, "fleet-socks": map[string]any{},
	}}
	doc.Services["fleet-anchor"] = service{
		Image: c.Image, ContainerName: "fleet-anchor", Restart: "unless-stopped",
		Entrypoint: []string{"/usr/bin/tini", "--"}, Command: []string{"sleep", "infinity"},
	}
	shared := []string{
		c.Code + ":" + c.Code,
		"fleet-peers:" + c.Home + "/.claude/sessions",
		"fleet-socks:" + c.SockDir,
	}
	// What agents must not read (credentials kept beside the code) is
	// covered by an empty read-only tmpfs: the agent sees an empty directory.
	var hidden []string
	for _, p := range c.HideFromAgents {
		hidden = append(hidden, filepath.Join(c.Code, p)+":ro,size=4k,mode=755")
	}
	common := func(name string) map[string]string {
		e := map[string]string{
			"FLEET_HOST":      host,
			"FLEET_NAME":      name, // who fleetctl tell says a message is from
			"FLEET_CODE":      c.Code,
			"XDG_RUNTIME_DIR": c.SockDir,
			"HOME":            c.Home,
		}
		if h.FleetdURL != "" {
			e["FLEETD_URL"] = h.FleetdURL
		}
		if h.KarmaxURL != "" {
			e["KARMAX_API_URL"] = h.KarmaxURL
		}
		if h.OTLPURL != "" {
			e["CLAUDE_CODE_ENABLE_TELEMETRY"] = "1"
			e["OTEL_METRICS_EXPORTER"] = "otlp"
			e["OTEL_LOGS_EXPORTER"] = "otlp"
			e["OTEL_EXPORTER_OTLP_PROTOCOL"] = "http/json"
			e["OTEL_EXPORTER_OTLP_ENDPOINT"] = h.OTLPURL
			e["OTEL_RESOURCE_ATTRIBUTES"] = "fleet.agent=" + name + ",fleet.host=" + host
		}
		return e
	}
	for _, name := range c.AgentsOn(host) {
		a := c.Agents[name]
		if a.LeftOut {
			// Named, under a profile that nothing asks for: up neither makes it nor
			// takes its container for an orphan, which it would remove.
			doc.Services[name] = service{Image: c.Image, ContainerName: a.Container, Restart: "unless-stopped", Profiles: []string{LeftOutProfile}}
			doc.Volumes[name+"-home"], doc.Volumes[name+"-work"] = map[string]any{}, map[string]any{}
			if a.Sandbox {
				doc.Volumes[name+"-code"] = map[string]any{}
			}
			continue
		}
		b, err := Brief(c, name)
		if err != nil {
			return nil, err
		}
		if a.Sandbox {
			sandboxService(c, &doc, name, common(name), b, dir)
			continue
		}
		env := common(name)
		if !c.KarmaxOn(host) {
			delete(env, "KARMAX_API_URL") // hosts.<name>.karmax: false: its agents get no way to KARMAX
		}
		env["FLEET_AGENT"] = name
		env["FLEET_SLOTS"] = strconv.Itoa(max(a.Slots, 1)) // agent-run runs one session per slot
		env["FLEET_CLAUDE_MD"] = base64.StdEncoding.EncodeToString([]byte(b))
		voiceEnv(env, a)
		if c.Build.DockerHost != "" {
			env["DOCKER_HOST"], env["FLEET_BUILD_IMAGE"] = c.Build.DockerHost, c.Image
		}
		if len(c.GitHub.SSHAliases) > 0 {
			env["FLEET_GITHUB_SSH_ALIASES"] = strings.Join(c.GitHub.SSHAliases, " ")
		}
		// Which owners have their own token; the tokens are in the env file.
		if len(c.GitHub.Owners) > 0 {
			env["FLEET_GITHUB_OWNERS"] = strings.Join(c.GitHub.OwnerNames(), " ")
		}
		if c.Git.Name != "" {
			who := c.Git.Name + " (" + name + ")"
			env["GIT_AUTHOR_NAME"], env["GIT_COMMITTER_NAME"] = who, who
		}
		if c.Git.Email != "" {
			env["GIT_AUTHOR_EMAIL"], env["GIT_COMMITTER_EMAIL"] = c.Git.Email, c.Git.Email
		}
		env["FLEET_MODEL"] = cmp.Or(a.Model, config.BuiltInModel(a.Models))
		vols := append(append([]string{}, shared...), name+"-home:"+c.Home+"/.claude", name+"-work:/work")
		// A mirror host's checkouts fetch from the bare mirrors, read-only at their own path.
		if h.Mirror() && h.SSH != nil {
			vols = append(vols, h.SSH.MirrorDir+":"+h.SSH.MirrorDir+":ro")
			env["FLEET_MIRROR_DIR"] = h.SSH.MirrorDir
		}
		doc.Services[name] = service{
			Image: c.Image, ContainerName: a.Container, Hostname: name, PID: "service:fleet-anchor",
			DependsOn: []string{"fleet-anchor"}, Restart: "unless-stopped", StopGrace: "20s",
			EnvFile:     []string{filepath.Join(dir, "agents", name+".env")},
			Environment: env, ExtraHosts: []string{"host.docker.internal:host-gateway"},
			Volumes: vols, Tmpfs: hidden, CPUs: a.CPUs, MemLimit: a.Memory,
		}
		doc.Volumes[name+"-home"] = map[string]any{}
		doc.Volumes[name+"-work"] = map[string]any{}
	}
	if c.Orchestrator.Host == host && !c.Orchestrator.Native {
		o := c.Orchestrator
		karmax := filepath.Join(c.Home, ".karmax")
		doc.Services[o.Container] = service{
			Image: c.Image, ContainerName: o.Container, Hostname: o.Container, PID: "service:fleet-anchor",
			DependsOn: []string{"fleet-anchor"}, Restart: "unless-stopped",
			Entrypoint: []string{"/usr/bin/tini", "--"}, Command: []string{"sleep", "infinity"},
			EnvFile:     []string{filepath.Join(dir, "agents", o.Container+".env")},
			Environment: common(o.Name), ExtraHosts: []string{"host.docker.internal:host-gateway"},
			// The harness runs `docker exec -w <workdir>`: the sessions root is
			// mounted at its own path, and the brief every session inherits
			// beside it, read-only.
			Volumes: append(append([]string{}, shared...),
				o.Container+"-home:"+c.Home+"/.claude",
				karmax+"/sessions:"+karmax+"/sessions",
				karmax+"/CLAUDE.md:"+karmax+"/CLAUDE.md:ro"),
		}
		doc.Volumes[o.Container+"-home"] = map[string]any{}
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return append([]byte("# Rendered by fleetctl render from fleet.yaml — edit that, not this.\n"), out...), nil
}
