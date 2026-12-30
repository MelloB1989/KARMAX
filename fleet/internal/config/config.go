// Package config reads fleet.yaml: which agents exist, where they run, whose
// subscription each one uses, and every threshold the reconciler acts on.
//
// It never holds a secret. An agent names the env var its token is in
// (token_env); the value lives only in the env file and the 0600 per-agent
// file rendered from it.
package config

import (
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/persona"
	"gopkg.in/yaml.v3"
)

// Config is fleet.yaml.
type Config struct {
	// Home is the HOME every container runs with — the operator's own, so
	// that Code and every absolute path under it is the same everywhere.
	Home string `yaml:"home"`
	// Code is the shared checkout root, mounted at this same path in every
	// container on every host.
	Code  string `yaml:"code"`
	Image string `yaml:"image"`
	UID   int    `yaml:"uid"`
	GID   int    `yaml:"gid"`
	// User is the account name inside the image (`fleetctl image build`);
	// empty is the operator's own login name.
	User string `yaml:"user"`
	// ClaudeVersion pins Claude Code in the image; empty keeps the
	// Dockerfile's own pin.
	ClaudeVersion string `yaml:"claude_version"`
	EnvFile       string `yaml:"env_file"`
	StateDir      string `yaml:"state_dir"`
	// QuotaProbe is how often each account's live 5-hour and 7-day windows
	// are read (one token of Haiku, by the agent's own token): a status line
	// has them only as of a session's last turn. Default 1m, at least 20s;
	// negative is off.
	QuotaProbe time.Duration `yaml:"quota_probe"`

	// Listen is fleetd's local API. RelayListen, when set, is the second
	// listener PC2's agents reach for `fleetctl tell`; it requires the bearer
	// token in TokenEnv. OTLPListen receives the agents' telemetry.
	Listen      string `yaml:"listen"`
	RelayListen string `yaml:"relay_listen"`
	OTLPListen  string `yaml:"otlp_listen"`
	// Names are further names fleetd is called by, no wildcard: one of your
	// own in DNS or /etc/hosts, or a proxy's. It answers only to its own
	// names; those in fleet.yaml's addresses and URLs it knows (names.go).
	Names []string `yaml:"names"`
	// TokenEnv names the full-scope API token (you, the orchestrator);
	// RelayTokenEnv the one agents get, good for tell and status only.
	TokenEnv      string `yaml:"token_env"`
	RelayTokenEnv string `yaml:"relay_token_env"`
	// OperatorTokenEnv names the operator's own token: the full scope, and
	// the only token that decides a project's approvals.
	OperatorTokenEnv string `yaml:"operator_token_env"`
	// SockDir is where Claude Code puts its messaging sockets inside the
	// containers (XDG_RUNTIME_DIR); one volume shares it per host. Spike S1
	// confirms the path.
	SockDir string `yaml:"sock_dir"`

	// Slots is how many sessions each agent runs at once, each a worker of
	// its own (Workers); agents.<name>.slots overrides it. Default 2.
	Slots int `yaml:"slots"`
	// Voice is what agents write in their own terminal: VoiceMegacave (the
	// default) or VoiceEnglish; agents.<name>.voice overrides it. Never a lead's.
	Voice string `yaml:"voice"`

	Hosts        map[string]Host  `yaml:"hosts"`
	Orchestrator Orchestrator     `yaml:"orchestrator"`
	Agents       map[string]Agent `yaml:"agents"`

	// Warnings is what Parse let through but fleetd should say: a fleet with no runners yet.
	Warnings   []string   `yaml:"-"`
	Karmax     Karmax     `yaml:"karmax"`
	Build      Build      `yaml:"build"`
	GitHub     GitHub     `yaml:"github"`
	Git        Git        `yaml:"git"`
	Thresholds Thresholds `yaml:"thresholds"`
	Files      Files      `yaml:"files"`
	// Secrets is how agents get secrets and when you are told of a read.
	Secrets SecretsPolicy `yaml:"secrets"`
	// Console is the fleet console on one host; nil means none.
	Console *Console `yaml:"console"`
	// Tailnet opens the API to people on the Tailscale network; nil means
	// it is not.
	Tailnet *Tailnet `yaml:"tailnet"`
	// LAN is the whole API on the local network, beside Tailscale (docs/FLEET-LAN.md).
	LAN LAN `yaml:"lan"`
	// Notifications pushes people's notifications to their phones; without it
	// they are in the app's inbox alone.
	Notifications Notifications `yaml:"notifications"`
	// Requests is how long people have to answer what the fleet asks them.
	Requests Requests `yaml:"requests"`
	// HideFromAgents are names at the top of Code the agents do not see: each
	// is covered by an empty read-only tmpfs in their containers.
	HideFromAgents []string `yaml:"hide_from_agents"`
	// Memory is the operator's long-term memory that fleetd reads for its
	// callers; nil means none.
	Memory *Memory `yaml:"memory"`
	// SandboxNet is the network sandbox agents run on.
	SandboxNet SandboxNet `yaml:"sandbox"`
	// Cleanup deletes what finished work left behind.
	Cleanup Cleanup `yaml:"cleanup"`
	// Desk is the operator's tmux sessions on fleetd's own machine.
	Desk Desk `yaml:"desk"`
	// HostFiles is fleetd's own machine's files, for the Files tab.
	HostFiles HostFiles `yaml:"host_files"`
	// Skills are the operator's Claude Code skills fleetd publishes.
	Skills Skills `yaml:"skills"`
	// Persona is how the assistant speaks in people's sessions, not in the workers'.
	Persona persona.Persona `yaml:"persona"`
	// AWS is the account fleetctl's AWS tab shows (aws.go); nil means none.
	AWS *AWS `yaml:"aws"`

	// Big projects (projects.go): build hosts and their jobs, plans, merges, snapshots, views.
	BuildHosts map[string]BuildHost `yaml:"build_hosts"`
	Compute    Compute              `yaml:"compute"`
	Devpods    Devpods              `yaml:"devpods"`
	Cache      Cache                `yaml:"cache"`
	// ClaudeTokens are people's own Claude tokens (claudetokens.go); nil means none.
	ClaudeTokens *ClaudeTokens `yaml:"claude_tokens"`
	Projects     Projects      `yaml:"projects"`
	Tasks        Tasks         `yaml:"tasks"`
	Merge        Merge         `yaml:"merge"`
	Leads        Leads         `yaml:"leads"`
	Snapshots    Snapshots     `yaml:"snapshots"`
	Views        Views         `yaml:"views"`
	Sync         Sync          `yaml:"sync"` // links.go
	// ChatFetch gets the repos that a chat opens and that are not under Code (chatfetch.go).
	ChatFetch ChatFetch `yaml:"chat_fetch"`
}

// Desk is the desk: the operator's tmux sessions on fleetd's own machine,
// Claude Code (or a shell) in a directory each, brought back after the
// machine restarts (internal/desk). Admins only.
type Desk struct {
	// Enabled serves it; on unless set false.
	Enabled *bool `yaml:"enabled"`
	// Socket is its tmux server's (tmux -L); default fleet-desk. Never the
	// operator's own default server.
	Socket string `yaml:"socket"`
	// QuestionAlert is how long a session's question may stay open before the operator is told, once; 5m unless set,
	// 0 never.
	QuestionAlert *Wait `yaml:"question_alert"`
	// Terminals is whether a desk session that is not plainly Claude Code (a
	// login shell, or any other command) may be opened, watched, typed into
	// or ended through the API: absent, over Tailscale and on the host itself
	// as before; false, on no route; true, also over the local network (lan:).
	// Only admin devices and, on the host itself, the operator's or the
	// orchestrator's token from fleetd's own account or root ever may.
	Terminals *bool `yaml:"terminals"`
}

// Wait is a duration whose 0 may be written bare.
type Wait time.Duration

// UnmarshalYAML reads "90s", and 0, which yaml refuses for a time.Duration.
func (w *Wait) UnmarshalYAML(n *yaml.Node) error {
	d, err := time.ParseDuration(n.Value)
	*w = Wait(d)
	return err
}

// AlertAfter is QuestionAlert with its default; 0 is off.
func (d Desk) AlertAfter() time.Duration {
	if d.QuestionAlert == nil {
		return 5 * time.Minute
	}
	return time.Duration(*d.QuestionAlert)
}

// On reports whether fleetd serves the desk.
func (d Desk) On() bool { return d.Enabled == nil || *d.Enabled }

// Skills are the Claude Code skills fleetd publishes to the operator's side
// (`fleetctl skills`): every skill in Dirs on fleetd's own machine, read as
// it is each time, so one written or edited there needs no publishing step.
type Skills struct {
	// Enabled publishes them; on unless set false.
	Enabled *bool `yaml:"enabled"`
	// Dirs hold the skills, a directory each; default the operator's
	// ~/.claude/skills. The first directory to have a name wins it.
	Dirs []string `yaml:"dirs"`
	// Except are names never published; default the three fleetctl writes
	// itself (`skill install`) and Claude Code's own synced folder.
	Except []string `yaml:"except"`
	// Library are directories of skills with a rules.yaml that says which work
	// gets which (internal/rules); fleetd gives them itself. Default none.
	Library []string `yaml:"library"`
}

// LibraryDirs are the library's directories, ~ and all.
func (s Skills) LibraryDirs(home string) []string {
	if len(s.Library) == 0 {
		return nil
	}
	return Skills{Dirs: s.Library}.SkillDirs(home)
}

// On reports whether fleetd publishes skills.
func (s Skills) On() bool { return s.Enabled == nil || *s.Enabled }

// SkillDirs are the directories read, ~ and all: home is the operator's.
func (s Skills) SkillDirs(home string) []string {
	dirs := s.Dirs
	if len(dirs) == 0 {
		dirs = []string{"~/.claude/skills"}
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d == "~" || strings.HasPrefix(d, "~/") {
			d = filepath.Join(home, strings.TrimPrefix(d, "~"))
		}
		out = append(out, d)
	}
	return out
}

// LeadSkill is the skill fleetd installs for project leads alone: never published nor given to an agent, whatever
// Except says.
const LeadSkill = "fleet-lead"

// Unpublished are the names never published: Except (or its default) and LeadSkill.
func (s Skills) Unpublished() []string {
	out := []string{"fleet", "fleet-memory", "karmax", "synced"}
	if s.Except != nil {
		out = slices.Clone(s.Except)
	}
	if !slices.Contains(out, LeadSkill) {
		out = append(out, LeadSkill)
	}
	return out
}

// HostFiles is fleetd's own machine's files, browsed and moved from
// fleetctl's Files tab (internal/hostfiles). Admins only.
type HostFiles struct {
	// Enabled serves them; on unless set false.
	Enabled *bool `yaml:"enabled"`
	// LANListen is where their bulk routes listen on the local network,
	// over TLS, for a client on the same network to move files off the
	// tailnet; default :7877, "off" for none.
	LANListen string `yaml:"lan_listen"`
}

// On reports whether fleetd serves the files.
func (f HostFiles) On() bool { return f.Enabled == nil || *f.Enabled }

// LAN is the LAN listener's address; "" for none.
func (f HostFiles) LAN() string {
	if f.LANListen == "off" {
		return ""
	}
	return f.LANListen
}

// Cleanup is fleetd's pass over what finished work left behind: agents'
// task checkouts and scratch, their caches, their checkouts under the shared
// code, and session archives (internal/cleanup, daemon/cleanup.go).
type Cleanup struct {
	// Enabled runs it every Every; on unless set false. fleetctl cleanup
	// runs it whenever asked, either way.
	Enabled *bool `yaml:"enabled"`
	// Every is how often; default 24h, at least an hour.
	Every time.Duration `yaml:"every"`
	// Stale is how long nothing in an item may have been used before it
	// goes; default a week (168h), at least a day: less deletes what an
	// agent between two tasks still uses.
	Stale time.Duration `yaml:"stale"`
	// CleanupPolicy is what becomes of a task's worktrees when it ends.
	CleanupPolicy `yaml:",inline"`
}

// On reports whether the cleanup runs on its own.
func (c Cleanup) On() bool { return c.Enabled == nil || *c.Enabled }

// SandboxNet is fleet-sandbox, the Docker bridge sandbox agents run on: it
// reaches the internet and fleetd's relay and telemetry ports, and nothing
// else (the rules fleetctl render writes beside each host's compose file).
type SandboxNet struct {
	// Subnet is the bridge's fixed subnet, which the rules match; default
	// 172.30.250.0/24. It must be one no route on the host sends elsewhere:
	// a tailnet's subnet route over it (172.31.0.0/16, AWS's default VPC,
	// is a common one) takes the replies to the sandboxes into the tailnet.
	Subnet string `yaml:"subnet"`
}

// Memory is the gitloom namespace the orchestrator keeps. fleetd holds its
// key and only reads with it: agents and sessions recall, and suggest what
// to save to the orchestrator, which alone writes.
type Memory struct {
	// URL is gitloom on fleetd's host, e.g. http://127.0.0.1:8787.
	URL string `yaml:"url"`
	// KeyEnv names gitloom's key in the env file.
	KeyEnv    string `yaml:"key_env"`
	Namespace string `yaml:"namespace"`
	// Boundary is the company whose fleet this is, by its name in karmax.yaml's
	// memory.shared: reach shared is that one's section then, for everybody
	// whom a group gives the right.
	Boundary string `yaml:"boundary"`
	// Wide allows memory.recall more than reach shared: people's own notes, and
	// the operator's memory.
	Wide bool `yaml:"wide"`
}

// Reads says that fleetd itself reads a namespace, and not only what KARMAX gives people.
func (m *Memory) Reads() bool { return m != nil && m.Namespace != "" }

// People is what is said of the memory of people's sessions.
func (m *Memory) People() (boundary string, wide bool) {
	if m == nil {
		return "", false
	}
	return m.Boundary, m.Wide
}

// Files is fleetctl cp: files to and from an agent's container.
type Files struct {
	// MaxBytes caps one transfer, as the tar stream's size; 0 is 2 GiB.
	MaxBytes int64 `yaml:"max_bytes"`
	// Store keeps what people attach to their messages (filestore.go); nil is off.
	Store *FileStore `yaml:"store"`
}

// Notifications is how fleetd reaches phones: through Expo's push service,
// and from there Apple's. Both can read what a push carries.
type Notifications struct {
	// Expo switches it on.
	Expo bool `yaml:"expo"`
	// ExpoTokenEnv names the env var with the Expo account's access token, "" when the account asks for none.
	ExpoTokenEnv string `yaml:"expo_token_env"`
	// Content is what a push carries: title (default; the body stays with
	// fleetd, where the app gets it), full, or none (only that there is news).
	Content string `yaml:"content"`
	// AgentQuestions is who is told of what agents ask: session (default),
	// the session that gave the task and then the orchestrator, or people:
	// whoever may answer too, in the app and on their phones.
	AgentQuestions string `yaml:"agent_questions"`
}

// QuestionsToPeople says that people are told of agents' questions.
func (n Notifications) QuestionsToPeople() bool { return n.AgentQuestions == "people" }

func (n Notifications) check() error {
	if !slices.Contains([]string{"", "session", "people"}, n.AgentQuestions) {
		return fmt.Errorf("notifications.agent_questions %q: want session or people", n.AgentQuestions)
	}
	if !slices.Contains([]string{"", "full", "title", "none"}, n.Content) {
		return fmt.Errorf("notifications.content %q: want full, title or none", n.Content)
	}
	return nil
}

// Tailnet is fleetd's API for people on the Tailscale network. Who calls is
// who Tailscale says (tailscaled's WhoIs on the caller's address), so there
// is no token to hand out. What a device may do is its tag, kept in the
// ledger and changed with fleetctl access: an admin device has the full
// token's scope, a guest device only the sandbox agents lent to it. A tagged
// Tailscale device is nobody, and so is any device not tagged.
type Tailnet struct {
	// Listen is the API's address on the tailnet, e.g. 100.64.0.1:7878.
	// It binds before tailscale0 has the address (IP_FREEBIND).
	Listen string `yaml:"listen"`
	// GuestOpen is how many open tasks one guest login may hold; 0 is 2.
	GuestOpen int `yaml:"guest_open"`
	// Socket is tailscaled's LocalAPI socket; on macOS the open-source
	// tailscaled's, as the Tailscale app has none.
	// "app" is the macOS Tailscale app's LocalAPI: its port and token, read again when it restarts.
	Socket string `yaml:"socket"`
	// Dist holds the fleetctl builds served at /dl/ (fleet/scripts/dist.sh).
	Dist string `yaml:"dist"`
}

// LAN is the API on the local network: TLS 1.3, each device by the key it
// gave in over Tailscale, with the rights its tag has at that moment.
type LAN struct {
	// Listen is where, e.g. ":7879" or "192.168.1.10:7879": a private IPv4
	// address, or all addresses when every interface has only private ones.
	// "" (absent) is off. It needs tailnet:, which gives the keys in.
	Listen string `yaml:"listen"`
}

// TailscaleApp is tailnet.socket for the macOS Tailscale app's LocalAPI.
const TailscaleApp = "app"

// goneTailnetKeys are the login lists device access replaced. A fleet.yaml
// that still has one fails to load, so nobody believes a wildcard still
// lets someone in.
var goneTailnetKeys = []string{"operators", "members", "member_open"}

// Console is fleet-console: the live panel on one fleet host. fleetctl
// render writes its console.yaml and its fleetd token from this.
type Console struct {
	// Host is the fleet host that runs it; its agents get live views.
	Host string `yaml:"host"`
	// Listen is its address on that host, loopback only.
	Listen string `yaml:"listen"`
	// FleetdURL is how it reaches fleetd: the relay listener, from there.
	FleetdURL string `yaml:"fleetd_url"`
	// TokenEnv names its console-scope token for fleetd, in env_file.
	TokenEnv string `yaml:"token_env"`
	// Repos are the git checkouts it watches, as paths on its host.
	Repos []string `yaml:"repos"`
	// Dir is its config directory on its host.
	Dir string `yaml:"dir"`
}

// Host is one machine running agents, reached through an exec prefix.
type Host struct {
	// Exec is the docker CLI prefix that reaches this host's containers:
	// [docker] locally, [docker, --context, pc2] for a remote engine.
	Exec []string `yaml:"exec"`
	// FleetdURL is how agents on this host reach fleetd, for `fleetctl tell`.
	// Empty on the host fleetd runs on.
	FleetdURL string `yaml:"fleetd_url"`
	// OTLPURL is where this host's agents send telemetry. Empty disables it.
	OTLPURL string `yaml:"otlp_url"`
	// KarmaxURL is how this host's containers reach the KARMAX API.
	KarmaxURL string `yaml:"karmax_url"`
	// Karmax false keeps the operator's memory and KARMAX's tools from this host's agents, whoever gives their task:
	// fleetd refuses them recall, suggest and the gateway, and their brief leaves those parts out. Default true.
	Karmax *bool `yaml:"karmax"`

	HostLink `yaml:",inline"` // links.go
}

// DefaultOrchestrator is orchestrator.name where it is not set.
const DefaultOrchestrator = "karmax"

// Orchestrator is KARMAX's own harness session, run inside karmax-brain —
// or, with Native, on fleetd's host itself under that host's Claude login.
type Orchestrator struct {
	// None says that this fleet has no orchestrator's session: nothing is kept for one, and Name is "". What an agent asks
	// stays with whoever gave the work (daemon/noorch.go).
	None      bool   `yaml:"none"`
	Name      string `yaml:"name"`
	Host      string `yaml:"host"`
	Container string `yaml:"container"`
	TokenEnv  string `yaml:"token_env"`
	// Native runs the orchestrator outside Docker on its host, which must be
	// fleetd's own: no karmax-brain, no token, and relays to it run there.
	Native bool `yaml:"native"`
	// Report is how the orchestrator tells the operator what came of a task,
	// e.g. a WhatsApp send command. A turn an agent's report starts has no
	// caller, so its reply text reaches nobody unless it is sent somewhere.
	Report string `yaml:"report"`
	// KarmaxAgent is the KARMAX agent id whose harness session is the
	// orchestrator (karmax.yaml agents[].id). When set, fleetctl render
	// writes the fleet's paragraph into that session's .claude/CLAUDE.md.
	KarmaxAgent string `yaml:"karmax_agent"`
}

// Agent is one standby coding agent, bound to one subscription.
type Agent struct {
	Host      string   `yaml:"host"`
	TokenEnv  string   `yaml:"token_env"`
	Models    []string `yaml:"models"`
	Model     string   `yaml:"model"` // the model its session starts on; empty = the CLI default
	Account   string   `yaml:"account"`
	Container string   `yaml:"container"`
	CPUs      string   `yaml:"cpus"`
	Memory    string   `yaml:"memory"`
	// Slots is how many sessions the agent runs at once; 0 is the top-level
	// slots. Each needs about 1.25 GB of the container's memory.
	Slots int `yaml:"slots"`
	// Voice overrides the top-level voice for this agent.
	Voice string `yaml:"voice"`
	// Sandbox makes the agent one that can be lent to a guest device: none
	// of the operator's code, accounts or credentials in its container
	// (docs/superpowers/specs/2026-10-25-fleetctl-tui-access-design.md, 2).
	Sandbox bool `yaml:"sandbox"`
	// LeftOut is for the render alone: the agent's login was a person's token, which was taken away, and it has no other (hostctl.LeftOut).
	LeftOut bool `yaml:"-"`
}

// The voices of an agent's own terminal text. What leaves a session (messages,
// reports, files, commits) is in English in both.
const (
	VoiceMegacave = "megacave" // classical Chinese, the caveman plugin's megacave mode
	VoiceEnglish  = "english"  // terse English, the plugin's caveman mode
)

// checkVoice refuses a voice that is neither.
func checkVoice(at, v string) error {
	if v != VoiceMegacave && v != VoiceEnglish {
		return fmt.Errorf("%svoice: %q: want megacave or english", at, v)
	}
	return nil
}

// maxSlots bounds an agent's slots: past it one container is a host.
const maxSlots = 8

// slotMemory is what one slot needs of its container's memory: 1.25 GiB.
const slotMemory = 5 << 28

// memoryBytes reads compose's 4g / 1536m / 512k / plain bytes; false when empty or not one.
func memoryBytes(v string) (int64, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	mult := 1.0
	for _, u := range []struct {
		suf string
		m   float64
	}{{"gb", 1 << 30}, {"g", 1 << 30}, {"mb", 1 << 20}, {"m", 1 << 20}, {"kb", 1 << 10}, {"k", 1 << 10}, {"b", 1}} {
		if strings.HasSuffix(v, u.suf) {
			v, mult = strings.TrimSuffix(v, u.suf), u.m
			break
		}
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return int64(n * mult), true
}

// Worker is one session slot of an agent: what fleetd observes, decides on
// and hands tasks to. Slot 1 is the agent itself and keeps its name, so its
// state, ledger rows and archives from before slots stay its own; slot k ≥ 2
// is "<agent>:k". Every worker of an agent shares its container and its
// subscription.
type Worker struct {
	Name      string
	Agent     string // the agent it is a slot of
	Slot      int    // 1-based
	Host      string
	Container string
	Account   string
	Models    []string
	Model     string
	Sandbox   bool
	Voice     string
}

// WorkerName is the name of an agent's slot.
func WorkerName(agent string, slot int) string {
	if slot <= 1 {
		return agent
	}
	return agent + ":" + strconv.Itoa(slot)
}

// SplitWorker is the agent and slot a worker name stands for: "agent-03:2"
// is agent-03's slot 2, any name without a slot is slot 1. It does not say
// whether the worker exists (Worker does).
func SplitWorker(name string) (agent string, slot int) {
	a, k, ok := strings.Cut(name, ":")
	if !ok {
		return name, 1
	}
	n, err := strconv.Atoi(k)
	if err != nil || n < 2 || strconv.Itoa(n) != k {
		return name, 0
	}
	return a, n
}

// Build is a Docker engine agents send heavy builds to, over SSH. Docker
// access there is root on that machine; give it a user of its own.
type Build struct {
	// DockerHost is DOCKER_HOST in every agent, e.g. ssh://fleetbuild@kali.
	DockerHost string `yaml:"docker_host"`
	// KeyEnv names the env var holding the base64 private key for it.
	KeyEnv string `yaml:"key_env"`
}

// GitHub is how agents reach GitHub: one token for every agent, as GH_TOKEN
// (gh, and git through the image's credential helper).
type GitHub struct {
	TokenEnv string `yaml:"token_env"`
	// SSHAliases are the operator's ~/.ssh/config Host names for github.com,
	// so a remote cloned as git@<alias>:owner/repo is rewritten to HTTPS in
	// the agents, which hold no SSH keys.
	SSHAliases []string `yaml:"ssh_aliases"`
	// Owners gives some owners' repositories their own account — an org the
	// fleet's account cannot see — as owner → the env file key of its token
	// (gh auth token --user <account>). git and gh in the image pick it by the
	// repository's owner; every other repository keeps token_env.
	Owners map[string]string `yaml:"owners"`
	// PackagesTokenEnv is handed to agents as GITHUB_TOKEN, which an .npmrc for
	// GitHub Packages reads (//npm.pkg.github.com/:_authToken=${GITHUB_TOKEN}).
	PackagesTokenEnv string `yaml:"packages_token_env"`
}

// OwnerNames are the github.owners keys, sorted.
func (g GitHub) OwnerNames() []string {
	out := make([]string, 0, len(g.Owners))
	for o := range g.Owners {
		out = append(out, o)
	}
	sort.Strings(out)
	return out
}

// OwnerTokenVar is the agent env var holding an owner's token; the image's
// fleet-gh-token derives the same name (upper case, '-' as '_').
func OwnerTokenVar(owner string) string {
	return "GH_TOKEN_OWNER_" + strings.ToUpper(strings.ReplaceAll(owner, "-", "_"))
}

// Git is the identity agents commit under; each agent's name is appended,
// e.g. "Example coding agent (agent-01)".
type Git struct {
	Name  string `yaml:"name"`
	Email string `yaml:"email"`
	// AllowProtocols is GIT_ALLOW_PROTOCOL for the git fleetd runs on its
	// host (safegit), e.g. "ssh:https"; empty is that.
	AllowProtocols string `yaml:"allow_protocols"`
}

// Karmax is where fleetd tells KARMAX things.
type Karmax struct {
	// WebhookURL receives state changes as a POST; a webhooks.routes entry
	// in karmax.yaml turns it into a bus event. Empty disables the push.
	WebhookURL string `yaml:"webhook_url"`
	// WebhookSecretEnv names the env var holding the route's HMAC secret.
	WebhookSecretEnv string `yaml:"webhook_secret_env"`
	// Dashboard is the id of the Fleet dashboard whose data files fleetd
	// rewrites each tick. Empty disables it.
	Dashboard string `yaml:"dashboard"`
	// DataDir is KARMAX's data directory, where dashboards live.
	DataDir string `yaml:"data_dir"`
	// Notify pushes the few alerts worth a phone notification through
	// `karmax notify`. On unless set false.
	Notify *bool `yaml:"notify"`
	// Bin is the karmax CLI. Default "karmax".
	Bin string `yaml:"bin"`
	// APIURL is KARMAX's API, read for the orchestrator's own quota and
	// called by the gateway (fleetctl karmax) with KARMAX_API_TOKEN, which
	// only fleetd holds. Default http://127.0.0.1:9091.
	APIURL string `yaml:"api_url"`
	// Gateway opens KARMAX's tools through fleetd (fleetctl karmax tools and
	// call). On unless set false: then nobody gets one, whatever Tools says,
	// and KARMAX is not asked. Memory, notify and Quota do not need it.
	Gateway *bool `yaml:"gateway"`
	// Quota reads the orchestrator's own windows from KARMAX each tick, for the
	// status and the dashboard. On unless set false.
	Quota *bool `yaml:"quota"`
	// Tools is the gateway's policy, tool name (or prefix*, or a bare * for
	// every tool not listed) → read, write or deny, in any case. A read runs at once, a write waits for the orchestrator's
	// approval, a deny is refused. Unlisted tools are classed by name
	// (ToolClass); a few are always denied, whatever this says.
	Tools map[string]string `yaml:"tools"`
	// WatchedTools are the names of the only tools an agent may call on a task of the operator's side that anybody
	// but an operator may watch: what a tool answers there, others can read. None by
	// default: a tool uses the operator's own accounts, and one that reads a code host shows their private repositories.
	WatchedTools []string `yaml:"watched_tools"`
	// SkillNotes is a markdown file of the operator's own that the karmax
	// skill carries on their side: their machines and what each is for,
	// their accounts, their rules. It is private and never part of
	// fleetctl, which ships everywhere. Default <state_dir>/karmax-skill.md;
	// a missing file is no notes.
	SkillNotes string `yaml:"skill_notes"`
	// Asks, when set, carries project approvals (merge, plan, spec) to the operator's chats as KARMAX asks.
	Asks *KarmaxAsks `yaml:"asks"`
	// Approvals, when set, has KARMAX's own approvals on the list of approvals: for admins, and for the groups that
	// name the kind assistant.
	Approvals *KarmaxApprovals `yaml:"approvals"`
}

// KarmaxApprovals is where fleetd reads and decides KARMAX's own approvals.
type KarmaxApprovals struct {
	// URL is KARMAX's API; default api_url.
	URL string `yaml:"url"`
	// TokenEnv names the env var with the token that KARMAX has for this alone; default KARMAX_FLEET_APPROVALS_TOKEN.
	TokenEnv string `yaml:"token_env"`
}

// KarmaxAsks is KARMAX's asks API as fleetd uses it: the first answer, in a chat or in fleetd, wins.
type KarmaxAsks struct {
	// URL is KARMAX's API; default api_url.
	URL string `yaml:"url"`
	// TokenEnv names the env var with KARMAX's full token; default KARMAX_API_TOKEN.
	TokenEnv string `yaml:"token_env"`
	// CallbackURL is fleetd's API as KARMAX reaches it; the decision comes back to <callback_url>/v1/approvals/{id}/callback.
	CallbackURL string `yaml:"callback_url"`
	// CallbackListen is the listener that takes the callback, the one KARMAX reaches: api (listen, the default), relay
	// or tailnet; every other refuses it.
	CallbackListen string `yaml:"callback_listen"`
	// Login is the fleet's login of the operator whose chats KARMAX asks in. With requests.chat_to they get project
	// approvals there only when it names them.
	Login string `yaml:"login"`
}

// Thresholds is everything the reconciler decides on.
type Thresholds struct {
	Tick            time.Duration `yaml:"tick"`
	RestartFailures int           `yaml:"restart_failures"`
	RestartWindow   time.Duration `yaml:"restart_window"`
	StandbyIdle     time.Duration `yaml:"standby_idle"`
	// StandbyMinTranscript is the size below which a standby session's
	// transcript is too trivial to bother archiving and rotating.
	StandbyMinTranscript int64         `yaml:"standby_min_transcript"`
	WaitingNudge         time.Duration `yaml:"waiting_nudge"`
	WaitingArchive       time.Duration `yaml:"waiting_archive"`
	CompactBytes         int64         `yaml:"compact_bytes"`
	Low5h                float64       `yaml:"low_5h"`
	Reserved7d           float64       `yaml:"reserved_7d"`
	CoolingDefault       time.Duration `yaml:"cooling_default"`
	// QuestionEscalate is how long a question asked of a session may go
	// unanswered before the orchestrator is asked; the session is told once
	// more at half of it. With notifications.agent_questions: people it is
	// also how much longer before you get an alert.
	QuestionEscalate time.Duration `yaml:"question_escalate"`
	// HeldAlertAfter is how long a message may be held for a receiver that
	// cannot take it before you are told, once. Default 1h.
	HeldAlertAfter time.Duration `yaml:"held_alert_after"`
	// HostSettle is how long after a host returns from out of reach, or
	// boots, a session that will not start is not counted as crashing.
	// Default 10m.
	HostSettle time.Duration `yaml:"host_settle"`
	// Retention.
	EventsRaw   time.Duration `yaml:"events_raw"`
	QuotaRaw    time.Duration `yaml:"quota_raw"`
	RelayText   time.Duration `yaml:"relay_text"`
	HostSamples time.Duration `yaml:"host_samples"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Load reads and validates a fleet.yaml.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse validates a fleet.yaml body and fills its defaults.
func Parse(b []byte) (*Config, error) {
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("fleet.yaml: %w", err)
	}
	var old struct {
		Tailnet map[string]any `yaml:"tailnet"`
	}
	if err := yaml.Unmarshal(b, &old); err == nil {
		for _, k := range goneTailnetKeys {
			if _, ok := old.Tailnet[k]; ok {
				return nil, fmt.Errorf("fleet.yaml: tailnet.%s: tailnet.operators/members are gone: tag devices with `fleetctl access` (admin, lend), then remove it", k)
			}
		}
	}
	c.defaults()
	c.Secrets.Defaults()
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("fleet.yaml: %w", err)
	}
	if err := c.Secrets.Validate(); err != nil {
		return nil, fmt.Errorf("fleet.yaml: %w", err)
	}
	return &c, nil
}

func (c *Config) defaults() {
	if c.Home == "" {
		c.Home, _ = os.UserHomeDir()
	}
	c.Home = expand(c.Home, c.Home)
	or := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
		*p = expand(*p, c.Home)
	}
	if k := c.Console; k != nil {
		// Paths on the console's host: ~ stays, for that host to expand.
		if k.Listen == "" {
			k.Listen = "127.0.0.1:7880"
		}
		if k.Dir == "" {
			k.Dir = "~/.config/fleet-console"
		}
	}
	or(&c.Code, filepath.Join(c.Home, "code"))
	or(&c.EnvFile, filepath.Join(c.Home, ".karmax", ".env"))
	or(&c.StateDir, filepath.Join(c.Home, ".karmax", "fleet"))
	or(&c.Karmax.SkillNotes, filepath.Join(c.StateDir, "karmax-skill.md"))
	if c.QuotaProbe == 0 {
		c.QuotaProbe = time.Minute
	} else if c.QuotaProbe > 0 {
		c.QuotaProbe = max(c.QuotaProbe, 20*time.Second)
	}
	or(&c.Karmax.DataDir, filepath.Join(c.Home, ".karmax"))
	if c.Image == "" {
		c.Image = "karmax-fleet:latest"
	}
	if c.UID == 0 {
		c.UID = os.Getuid()
	}
	if c.GID == 0 {
		c.GID = os.Getgid()
	}
	if c.User == "" {
		if u, err := user.Current(); err == nil {
			c.User = u.Username
		}
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:7878"
	}
	if t := c.Tailnet; t != nil {
		if t.GuestOpen <= 0 {
			t.GuestOpen = 2
		}
		if t.Socket == "" {
			t.Socket = tailscaledSocket
		}
		or(&t.Dist, filepath.Join(c.StateDir, "dist"))
	}
	if c.Files.MaxBytes <= 0 {
		c.Files.MaxBytes = 2 << 30
	}
	if c.Files.Store != nil {
		c.Files.Store.defaults(c.Home)
	}
	if c.TokenEnv == "" {
		c.TokenEnv = "FLEET_TOKEN"
	}
	if c.RelayTokenEnv == "" {
		c.RelayTokenEnv = "FLEET_RELAY_TOKEN"
	}
	if c.OperatorTokenEnv == "" {
		c.OperatorTokenEnv = "FLEET_OPERATOR_TOKEN"
	}
	if c.SockDir == "" {
		c.SockDir = "/run/fleet"
	}
	if c.Karmax.Bin == "" {
		c.Karmax.Bin = "karmax"
	}
	if c.Karmax.APIURL == "" {
		c.Karmax.APIURL = "http://127.0.0.1:9091"
	}
	if a := c.Karmax.Asks; a != nil {
		or(&a.URL, c.Karmax.APIURL)
		or(&a.TokenEnv, "KARMAX_API_TOKEN")
		or(&a.CallbackListen, "api")
	}
	if a := c.Karmax.Approvals; a != nil {
		or(&a.URL, c.Karmax.APIURL)
		or(&a.TokenEnv, "KARMAX_FLEET_APPROVALS_TOKEN")
	}
	if o := &c.Orchestrator; o.None {
		o.Native = true // no container and no token of its own
	} else if o.Name == "" {
		if o.Native {
			c.Warnings = append(c.Warnings, `no orchestrator is set up: messages for one are kept for a session named "karmax". Name its session in orchestrator.name, or set orchestrator.none: true if this fleet has none`)
		}
		o.Name = DefaultOrchestrator
	}
	if c.Orchestrator.Container == "" {
		c.Orchestrator.Container = "karmax-brain"
	}
	if c.Slots == 0 {
		c.Slots = 2
	}
	if c.Voice == "" {
		c.Voice = VoiceMegacave
	}
	if c.SandboxNet.Subnet == "" {
		c.SandboxNet.Subnet = "172.30.250.0/24"
	}
	for name, a := range c.Agents {
		if a.Sandbox && a.Slots == 0 {
			a.Slots = 1 // lent whole to one guest's work at a time
		}
		if a.Sandbox && a.Memory == "" {
			a.Memory = "1536m"
		}
		if a.Slots == 0 {
			a.Slots = c.Slots
		}
		if a.Voice == "" {
			a.Voice = c.Voice
		}
		if a.Container == "" {
			a.Container = name
		}
		if len(a.Models) == 0 {
			a.Models = []string{"sonnet"}
		}
		if a.Account == "" {
			a.Account = name
		}
		c.Agents[name] = a
	}

	th := &c.Thresholds
	dur := func(p *time.Duration, v time.Duration) {
		if *p <= 0 {
			*p = v
		}
	}
	dur(&th.Tick, 30*time.Second)
	dur(&th.RestartWindow, 10*time.Minute)
	dur(&th.StandbyIdle, 12*time.Hour)
	dur(&th.WaitingNudge, 2*time.Hour)
	dur(&th.WaitingArchive, 24*time.Hour)
	dur(&th.CoolingDefault, time.Hour)
	dur(&th.QuestionEscalate, 10*time.Minute)
	dur(&th.HeldAlertAfter, time.Hour)
	dur(&th.HostSettle, 10*time.Minute)
	dur(&th.EventsRaw, 90*24*time.Hour)
	dur(&th.QuotaRaw, 7*24*time.Hour)
	dur(&th.RelayText, 30*24*time.Hour)
	dur(&th.HostSamples, 7*24*time.Hour)
	dur(&c.Cleanup.Every, 24*time.Hour)
	dur(&c.Cleanup.Stale, 7*24*time.Hour)
	if c.AWS != nil {
		c.AWS.defaults(c.Home)
	}
	if c.Desk.Socket == "" {
		c.Desk.Socket = "fleet-desk"
	}
	if c.HostFiles.LANListen == "" {
		c.HostFiles.LANListen = ":7877"
	}
	if th.RestartFailures <= 0 {
		th.RestartFailures = 3
	}
	if th.StandbyMinTranscript <= 0 {
		th.StandbyMinTranscript = 32 << 10
	}
	if th.CompactBytes <= 0 {
		th.CompactBytes = 8 << 20
	}
	if th.Low5h == 0 {
		th.Low5h = 80
	}
	if th.Reserved7d == 0 {
		th.Reserved7d = 90
	}
	c.projectDefaults()
	c.linkDefaults()
}

func (c *Config) validate() error {
	if err := c.Persona.Check(); err != nil {
		return err
	}
	if err := c.ChatFetch.validate(); err != nil {
		return err
	}
	if err := c.Tasks.validate(); err != nil {
		return err
	}
	if err := c.Notifications.check(); err != nil {
		return err
	}
	if err := c.Requests.check(); err != nil {
		return err
	}
	if c.Requests.Chat && c.Karmax.Asks == nil {
		return fmt.Errorf("requests.chat needs karmax.asks: its url, token and callback_url reach KARMAX")
	}
	if c.Desk.AlertAfter() < 0 {
		return fmt.Errorf("desk.question_alert must not be negative (0 turns it off)")
	}
	if a := c.Karmax.Asks; a != nil && a.CallbackListen != "api" && a.CallbackListen != "relay" && a.CallbackListen != "tailnet" {
		return fmt.Errorf("karmax: asks: callback_listen %q: want api, relay or tailnet", a.CallbackListen)
	}
	if p := c.Git.AllowProtocols; p != "" && !gitProtocols.MatchString(p) {
		return fmt.Errorf("git.allow_protocols %q: want protocol names joined by colons, e.g. ssh:https", p)
	}
	if o := c.Orchestrator; o.None && (o.Name != "" || o.TokenEnv != "" || o.KarmaxAgent != "") {
		return fmt.Errorf("orchestrator: none: true, and yet a name, token_env or karmax_agent: want one or the other")
	}
	// A native orchestrator needs no host: its fleetd may start before its runners are declared.
	if len(c.Hosts) == 0 {
		if !c.Orchestrator.Native {
			return fmt.Errorf("no hosts: the orchestrator's container runs on one (or set orchestrator.native)")
		}
		c.Warnings = append(c.Warnings, "no hosts: only the native orchestrator runs until one is declared")
	}
	for name, h := range c.Hosts {
		if len(h.Exec) == 0 {
			return fmt.Errorf("host %q: exec is empty (want e.g. [docker] or [docker, --context, %s])", name, name)
		}
	}
	if _, ok := c.Hosts[c.Orchestrator.Host]; !ok && len(c.Hosts) > 0 && !(c.Orchestrator.None && c.Orchestrator.Host == "") {
		if c.Orchestrator.Host == "" {
			return fmt.Errorf("orchestrator: unknown host %q: name the host of its session, or set orchestrator.none: true if this fleet has none", "")
		}
		return fmt.Errorf("orchestrator: unknown host %q", c.Orchestrator.Host)
	}
	if !c.Orchestrator.Native {
		if err := checkTokenEnv("orchestrator", c.Orchestrator.TokenEnv); err != nil {
			return err
		}
	}
	if len(c.Agents) == 0 {
		c.Warnings = append(c.Warnings, "no agents: fleetd runs, with nobody to hand work to")
	}
	if c.Cleanup.Every < time.Hour {
		return fmt.Errorf("cleanup: every %s: want at least 1h", c.Cleanup.Every)
	}
	if c.Cleanup.Stale < 24*time.Hour {
		return fmt.Errorf("cleanup: stale %s: want at least 24h, or it deletes what an agent between two tasks still uses", c.Cleanup.Stale)
	}
	if err := c.Cleanup.Validate(); err != nil {
		return err
	}
	if c.Files.Store != nil {
		if err := c.Files.Store.validate(); err != nil {
			return err
		}
	}
	if c.AWS != nil {
		if err := c.AWS.validate(); err != nil {
			return err
		}
	}
	if l := c.HostFiles.LAN(); l != "" {
		if _, port, err := net.SplitHostPort(l); err != nil || port == "" {
			return fmt.Errorf("host_files: lan_listen %q: want [address]:port, e.g. :7877, or off", l)
		}
	}
	if !hostAlias.MatchString(c.Desk.Socket) {
		return fmt.Errorf("desk: socket %q: want a tmux socket name (letters, digits, . _ -), not a path", c.Desk.Socket)
	}
	seenToken := map[string]string{}
	if !c.Orchestrator.Native {
		seenToken[c.Orchestrator.TokenEnv] = "orchestrator"
	}
	if c.Slots < 1 || c.Slots > maxSlots {
		return fmt.Errorf("slots: %d: want 1 to %d", c.Slots, maxSlots)
	}
	if err := checkVoice("", c.Voice); err != nil {
		return err
	}
	if _, slot := SplitWorker(c.Orchestrator.Name); slot != 1 {
		return fmt.Errorf("orchestrator: name %q: a name with \":\" in it is an agent's slot", c.Orchestrator.Name)
	}
	if _, _, err := net.ParseCIDR(c.SandboxNet.Subnet); err != nil {
		return fmt.Errorf("sandbox: subnet %q: want a CIDR like 172.30.250.0/24", c.SandboxNet.Subnet)
	}
	for _, name := range c.AgentNames() {
		a := c.Agents[name]
		// A worker of slot k is <agent>:k: an agent named like one would be
		// two workers with one name.
		if _, slot := SplitWorker(name); slot != 1 {
			return fmt.Errorf("agent %q: names with \":\" in them are taken by agents' slots (agent-01:2)", name)
		}
		if !namePattern.MatchString(name) {
			return fmt.Errorf("agent %q: names are lowercase letters, digits and dashes", name)
		}
		if name == c.Orchestrator.Name {
			return fmt.Errorf("agent %q: same name as the orchestrator", name)
		}
		if _, ok := c.Hosts[a.Host]; !ok {
			return fmt.Errorf("agent %q: unknown host %q", name, a.Host)
		}
		if a.Slots < 1 || a.Slots > maxSlots {
			return fmt.Errorf("agent %q: slots: %d: want 1 to %d", name, a.Slots, maxSlots)
		}
		if err := checkVoice(fmt.Sprintf("agent %q: ", name), a.Voice); err != nil {
			return err
		}
		if b, ok := memoryBytes(a.Memory); ok && b < int64(a.Slots)*slotMemory {
			c.Warnings = append(c.Warnings, fmt.Sprintf("agent %q: memory %s is under %d slots × 1.25 GiB: its sessions may be OOM-killed", name, a.Memory, a.Slots))
		}
		if err := checkTokenEnv("agent "+name, a.TokenEnv); err != nil {
			return err
		}
		if other, dup := seenToken[a.TokenEnv]; dup {
			return fmt.Errorf("agent %q: token_env %s is already %s's — one subscription per agent", name, a.TokenEnv, other)
		}
		seenToken[a.TokenEnv] = name
	}
	if c.GitHub.TokenEnv != "" {
		if err := checkTokenEnv("github", c.GitHub.TokenEnv); err != nil {
			return err
		}
	}
	for _, a := range c.GitHub.SSHAliases {
		if !hostAlias.MatchString(a) {
			return fmt.Errorf("github: ssh_aliases: %q is not a host name", a)
		}
	}
	seenOwner := map[string]string{}
	for _, o := range c.GitHub.OwnerNames() {
		if !ghOwner.MatchString(o) {
			return fmt.Errorf("github: owners: %q is not a GitHub user or org name", o)
		}
		// GitHub names are case-insensitive, and the env var is upper case.
		if prev, dup := seenOwner[strings.ToLower(o)]; dup {
			return fmt.Errorf("github: owners: %q and %q are the same owner", prev, o)
		}
		seenOwner[strings.ToLower(o)] = o
		if err := checkTokenEnv("github: owners: "+o, c.GitHub.Owners[o]); err != nil {
			return err
		}
	}
	if c.GitHub.PackagesTokenEnv != "" && !envName.MatchString(c.GitHub.PackagesTokenEnv) {
		return fmt.Errorf("github: packages_token_env must be an env var NAME, not a token")
	}
	if c.Build.DockerHost != "" {
		if err := checkTokenEnv("build", c.Build.KeyEnv); err != nil {
			return err
		}
	}
	if k := c.Console; k != nil {
		if _, ok := c.Hosts[k.Host]; !ok {
			return fmt.Errorf("console: unknown host %q", k.Host)
		}
		if err := checkTokenEnv("console", k.TokenEnv); err != nil {
			return err
		}
		// One token per scope: a console token that is the full or relay one
		// would hand the console (or whoever reads its env) a wider scope.
		if k.TokenEnv == c.TokenEnv || k.TokenEnv == c.RelayTokenEnv {
			return fmt.Errorf("console: token_env %s is also the fleet API's token_env or relay_token_env — the console needs a token of its own", k.TokenEnv)
		}
		if !strings.HasPrefix(k.FleetdURL, "http://") && !strings.HasPrefix(k.FleetdURL, "https://") {
			return fmt.Errorf("console: fleetd_url %q is not an http(s) URL", k.FleetdURL)
		}
	}
	if err := c.namesValidate(); err != nil {
		return err
	}
	if t := c.Tailnet; t != nil {
		if _, port, err := net.SplitHostPort(t.Listen); err != nil || port == "" {
			return fmt.Errorf("tailnet: listen %q: want the tailnet address and a port, e.g. 100.64.0.1:7878", t.Listen)
		}
	}
	if m := c.Memory; m != nil && m.Boundary != strings.TrimSpace(m.Boundary) {
		return fmt.Errorf("memory: boundary %q has spaces around it", m.Boundary)
	}
	if m := c.Memory; m != nil && (m.URL+m.KeyEnv+m.Namespace != "" || m.Boundary == "" && !m.Wide) {
		if !strings.HasPrefix(m.URL, "http://") && !strings.HasPrefix(m.URL, "https://") {
			return fmt.Errorf("memory: url %q is not an http(s) URL", m.URL)
		}
		if m.KeyEnv == "" || !envName.MatchString(m.KeyEnv) {
			return fmt.Errorf("memory: key_env must be an env var NAME (e.g. GITLOOM_API_KEY), not a key")
		}
		// The key reaches nobody: one that is a fleet token's env var would.
		if m.KeyEnv == c.TokenEnv || m.KeyEnv == c.RelayTokenEnv {
			return fmt.Errorf("memory: key_env %s is also a fleet token's env var — gitloom's key needs one of its own", m.KeyEnv)
		}
		if strings.TrimSpace(m.Namespace) == "" {
			return fmt.Errorf("memory: namespace is required (the orchestrator's gitloom namespace)")
		}
	}
	for _, p := range c.HideFromAgents {
		// One name at the top of code: a nested one moves with its parent when an agent renames it.
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, `/\`) {
			return fmt.Errorf("hide_from_agents: %q: want one name at the top of code, like secrets", p)
		}
	}
	if err := c.Karmax.validateTools(); err != nil {
		return err
	}
	// A name with @ in it is a person on the tailnet (a task's requester).
	if strings.Contains(c.Orchestrator.Name, "@") {
		return fmt.Errorf("orchestrator: name %q: no @ in it — that is a person's login", c.Orchestrator.Name)
	}
	th := c.Thresholds
	if th.Low5h < 0 || th.Low5h > 100 || th.Reserved7d < 0 || th.Reserved7d > 100 {
		return fmt.Errorf("thresholds: low_5h and reserved_7d are percentages")
	}
	if err := c.linkValidate(); err != nil {
		return err
	}
	return c.projectValidate()
}

var gitProtocols = regexp.MustCompile(`^[a-z][a-z0-9+.-]*(:[a-z][a-z0-9+.-]*)*$`)

var envName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// hostAlias is an ssh_config Host name; agent-run writes it into git config.
var hostAlias = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ghOwner is a GitHub user or org name; it becomes part of an env var name.
var ghOwner = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$`)

// checkTokenEnv refuses a missing name and, without echoing it, anything that
// looks like a token pasted where its env var's name belongs.
func checkTokenEnv(who, v string) error {
	if v == "" {
		return fmt.Errorf("%s: token_env is required", who)
	}
	if !envName.MatchString(v) {
		return fmt.Errorf("%s: token_env must be an env var NAME (e.g. CLAUDE_TOKEN_AGENT_01), not a token", who)
	}
	return nil
}

// AgentNames is every agent, sorted.
func (c *Config) AgentNames() []string {
	out := make([]string, 0, len(c.Agents))
	for n := range c.Agents {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// AgentsOn is the agents on one host, sorted.
func (c *Config) AgentsOn(host string) []string {
	var out []string
	for _, n := range c.AgentNames() {
		if c.Agents[n].Host == host {
			out = append(out, n)
		}
	}
	return out
}

// Workers is every agent's slots, sorted by agent and then slot.
func (c *Config) Workers() []Worker {
	var out []Worker
	for _, n := range c.AgentNames() {
		a := c.Agents[n]
		for k := 1; k <= max(a.Slots, 1); k++ {
			out = append(out, Worker{Name: WorkerName(n, k), Agent: n, Slot: k, Host: a.Host,
				Container: a.Container, Account: a.Account, Models: a.Models, Model: a.Model, Sandbox: a.Sandbox, Voice: a.Voice})
		}
	}
	return out
}

// WorkerNames is every worker's name, in Workers' order.
func (c *Config) WorkerNames() []string {
	ws := c.Workers()
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = w.Name
	}
	return out
}

// Worker is the worker of that name.
func (c *Config) Worker(name string) (Worker, bool) {
	agent, slot := SplitWorker(name)
	a, ok := c.Agents[agent]
	if !ok || slot < 1 || slot > max(a.Slots, 1) {
		return Worker{}, false
	}
	return Worker{Name: WorkerName(agent, slot), Agent: agent, Slot: slot, Host: a.Host,
		Container: a.Container, Account: a.Account, Models: a.Models, Model: a.Model, Sandbox: a.Sandbox, Voice: a.Voice}, true
}

// Siblings is the other workers of a worker's agent, in slot order.
func (c *Config) Siblings(name string) []string {
	w, ok := c.Worker(name)
	if !ok {
		return nil
	}
	var out []string
	for k := 1; k <= max(c.Agents[w.Agent].Slots, 1); k++ {
		if k != w.Slot {
			out = append(out, WorkerName(w.Agent, k))
		}
	}
	return out
}

// HostNames is every host, sorted.
func (c *Config) HostNames() []string {
	out := make([]string, 0, len(c.Hosts))
	for n := range c.Hosts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// NotifyOn reports whether phone alerts are enabled.
func (k Karmax) NotifyOn() bool { return k.Notify == nil || *k.Notify }

// KarmaxOn reports whether agents on host may have the operator's memory and KARMAX's tools (hosts.<name>.karmax).
func (c *Config) KarmaxOn(host string) bool {
	h, ok := c.Hosts[host]
	return !ok || h.Karmax == nil || *h.Karmax
}

// GatewayOn reports whether KARMAX's tools are open through fleetd.
func (k Karmax) GatewayOn() bool { return k.Gateway == nil || *k.Gateway }

// QuotaOn reports whether the orchestrator's windows are read from KARMAX.
func (k Karmax) QuotaOn() bool { return k.Quota == nil || *k.Quota }

// KarmaxSays is one line on what fleetd uses KARMAX for. key says that it has
// KARMAX's API key.
func (c *Config) KarmaxSays(key bool) string {
	on := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	tools := on(c.Karmax.GatewayOn())
	if c.Karmax.GatewayOn() && !key {
		tools = "off (KARMAX_API_TOKEN is not set)"
	}
	people := "off"
	if b, wide := c.Memory.People(); b != "" {
		people = "on for " + b
		if wide {
			people += ", wide"
		}
	}
	return fmt.Sprintf("karmax: tools %s, quota read %s, notify %s, people's memory %s", tools, on(c.Karmax.QuotaOn()), on(c.Karmax.NotifyOn()), people)
}

func expand(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}
