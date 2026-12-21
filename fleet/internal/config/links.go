package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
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
	// CodeUser owns the checkouts under code (the fleet image's user): fleetd
	// runs git there as it, through sudo -n -u, never as the ssh user.
	CodeUser string `yaml:"code_user"`
}

// Sync is how fleetd keeps the code mirrors on code: mirror hosts current.
type Sync struct {
	// Repos are the repos under code kept in sync; empty is every repo a task names.
	Repos []string `yaml:"repos"`
	// Every is the background sync period; default 2m.
	Every time.Duration `yaml:"every"`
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
		if u, _, ok := strings.Cut(s.Target, "@"); ok && u == s.CodeUser {
			return fmt.Errorf("host %q: ssh.code_user %q is the ssh user: give the ssh user its own uid", name, s.CodeUser)
		}
	}
	if c.Sync.Every < 10*time.Second {
		return fmt.Errorf("sync: every %s: want at least 10s", c.Sync.Every)
	}
	for _, r := range c.Sync.Repos {
		if !repoName.MatchString(r) || r == ".mirror" {
			return fmt.Errorf("sync: repos: %q: want a directory name under code", r)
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
