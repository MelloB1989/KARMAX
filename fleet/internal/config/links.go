package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// HostLink is how fleetd reaches a host and its code: by default docker over
// the host's exec and code on a shared filesystem, or (link: ssh) everything
// over one outbound ssh connection fleetd keeps, with (code: mirror) a git
// mirror of each repo there.
type HostLink struct {
	// Link is lan (the default) or ssh.
	Link string `yaml:"link"`
	// Code is shared (the default: the code dir is the same filesystem) or mirror.
	Code string   `yaml:"code"`
	SSH  *HostSSH `yaml:"ssh"`
}

// HostSSH is the ssh connection fleetd keeps to a host with link: ssh.
type HostSSH struct {
	// Target is user@host.
	Target   string `yaml:"target"`
	Identity string `yaml:"identity"`
	Port     int    `yaml:"port"`
	// Bind is the address on that host the forwards of fleetd's ports listen
	// on: one its containers reach, never a public one. Default 172.17.0.1,
	// the docker bridge gateway (sshd needs GatewayPorts clientspecified).
	Bind string `yaml:"bind"`
	// DockerSocket is the docker engine's socket on that host.
	DockerSocket string `yaml:"docker_socket"`
	// ForwardAPI forwards fleetd's full-scope API too; the relay and OTLP
	// listeners always are.
	ForwardAPI bool `yaml:"forward_api"`
	// MirrorDir holds the bare mirrors on that host, outside the code dir the
	// containers mount; default /srv/fleet/mirror.
	MirrorDir string `yaml:"mirror_dir"`
	// CodeUser owns the mirrors and runs every git that touches them (sudo -n
	// -u); never the ssh user, the agents' user or root.
	CodeUser string `yaml:"code_user"`
	// AgentUser is the agents' user (the fleet image's uid), which owns the
	// checkouts under code: fleetd runs git there only as it.
	AgentUser string `yaml:"agent_user"`
	// HostKey pins the host's ssh key ("ssh-ed25519 AAAA…", a host_key: line
	// fleet-gcp up prints); required unless TrustFirstUse.
	HostKey string `yaml:"host_key"`
	// TrustFirstUse, without HostKey, keeps the first key the host shows.
	TrustFirstUse bool `yaml:"trust_first_use"`
}

// Sync is how fleetd keeps the code mirrors on code: mirror hosts current.
type Sync struct {
	// Repos are the repos under code kept in sync; empty is every repo a task names. When set, it is also the only
	// repos that ever go to a mirror host: a task, follow-up or sync that names another is refused.
	Repos []string `yaml:"repos"`
	// Branches are the branches of a repo that go to a mirror host, as patterns on the branch name: path.Match's, or
	// "<prefix>/**" for every branch under prefix. Empty: every branch of origin. Either way the base and the branches
	// open tasks start from go too, and a local branch that is on no remote goes only as one of those or by a pattern.
	Branches []string `yaml:"branches"`
	// Every is the background sync period; default 2m.
	Every time.Duration `yaml:"every"`
	// Fresh fetches a repo's base from its source before a task on it is handed out; on unless set false.
	Fresh *bool `yaml:"fresh"`
	// Source is where a repo is fetched from: an ssh://, user@host:path or https:// address with {repo} for its name.
	// Sources are the exceptions, by the repo's directory name under code.
	Source  string            `yaml:"source"`
	Sources map[string]string `yaml:"sources"`
}

// Mirrored reports whether repo may go to a mirror host: sync.repos lists it, or there is no such list.
func (s Sync) Mirrored(repo string) bool { return len(s.Repos) == 0 || slices.Contains(s.Repos, repo) }

// Freshens reports whether repos are fetched before a task on them is handed out.
func (s Sync) Freshens() bool { return s.Fresh == nil || *s.Fresh }

// SourceOf is the address fleet.yaml gives repo, "" for none.
func (s Sync) SourceOf(repo string) string {
	if u, ok := s.Sources[repo]; ok {
		return u
	}
	return strings.ReplaceAll(s.Source, "{repo}", repo)
}

// Forward is one port of fleetd's that a link carries onto its host.
type Forward struct {
	Bind string // address:port on the host's side
	To   string // fleetd's local address
}

// SSHLink reports whether fleetd reaches the host over its own ssh link.
func (h Host) SSHLink() bool { return h.Link == "ssh" }

// Mirror reports whether the host keeps its code in git mirrors.
func (h Host) Mirror() bool { return h.Code == "mirror" }

// sunPath is the longest unix socket path every platform takes (macOS's
// sun_path is 104 bytes), less the suffix ssh adds while it binds one.
const sunPath = 104 - 1 - 20

// LinkDir holds a host link's control and docker sockets: under the state
// dir, or a short hashed dir in /tmp when that path is too long for a socket.
func (c *Config) LinkDir(host string) string {
	d := filepath.Join(c.StateDir, "links", host)
	if len(filepath.Join(d, "docker.sock")) <= sunPath {
		return d
	}
	h := sha256.Sum256([]byte(d))
	return filepath.Join("/tmp", "fleetd-"+hex.EncodeToString(h[:6]))
}

// KnownHostsFile is fleetd's own known_hosts for a host's link, under the state dir.
func (c *Config) KnownHostsFile(host string) string {
	return filepath.Join(c.StateDir, "links", host+".known_hosts")
}

// LinksFile is where fleetd remembers the repos each mirror host keeps.
func (c *Config) LinksFile() string { return filepath.Join(c.StateDir, "links", "repos.json") }

// Forwards are the ports a host's link carries: relay, OTLP and, when asked, the API.
func (c *Config) Forwards(host string) []Forward {
	h := c.Hosts[host]
	if !h.SSHLink() || h.SSH == nil {
		return nil
	}
	var out []Forward
	for _, l := range []struct {
		addr string
		on   bool
	}{{c.RelayListen, true}, {c.OTLPListen, true}, {c.Listen, h.SSH.ForwardAPI}} {
		if l.addr == "" || !l.on {
			continue
		}
		to, port, ok := localAddr(l.addr)
		if !ok {
			continue
		}
		out = append(out, Forward{Bind: net.JoinHostPort(h.SSH.Bind, port), To: to})
	}
	return out
}

// localAddr is where fleetd answers a listen address from its own machine.
func localAddr(listen string) (addr, port string, ok bool) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil || port == "" {
		return "", "", false
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), port, true
}

func (c *Config) linkDefaults() {
	if c.Sync.Every == 0 {
		c.Sync.Every = 2 * time.Minute
	}
	for name, h := range c.Hosts {
		if !h.SSHLink() || h.SSH == nil {
			continue
		}
		s := *h.SSH
		if s.Port == 0 {
			s.Port = 22
		}
		if s.Bind == "" {
			s.Bind = "172.17.0.1"
		}
		if s.DockerSocket == "" {
			s.DockerSocket = "/var/run/docker.sock"
		}
		if s.MirrorDir == "" {
			s.MirrorDir = "/srv/fleet/mirror"
		}
		if s.Identity != "" {
			s.Identity = expand(s.Identity, c.Home)
		}
		h.SSH = &s
		if len(h.Exec) == 0 {
			h.Exec = []string{"docker", "-H", "unix://" + filepath.Join(c.LinkDir(name), "docker.sock")}
		}
		if h.FleetdURL == "" {
			h.FleetdURL = forwardURL(s.Bind, c.RelayListen)
		}
		if h.OTLPURL == "" {
			h.OTLPURL = forwardURL(s.Bind, c.OTLPListen)
		}
		c.Hosts[name] = h
	}
}

// forwardURL is the URL a host's containers reach a forwarded listener at.
func forwardURL(bind, listen string) string {
	_, port, ok := localAddr(listen)
	if !ok {
		return ""
	}
	return "http://" + net.JoinHostPort(bind, port)
}

var sshTarget = regexp.MustCompile(`^(?:[a-z_][a-z0-9_.-]*@)?[A-Za-z0-9][A-Za-z0-9.-]*$`)

var userName = regexp.MustCompile(`^[a-z_][a-z0-9_-]*$`)

// sshUser is the user ssh logs in as for target: its user@, else fleetd's own.
func sshUser(target string) string {
	if u, _, ok := strings.Cut(target, "@"); ok {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

// ParseHostKey is a host key as "type base64", from a line that may carry a
// host name before it and a comment after.
func ParseHostKey(line string) (string, error) {
	f := strings.Fields(line)
	for i := 0; i+1 < len(f); i++ {
		if !hostKeyType.MatchString(f[i]) {
			continue
		}
		if _, err := base64.StdEncoding.DecodeString(f[i+1]); err != nil {
			break
		}
		return f[i] + " " + f[i+1], nil
	}
	return "", fmt.Errorf("want \"ssh-ed25519 AAAA…\" (a key type and its base64)")
}

var hostKeyType = regexp.MustCompile(`^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-nistp(256|384|521)|sk-[a-z0-9@.-]+)$`)

// within reports whether path p is dir or under it.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (c *Config) linkValidate() error {
	for _, name := range c.HostNames() {
		h := c.Hosts[name]
		switch h.Link {
		case "", "lan", "ssh":
		default:
			return fmt.Errorf("host %q: link %q: want lan or ssh", name, h.Link)
		}
		switch h.Code {
		case "", "shared", "mirror":
		default:
			return fmt.Errorf("host %q: code %q: want shared or mirror", name, h.Code)
		}
		if h.Mirror() && !h.SSHLink() {
			return fmt.Errorf("host %q: code: mirror needs link: ssh", name)
		}
		if !h.SSHLink() {
			if h.SSH != nil {
				return fmt.Errorf("host %q: ssh is set but link is not ssh", name)
			}
			continue
		}
		if name == c.Orchestrator.Host {
			return fmt.Errorf("host %q: link: ssh on the orchestrator's host: fleetd runs there", name)
		}
		s := h.SSH
		if s == nil || s.Target == "" {
			return fmt.Errorf("host %q: link: ssh needs ssh.target (user@host)", name)
		}
		if !sshTarget.MatchString(s.Target) {
			return fmt.Errorf("host %q: ssh.target %q: want user@host", name, s.Target)
		}
		if s.HostKey != "" {
			if _, err := ParseHostKey(s.HostKey); err != nil {
				return fmt.Errorf("host %q: ssh.host_key: %w", name, err)
			}
		} else if !s.TrustFirstUse {
			return fmt.Errorf("host %q: link: ssh needs ssh.host_key (a host_key: line fleet-gcp up prints), or trust_first_use: true to keep the first key the host shows", name)
		}
		if s.Port < 1 || s.Port > 65535 {
			return fmt.Errorf("host %q: ssh.port %d: want 1 to 65535", name, s.Port)
		}
		if s.Identity != "" && !filepath.IsAbs(s.Identity) {
			return fmt.Errorf("host %q: ssh.identity %q: want an absolute path or ~/…", name, s.Identity)
		}
		ip := net.ParseIP(s.Bind)
		if ip == nil || ip.IsUnspecified() {
			return fmt.Errorf("host %q: ssh.bind %q: want the one address its containers reach (e.g. the docker bridge gateway), never 0.0.0.0", name, s.Bind)
		}
		if !filepath.IsAbs(s.DockerSocket) {
			return fmt.Errorf("host %q: ssh.docker_socket %q: want an absolute path", name, s.DockerSocket)
		}
		if c.RelayListen == "" {
			return fmt.Errorf("host %q: link: ssh forwards relay_listen, which is not set", name)
		}
		if !h.Mirror() {
			continue
		}
		m := filepath.Clean(s.MirrorDir)
		if !filepath.IsAbs(m) || m == "/" {
			return fmt.Errorf("host %q: ssh.mirror_dir %q: want an absolute path", name, s.MirrorDir)
		}
		if within(m, c.Code) || within(c.Code, m) {
			return fmt.Errorf("host %q: ssh.mirror_dir %q: want it outside code (%s), which the containers mount", name, s.MirrorDir, c.Code)
		}
		if !userName.MatchString(s.CodeUser) {
			return fmt.Errorf("host %q: code: mirror needs ssh.code_user, the user that owns the checkouts (not the ssh user)", name)
		}
		if !userName.MatchString(s.AgentUser) {
			return fmt.Errorf("host %q: code: mirror needs ssh.agent_user, the agents' user that owns the checkouts", name)
		}
		su := sshUser(s.Target)
		for _, u := range []struct{ key, name string }{{"code_user", s.CodeUser}, {"agent_user", s.AgentUser}} {
			switch u.name {
			case "root":
				return fmt.Errorf("host %q: ssh.%s is root: give it a user of its own", name, u.key)
			case su:
				return fmt.Errorf("host %q: ssh.%s %q is the ssh user: give the ssh user its own uid", name, u.key, u.name)
			}
		}
		if s.CodeUser == s.AgentUser {
			return fmt.Errorf("host %q: ssh.code_user %q is the agents' user: the mirrors need a user agents cannot act as", name, s.CodeUser)
		}
	}
	if c.Sync.Every < 10*time.Second {
		return fmt.Errorf("sync: every %s: want at least 10s", c.Sync.Every)
	}
	if s := c.Sync.Source; s != "" {
		if _, err := safegit.URLProtocol(c.Sync.SourceOf("repo")); err != nil {
			return fmt.Errorf("sync: source: %w", err)
		}
		if !strings.Contains(s, "{repo}") {
			return errors.New("sync: source: want {repo} where the repo's name goes; one repo's address goes under sources")
		}
	}
	for r, u := range c.Sync.Sources {
		if _, err := safegit.URLProtocol(u); err != nil {
			return fmt.Errorf("sync: sources: %s: %w", r, err)
		}
	}
	for _, r := range c.Sync.Repos {
		if !repoName.MatchString(r) || r == ".mirror" {
			return fmt.Errorf("sync: repos: %q: want a directory name under code", r)
		}
	}
	for _, b := range c.Sync.Branches {
		if _, err := path.Match(strings.TrimSuffix(b, "/**"), ""); err != nil || b == "" {
			return fmt.Errorf("sync: branches: %q: want a pattern like release-* or team/**", b)
		}
	}
	return nil
}

// MirrorHosts are the hosts with code: mirror, sorted.
func (c *Config) MirrorHosts() []string {
	var out []string
	for _, n := range c.HostNames() {
		if c.Hosts[n].Mirror() {
			out = append(out, n)
		}
	}
	return out
}

// SSHPort is the link's port as ssh's -p wants it.
func (s HostSSH) SSHPort() string { return strconv.Itoa(s.Port) }
