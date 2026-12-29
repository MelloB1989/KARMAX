package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"

	"gopkg.in/yaml.v3"
)

// BuildHost is a machine fleetd runs compute jobs on, in containers of the fleet image.
type BuildHost struct {
	// Exec is the docker CLI prefix that reaches it, e.g. [docker, --context, build-1].
	Exec []string `yaml:"exec"`
	// SSH is the rsync target that ships code and artifacts, e.g. fleetbuild@build-1.
	SSH string `yaml:"ssh"`
	// HostKey pins the host's ssh key, as "ssh-ed25519 AAAA..." (fleet-gcp hostkey prints it).
	HostKey string `yaml:"host_key"`
	// TrustFirstUse accepts an unpinned host, learning its key on first contact.
	TrustFirstUse bool     `yaml:"trust_first_use"`
	Capacity      Capacity `yaml:"capacity"`
	// JobRoot holds each job's code and output on the host; default /var/tmp/fleet-jobs.
	JobRoot string `yaml:"job_root"`
	// CacheDir holds the dependency cache on the host; default /var/cache/fleet-deps.
	CacheDir string `yaml:"cache_dir"`
	// Disabled takes no new jobs; running ones finish.
	Disabled bool `yaml:"disabled"`
	// Wake is an exec argv (no shell) that starts the host when it is stopped, e.g.
	// [fleet-gcp, start, build-1, --zone, Z, --project, P]
	// (fleet-gcp tries other machine types when spot capacity is out).
	Wake []string `yaml:"wake"`
	// WakeTimeout is how long fleetd waits for a woken host to answer; default 5m.
	WakeTimeout time.Duration `yaml:"wake_timeout"`
	// Private is whether the code of a private repo may go here (Compute.PublicRepos says which are public).
	// Unset, a host of fleet.yaml takes it and one added while fleetd runs (fleetctl host add) does not.
	Private *bool `yaml:"private"`
}

// Capacity is what a build host may give jobs at once.
type Capacity struct {
	CPU     float64 `yaml:"cpu"`
	MemGB   float64 `yaml:"mem_gb"`
	DiskGB  float64 `yaml:"disk_gb"`
	MaxJobs int     `yaml:"max_jobs"` // 0 is no cap beyond CPU and memory
}

// Compute is the job scheduler: agents ask for compute, fleetd places jobs on build hosts.
type Compute struct {
	// Enabled schedules jobs; on unless set false.
	Enabled *bool `yaml:"enabled"`
	// Image runs jobs; default the agents' image, so installs carry over.
	Image string `yaml:"image"`
	// Default is what a job asks for when it names nothing.
	Default Capacity `yaml:"default"`
	// MaxJob caps one job's ask; default the largest build host's capacity.
	MaxJob Capacity `yaml:"max_job"`
	// Timeout ends a running job; default 1h. MaxTimeout caps what a job may ask; default 6h.
	Timeout    time.Duration `yaml:"timeout"`
	MaxTimeout time.Duration `yaml:"max_timeout"`
	// QueueTimeout fails a job that found no room; default 2h.
	QueueTimeout time.Duration `yaml:"queue_timeout"`
	// AlertAfter tells the operator to add capacity when a job has waited this long; default 10m.
	AlertAfter time.Duration `yaml:"alert_after"`
	// PerAgent caps one agent's running jobs; default 2.
	PerAgent int `yaml:"per_agent"`
	// Every is how often the scheduler places and reaps; default 5s.
	Every time.Duration `yaml:"every"`
	// ArtifactsDir keeps artifacts on fleetd's machine; default state_dir/artifacts.
	ArtifactsDir string `yaml:"artifacts_dir"`
	// KeepArtifacts deletes artifacts older than this; default 14 days.
	KeepArtifacts time.Duration `yaml:"keep_artifacts"`
	// KeepLogs deletes job logs older than this; default 7 days.
	KeepLogs time.Duration `yaml:"keep_logs"`
	// MaxArtifactBytes caps one artifact; default 1 GiB.
	MaxArtifactBytes int64 `yaml:"max_artifact_bytes"`
	// MaxFetchBytes caps all a job brings back; default 4 GiB.
	MaxFetchBytes int64 `yaml:"max_fetch_bytes"`
	// MaxTaskArtifacts caps all a task's artifacts on fleetd's machine; default 10 GiB.
	MaxTaskArtifacts int64 `yaml:"max_task_artifacts"`
	// MaxJobLog caps a stored job log, which keeps its tail; default 50 MiB.
	MaxJobLog int64 `yaml:"max_job_log"`
	// MaxShipBytes and MaxShipFiles cap the worktree a job ships; default 8 GiB and 500000 files.
	MaxShipBytes int64 `yaml:"max_ship_bytes"`
	MaxShipFiles int   `yaml:"max_ship_files"`
	// ShipDeny are file names (globs) never shipped, tracked or not, matched on each path element and
	// ignoring case; one ending in / names a directory. One that starts with ! is a name shipped although
	// another entry matches it. One with a slash is held against that many elements in a row: !__fixtures__/*.pem ships
	// a/__fixtures__/x.pem, not a/x.pem. What is in a denied directory never ships. Default DefaultShipDeny, which a
	// list here replaces.
	ShipDeny []string `yaml:"ship_deny"`
	// ShipTimeout bounds packing a worktree; copying it to the host gets this plus a second per ShipMBps MB; default 10m and 10.
	ShipTimeout time.Duration `yaml:"ship_timeout"`
	ShipMBps    float64       `yaml:"ship_mbps"`
	// StartTimeout bounds writing a job's env file and starting its container; default 15m.
	StartTimeout time.Duration `yaml:"start_timeout"`
	// PublicRepos are the repos (their directory under code) whose jobs may run on a host not marked private.
	// Every other repo's jobs, and every job that carries a secret, run only where private code may go; so does a
	// job of theirs whose files are not all its commit's, for fleetd cannot tell where the others are from.
	PublicRepos []string `yaml:"public_repos"`
	// OrphanGrace is how long a running job's container may be missing while fleetd still follows it; default 2m.
	OrphanGrace time.Duration `yaml:"orphan_grace"`
}

// DefaultShipDeny is what ShipDeny is when unset. A template of a secret file, as .env.example, holds no secret.
var DefaultShipDeny = []string{".env*", "*.pem", "*.key", "id_rsa*", "id_ed25519*", "id_ecdsa*", "id_dsa*", ".secrets",
	".npmrc", ".netrc", ".pypirc", "*.p12", "*.pfx", ".aws", "credentials*.json", ".dev.vars", "*.tfstate*",
	".ssh/", "*service-account*.json", "*.keystore", "*.jks", "!*.example", "!*.sample", "!*.template"}

// checkShipDeny refuses a ship_deny glob that has an empty element, as a path from the root has, one that could not
// be in a worktree's path, or ** beside a slash, or that is not a valid pattern.
func checkShipDeny(pats []string) error {
	for _, p := range pats {
		name := strings.TrimSuffix(strings.TrimPrefix(p, "!"), "/")
		if strings.ContainsAny(name, "\n\r") {
			return fmt.Errorf("compute: ship_deny %q: want one line", p)
		}
		if strings.Contains(name, "/") && strings.Contains(name, "**") {
			return fmt.Errorf("compute: ship_deny %q: ** does not reach over directories: write one * for each", p)
		}
		for e := range strings.SplitSeq(name, "/") {
			if e == "" || e == "." || e == ".." {
				return fmt.Errorf("compute: ship_deny %q: want a file or directory name (a glob), or some in a row as dir/*.pem, not a path", p)
			}
			if _, err := path.Match(e, ""); err != nil {
				return fmt.Errorf("compute: ship_deny %q: %v", p, err)
			}
		}
	}
	return nil
}

// On reports whether jobs are scheduled.
func (c Compute) On() bool { return c.Enabled == nil || *c.Enabled }

// Cache is the dependency cache on build hosts, keyed by lockfile hash and image.
type Cache struct {
	Enabled *bool `yaml:"enabled"`
	// MaxGB evicts least recently used entries past it, per host; default 50.
	MaxGB float64 `yaml:"max_gb"`
	// Lockfiles name what a cache entry is keyed by, and the directory it installs.
	Lockfiles []Lockfile `yaml:"lockfiles"`
}

// On reports whether the cache is used.
func (c Cache) On() bool { return c.Enabled == nil || *c.Enabled }

// Lockfile is one kind of dependency install: its lockfile, the directory it fills, and the command that fills it.
type Lockfile struct {
	File    string `yaml:"file"`
	Dir     string `yaml:"dir"`
	Install string `yaml:"install"`
}

// Projects is fleet-wide defaults for big projects; each project's own settings are in its plan.yaml.
type Projects struct {
	Enabled *bool `yaml:"enabled"`
	// PlanPath is where a project's plan is in its repo; default .fleet/plan.yaml.
	PlanPath string `yaml:"plan_path"`
	// SpecsDir is where its specs are; default docs/specs.
	SpecsDir string `yaml:"specs_dir"`
	// Base is the branch work merges into; default main.
	Base string `yaml:"base"`
	// AutoDispatch runs a plan task once its dependencies merged; on unless set false.
	AutoDispatch *bool `yaml:"auto_dispatch"`
	// LeadModel runs the lead sessions; default opus.
	LeadModel string `yaml:"lead_model"`
	// ImportEvery is how often a project's plan is read again from its base; default 1m.
	ImportEvery time.Duration `yaml:"import_every"`
	// ParkAfter parks a blocked agent that has waited this long in place; default 15m.
	ParkAfter time.Duration `yaml:"park_after"`
	// LoopCheck is how often blocked links are checked for loops; default 1m.
	LoopCheck time.Duration `yaml:"loop_check"`
	// SkillsDir is the leads' skills libraries, a folder per project; default state_dir/skills.
	SkillsDir string `yaml:"skills_dir"`
	// CloseGrace is how long a done project waits before fleetd closes it; default 30m.
	CloseGrace time.Duration `yaml:"close_grace"`
	// AutoClose lets fleetd close done projects by itself; on unless set false (fleetctl project close still works).
	AutoClose *bool `yaml:"auto_close"`

	// RequireContacts refuses a project that names no owner to ask; off unless set.
	RequireContacts bool `yaml:"require_contacts"`

	graceSet bool // close_grace was in fleet.yaml, so 0 is an error rather than the default
}

// On reports whether projects are served.
func (p Projects) On() bool { return p.Enabled == nil || *p.Enabled }

// AutoCloses reports whether fleetd closes done projects by itself.
func (p Projects) AutoCloses() bool { return p.AutoClose == nil || *p.AutoClose }

// UnmarshalYAML notes whether close_grace was given, so an explicit 0 is refused.
func (p *Projects) UnmarshalYAML(n *yaml.Node) error {
	type plain Projects
	if err := n.Decode((*plain)(p)); err != nil {
		return err
	}
	var set struct {
		CloseGrace any `yaml:"close_grace"`
	}
	if err := n.Decode(&set); err != nil {
		return err
	}
	p.graceSet = set.CloseGrace != nil
	return nil
}

// Dispatch reports whether ready plan tasks are run without the lead asking.
func (p Projects) Dispatch() bool { return p.AutoDispatch == nil || *p.AutoDispatch }

// Merge is the merge pipeline's defaults; a plan.yaml may set checks and risky paths per project.
type Merge struct {
	// Review asks an agent reviewer before a merge; on unless set false.
	Review *bool `yaml:"review"`
	// ReviewModel runs reviewers; default opus.
	ReviewModel string `yaml:"review_model"`
	// ApprovalTTL expires an approval nobody decided; default 72h.
	ApprovalTTL time.Duration `yaml:"approval_ttl"`
	// Risky are paths whose merges wait for the operator, in every project (glob, ** for any depth), beside RiskyDefault.
	Risky []string `yaml:"risky"`
	// RiskyDefaults keeps RiskyDefault in force; on unless set false, which says the list replaces them.
	RiskyDefaults *bool `yaml:"risky_defaults"`
	// Strategy is ff (rebase, then fast-forward) or merge (a merge commit); default ff.
	Strategy string `yaml:"strategy"`
	// PushRemote is the URL (ssh://, user@host:path or https://) every base is fetched from and merged into; never a
	// shared repo's own remote. With none, merges are refused.
	PushRemote *string `yaml:"push_remote"`
	// PushRemotes are per-repo URLs, keyed by the repo's directory name under code, over PushRemote.
	PushRemotes map[string]string `yaml:"push_remotes"`
	// PushTokenEnv names the environment variable holding the token for an https push remote; it reaches git in its
	// environment, never on argv. PushTokenUser goes with it; default x-access-token.
	PushTokenEnv  string `yaml:"push_token_env"`
	PushTokenUser string `yaml:"push_token_user"`
}

// PushURL is repo's push remote, "" for none.
func (m Merge) PushURL(repo string) string {
	if u, ok := m.PushRemotes[repo]; ok {
		return u
	}
	if m.PushRemote != nil {
		return *m.PushRemote
	}
	return ""
}

// RiskyDefault are the paths every merge waits on the operator for: what runs on fleetd's host or in CI, builds and
// installs, and what leads maintain (views, plans, specs).
var RiskyDefault = []string{
	"views/**", ".fleet/**", "**/plan.yaml", "specs/**", "docs/specs/**",
	"**/Makefile", "**/GNUmakefile", "**/*.mk", "**/justfile", "**/Justfile", "**/Taskfile.yml", "**/Taskfile.yaml",
	"**/Dockerfile", "**/Dockerfile.*", "**/*.Dockerfile", "**/Containerfile", "**/docker-compose*.yml", "**/docker-compose*.yaml",
	"**/compose.yml", "**/compose.yaml", ".dockerignore",
	".github/**", ".gitlab-ci.yml", ".gitlab/**", ".circleci/**", ".buildkite/**", "Jenkinsfile", ".travis.yml",
	"azure-pipelines.yml", "bitbucket-pipelines.yml", ".drone.yml", ".woodpecker/**", ".woodpecker.yml",
	"**/package.json", "**/*.lock", "**/package-lock.json", "**/pnpm-lock.yaml", "**/.npmrc", "**/.yarnrc.yml",
	"**/go.mod", "**/go.sum", "**/pyproject.toml", "**/setup.py", "**/Cargo.toml", "**/build.rs",
	".gitattributes", "**/.gitattributes", ".gitmodules", ".envrc", ".pre-commit-config.yaml", ".husky/**", ".config/wt.toml",
	".claude/**", "**/.claude/**", "**/CLAUDE.md", "**/CLAUDE.local.md", "**/AGENTS.md", "**/AGENTS.override.md",
	".mcp.json", "**/.mcp.json", ".codex/**", "**/.cursor/**",
}

// RiskyPatterns are the risky paths in force: RiskyDefault (unless risky_defaults is false) and Risky.
func (m Merge) RiskyPatterns() []string {
	if m.RiskyDefaults != nil && !*m.RiskyDefaults {
		return m.Risky
	}
	return append(append([]string{}, RiskyDefault...), m.Risky...)
}

// Reviews reports whether merges wait for an agent review.
func (m Merge) Reviews() bool { return m.Review == nil || *m.Review }

// SharedUserAccepted is the one value of leads.shared_user.
const SharedUserAccepted = "accepted"

// Leads is how project leads run on fleetd's machine.
type Leads struct {
	// User runs each lead as this OS user (sudo -n -u), one who can read neither fleetd's state dir nor the operator's
	// token. Unset, a lead runs as fleetd's own user and can act as the operator: fleetd warns, and a gate approved
	// from the terminal also needs a code sent to the operator's chat.
	User string `yaml:"user"`
	// SharedUser set to SharedUserAccepted says the operator knows that and accepts it: the warning goes, the code stays.
	SharedUser string `yaml:"shared_user"`
	// TokenDir holds the leads' token files when User is set: a directory fleetd writes and User reads.
	TokenDir string `yaml:"token_dir"`
	// Env is KEY=VALUE entries added to each lead's environment, after fleetd's own. Not for secrets: a value is on
	// the lead's command line.
	Env []string `yaml:"env"`
}

// leadEnvName is an environment variable's name; lower case too, for http_proxy.
var leadEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// leadEnvRefused are the names fleetd sets or unsets for a lead itself, and those that move the ~/.claude it uses.
var leadEnvRefused = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "CAVEMAN_DEFAULT_MODE",
	"HOME", "CLAUDE_CONFIG_DIR"}

// CheckLeadEnv says why a leads.env entry cannot be used; the error never carries its value.
func CheckLeadEnv(kv string) error {
	k, v, ok := strings.Cut(kv, "=")
	if !ok || !leadEnvName.MatchString(k) {
		return errors.New("want KEY=VALUE")
	}
	if up := strings.ToUpper(k); strings.HasPrefix(up, "FLEET_") || strings.HasPrefix(up, "FLEETD_") || slices.Contains(leadEnvRefused, up) {
		return fmt.Errorf("%s is fleetd's to set", k)
	}
	if strings.ContainsAny(v, "\x00\r\n") {
		return fmt.Errorf("%s: want one line", k)
	}
	return nil
}

// Snapshots take each working task's uncommitted changes as a git ref, for the diff view.
type Snapshots struct {
	Enabled *bool `yaml:"enabled"`
	// Every is how often; default 5m, at least 1m.
	Every time.Duration `yaml:"every"`
	// Keep forgets snapshots older than this once their task closed; default 7 days.
	Keep time.Duration `yaml:"keep"`
	// MaxFileBytes leaves bigger files out of a snapshot; default 1 MiB.
	MaxFileBytes int64 `yaml:"max_file_bytes"`
	// Deny are gitignore-style patterns never put in a snapshot; default SnapshotDeny, [] for none.
	Deny []string `yaml:"deny"`
	// MaxUntracked skips a worktree with more untracked files than this; default 5000.
	MaxUntracked int `yaml:"max_untracked"`
}

// SnapshotDeny is snapshots.deny's default: files that commonly hold secrets.
var SnapshotDeny = []string{".env*", "*.pem", "*.key", "*.p12", "*.pfx", "id_*", ".secrets/", ".npmrc", ".netrc",
	"*.tfstate*", "credentials*.json", "*service-account*.json", ".aws/", ".ssh/"}

// On reports whether snapshots are taken.
func (s Snapshots) On() bool { return s.Enabled == nil || *s.Enabled }

// Views are the project view's custom tabs, YAML files a lead writes; a source may be a command fleetd runs on its machine.
type Views struct {
	// Dir holds them, a folder per project; default state_dir/views.
	Dir string `yaml:"dir"`
	// RepoDir is a folder in each project's repo with more of them (views, say); "" reads none. Dir's win a name.
	RepoDir string `yaml:"repo_dir"`
	// MaxDataBytes caps one view's JSON data file; default 4 MiB.
	MaxDataBytes int64 `yaml:"max_data_bytes"`
	// CommandTimeout ends a source command when its view names none; default 10s, at most 60s.
	CommandTimeout time.Duration `yaml:"command_timeout"`
	// MinEvery is the shortest refresh a source may ask for; default 10s.
	MinEvery time.Duration `yaml:"min_every"`
	// MaxOutputBytes caps what one command's output keeps; default and at most 256 KiB.
	MaxOutputBytes int64 `yaml:"max_output_bytes"`
}

// DefaultLockfiles are the installs the cache knows without being told.
var DefaultLockfiles = []Lockfile{
	{File: "package-lock.json", Dir: "node_modules", Install: "npm ci"},
	{File: "pnpm-lock.yaml", Dir: "node_modules", Install: "pnpm install --frozen-lockfile"},
	{File: "yarn.lock", Dir: "node_modules", Install: "yarn install --frozen-lockfile"},
	{File: "bun.lock", Dir: "node_modules", Install: "bun install --frozen-lockfile"},
	{File: "go.sum", Dir: ".gomodcache", Install: "GOMODCACHE=$PWD/.gomodcache go mod download"},
	{File: "uv.lock", Dir: ".venv", Install: "uv sync --frozen"},
	{File: "requirements.txt", Dir: ".venv", Install: "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt"},
}

func (c *Config) projectDefaults() {
	or := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	dur := func(p *time.Duration, v time.Duration) {
		if *p == 0 {
			*p = v
		}
	}
	var largest Capacity
	for name, h := range c.BuildHosts {
		h.defaults()
		if h.Capacity.CPU > largest.CPU {
			largest.CPU = h.Capacity.CPU
		}
		if h.Capacity.MemGB > largest.MemGB {
			largest.MemGB = h.Capacity.MemGB
		}
		if h.Capacity.DiskGB > largest.DiskGB {
			largest.DiskGB = h.Capacity.DiskGB
		}
		c.BuildHosts[name] = h
	}
	cp := &c.Compute
	or(&cp.Image, c.Image)
	if cp.Default.CPU == 0 {
		cp.Default.CPU = 2
	}
	if cp.Default.MemGB == 0 {
		cp.Default.MemGB = 4
	}
	if cp.Default.DiskGB == 0 {
		cp.Default.DiskGB = 10
	}
	if cp.MaxJob.CPU == 0 {
		cp.MaxJob.CPU = largest.CPU
	}
	if cp.MaxJob.MemGB == 0 {
		cp.MaxJob.MemGB = largest.MemGB
	}
	if cp.MaxJob.DiskGB == 0 {
		cp.MaxJob.DiskGB = largest.DiskGB
	}
	dur(&cp.Timeout, time.Hour)
	dur(&cp.MaxTimeout, 6*time.Hour)
	dur(&cp.QueueTimeout, 2*time.Hour)
	dur(&cp.AlertAfter, 10*time.Minute)
	dur(&cp.Every, 5*time.Second)
	dur(&cp.KeepArtifacts, 14*24*time.Hour)
	dur(&cp.KeepLogs, 7*24*time.Hour)
	if cp.PerAgent <= 0 {
		cp.PerAgent = 2
	}
	or(&cp.ArtifactsDir, filepath.Join(c.StateDir, "artifacts"))
	if cp.MaxFetchBytes <= 0 {
		cp.MaxFetchBytes = 4 << 30
	}
	if cp.MaxTaskArtifacts <= 0 {
		cp.MaxTaskArtifacts = 10 << 30
	}
	if cp.MaxJobLog <= 0 {
		cp.MaxJobLog = 50 << 20
	}
	if cp.MaxShipBytes <= 0 {
		cp.MaxShipBytes = 8 << 30
	}
	if cp.MaxShipFiles <= 0 {
		cp.MaxShipFiles = 500000
	}
	if cp.ShipDeny == nil {
		cp.ShipDeny = DefaultShipDeny
	}
	if cp.ShipMBps <= 0 {
		cp.ShipMBps = 10
	}
	dur(&cp.ShipTimeout, 10*time.Minute)
	dur(&cp.StartTimeout, 15*time.Minute)
	dur(&cp.OrphanGrace, 2*time.Minute)
	if cp.MaxArtifactBytes <= 0 {
		cp.MaxArtifactBytes = 1 << 30
	}
	if c.Cache.MaxGB <= 0 {
		c.Cache.MaxGB = 50
	}
	if len(c.Cache.Lockfiles) == 0 {
		c.Cache.Lockfiles = DefaultLockfiles
	}
	p := &c.Projects
	or(&p.PlanPath, ".fleet/plan.yaml")
	or(&p.SpecsDir, "docs/specs")
	or(&p.Base, "main")
	or(&p.LeadModel, "opus")
	dur(&p.ImportEvery, time.Minute)
	dur(&p.ParkAfter, 15*time.Minute)
	dur(&p.LoopCheck, time.Minute)
	if !p.graceSet {
		dur(&p.CloseGrace, 30*time.Minute)
	}
	m := &c.Merge
	or(&m.ReviewModel, "opus")
	or(&m.Strategy, "ff")
	dur(&m.ApprovalTTL, 72*time.Hour)
	s := &c.Snapshots
	dur(&s.Every, 5*time.Minute)
	dur(&s.Keep, 7*24*time.Hour)
	if s.MaxFileBytes <= 0 {
		s.MaxFileBytes = 1 << 20
	}
	if s.Deny == nil {
		s.Deny = SnapshotDeny
	}
	if s.MaxUntracked <= 0 {
		s.MaxUntracked = 5000
	}
	or(&c.Views.Dir, filepath.Join(c.StateDir, "views"))
	if c.Views.MaxDataBytes <= 0 {
		c.Views.MaxDataBytes = 4 << 20
	}
	if c.Views.CommandTimeout <= 0 {
		c.Views.CommandTimeout = 10 * time.Second
	}
	c.Views.CommandTimeout = min(c.Views.CommandTimeout, time.Minute)
	if c.Views.MinEvery == 0 {
		c.Views.MinEvery = 10 * time.Second
	}
	if c.Views.MaxOutputBytes <= 0 || c.Views.MaxOutputBytes > 256<<10 {
		c.Views.MaxOutputBytes = 256 << 10
	}
	or(&p.SkillsDir, filepath.Join(c.StateDir, "skills"))
}

func (c *Config) projectValidate() error {
	for name, h := range c.BuildHosts {
		if !hostAlias.MatchString(name) {
			return fmt.Errorf("build_hosts: %q: want letters, digits, . _ -", name)
		}
		if _, clash := c.Hosts[name]; clash {
			return fmt.Errorf("build_hosts: %q is also an agent host: give the build role its own name", name)
		}
		if err := h.check(name); err != nil {
			return fmt.Errorf("build_hosts: %w", err)
		}
	}
	if err := c.devpodsValidate(); err != nil {
		return err
	}
	if err := c.claudeTokensValidate(); err != nil {
		return err
	}
	cp := c.Compute
	if cp.Default.CPU <= 0 || cp.Default.MemGB <= 0 || cp.Default.DiskGB <= 0 {
		return fmt.Errorf("compute: default needs cpu, mem_gb and disk_gb above 0")
	}
	if len(c.BuildHosts) > 0 && (cp.Default.CPU > cp.MaxJob.CPU || cp.Default.MemGB > cp.MaxJob.MemGB) {
		return fmt.Errorf("compute: default asks for more than max_job gives")
	}
	if cp.Timeout > cp.MaxTimeout {
		return fmt.Errorf("compute: timeout %s is above max_timeout %s", cp.Timeout, cp.MaxTimeout)
	}
	if cp.Every < time.Second {
		return fmt.Errorf("compute: every %s: want at least 1s", cp.Every)
	}
	if err := checkShipDeny(cp.ShipDeny); err != nil {
		return err
	}
	for _, l := range c.Cache.Lockfiles {
		if l.File == "" || l.Dir == "" || l.Install == "" || strings.Contains(l.File, "/") || filepath.IsAbs(l.Dir) {
			return fmt.Errorf("cache: lockfiles: %q: want a file name, a relative dir and an install command", l.File)
		}
	}
	if c.Snapshots.Every < time.Minute {
		return fmt.Errorf("snapshots: every %s: want at least 1m", c.Snapshots.Every)
	}
	if c.Merge.Strategy != "ff" && c.Merge.Strategy != "merge" {
		return fmt.Errorf("merge: strategy %q: want ff or merge", c.Merge.Strategy)
	}
	for repo, u := range c.Merge.PushRemotes {
		if _, err := safegit.URLProtocol(u); err != nil {
			return fmt.Errorf("merge: push_remotes: %s: %w", repo, err)
		}
	}
	if u := c.Merge.PushURL(""); u != "" {
		if _, err := safegit.URLProtocol(u); err != nil {
			return fmt.Errorf("merge: push_remote: %w", err)
		}
	}
	if e := c.Merge.PushTokenEnv; e != "" && !envName.MatchString(e) {
		return fmt.Errorf("merge: push_token_env %q: want an environment variable's name", e)
	}
	if u := c.Merge.PushTokenUser; strings.ContainsAny(u, ":\n\r") {
		return fmt.Errorf("merge: push_token_user: want a user name")
	}
	for _, pat := range c.Merge.Risky {
		if err := CheckRiskyPattern(pat); err != nil {
			return fmt.Errorf("merge: %w", err)
		}
	}
	if u := c.Leads.User; u != "" && (!hostAlias.MatchString(u) || strings.HasPrefix(u, "-")) {
		return fmt.Errorf("leads: user %q: want a user name", u)
	}
	if c.Leads.User != "" && !filepath.IsAbs(c.Leads.TokenDir) {
		return fmt.Errorf("leads: user %s needs token_dir, an absolute directory fleetd writes and %s reads", c.Leads.User, c.Leads.User)
	}
	if s := c.Leads.SharedUser; s != "" && s != SharedUserAccepted {
		return fmt.Errorf("leads: shared_user %q: the only value is %q, which accepts that a lead runs as fleetd's user and can act as the operator", s, SharedUserAccepted)
	}
	if c.Leads.SharedUser != "" && c.Leads.User != "" {
		return fmt.Errorf("leads: shared_user accepts leads running as fleetd's user, but user %s runs them as their own: set only one", c.Leads.User)
	}
	for i, kv := range c.Leads.Env {
		if err := CheckLeadEnv(kv); err != nil {
			return fmt.Errorf("leads: env entry %d: %w", i+1, err)
		}
	}
	if filepath.IsAbs(c.Projects.PlanPath) || strings.HasPrefix(filepath.Clean(c.Projects.PlanPath), "..") {
		return fmt.Errorf("projects: plan_path %q: want a path inside the repo", c.Projects.PlanPath)
	}
	if c.Projects.CloseGrace <= 0 {
		return fmt.Errorf("projects: close_grace %s: want a duration above 0", c.Projects.CloseGrace)
	}
	if c.Views.CommandTimeout < time.Second || c.Views.MinEvery < time.Second {
		return fmt.Errorf("views: command_timeout and min_every want at least 1s")
	}
	return nil
}

// CheckRiskyPattern says why a risky pattern is no glob, nil when it is one: the rules of the merge pipeline's own
// check (daemon.CheckPattern), which config cannot import. Leading slashes and spaces go; a trailing slash is dir/**.
func CheckRiskyPattern(pat string) error {
	n := strings.TrimLeft(strings.TrimSpace(pat), "/")
	if strings.HasSuffix(n, "/") {
		n = strings.TrimRight(n, "/") + "/**"
	}
	if n == "" {
		return fmt.Errorf("risky pattern %q is empty", pat)
	}
	for _, part := range strings.Split(n, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("risky pattern %q: empty, . or .. segment", pat)
		}
		if part == "**" {
			continue
		}
		if strings.Contains(part, "**") {
			return fmt.Errorf("risky pattern %q: ** must be a whole segment", pat)
		}
		if _, err := path.Match(part, ""); err != nil {
			return fmt.Errorf("risky pattern %q: %v", pat, err)
		}
	}
	return nil
}

// BuildHostNames is every build host, sorted.
func (c *Config) BuildHostNames() []string {
	out := make([]string, 0, len(c.BuildHosts))
	for n := range c.BuildHosts {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// checkHostKey wants one public key line: a type and its base64 blob, no options.
func checkHostKey(k string) error {
	f := strings.Fields(k)
	if len(f) < 2 || len(f) > 3 || !(strings.HasPrefix(f[0], "ssh-") || strings.HasPrefix(f[0], "ecdsa-") || strings.HasPrefix(f[0], "sk-")) {
		return fmt.Errorf("want \"ssh-ed25519 AAAA...\"")
	}
	if _, err := base64.StdEncoding.DecodeString(f[1]); err != nil {
		return fmt.Errorf("the key is not base64")
	}
	return nil
}

// KnownHostsLine is the host's known_hosts entry for the address ssh dials, empty when unpinned.
func (h BuildHost) KnownHostsLine(addr string) string {
	f := strings.Fields(h.HostKey)
	if len(f) < 2 {
		return ""
	}
	return addr + " " + f[0] + " " + f[1]
}
