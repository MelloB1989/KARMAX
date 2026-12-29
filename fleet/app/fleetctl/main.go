// Command fleetctl is the agent fleet's CLI.
//
// Every command is an HTTP client of fleetd: on a fleet host it finds fleetd
// through fleet.yaml; anywhere else through FLEETD_URL and FLEET_TOKEN, or
// the fleetd saved for the tailnet it is on now (connect, or found on it),
// reached over the tailnet with no token (Tailscale says who you are). ssh and attach are a websocket to fleetd's
// /v1/term — your keyboard, and no model-callable tool ever wraps them.
// render, up and down run on a fleet host directly, and through fleetd from
// anywhere else (or with --remote).
package fleetctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/recreate"
	"github.com/MelloB1989/karmax/fleet/internal/server"
)

const usage = `fleetctl — the agent fleet (docs/AGENT-FLEET.md)

An <agent> is any worker: an agent's own name is its slot 1, <agent>:k its slot k (agent-01:2).
Flags may come before or after the arguments; "--" ends them. wait, ask, inbox --follow and the
wait on a write's approval ride out a fleetd restart: they say so once on stderr and try again.
So do job run and job log --follow, for 5 minutes; exit 75 then: how the job ended is not known.

Roster and records (fleetd):
  status [--json]                     one row per worker (agent and slot), for the orchestrator
  ls [--json]                         the same, as a table, each agent's slots under it
  quota [--json]                      each subscription's windows, and the agents its quota holds back
                                      (rate-limited, low or reserved) with when that lifts
  quota wait [<agent|account>…] [--all] [--timeout 12h] [--json]
                                      until a hold lifts: on those named, else on every agent held now;
                                      --all: until all of them are free (exit 0; 4 timeout). fleetd also
                                      tells the orchestrator (fleet.agent.quota_held, .quota_reset)
  devpods open [--repo R] [--resume [ID]] [--profile P] [--aws PROFILE]… [--no-aws] [--no-github]
                                      a chat in a temporary container of its own, with your own GitHub and AWS
                                      access handed over when a command there needs it (docs/DEVPODS.md)
  devpods ls [--json] | end <id>      every devpod: who, state, account, its use, since (admins) | end a chat
                                      and destroy its devpod
  claude-tokens [ls] [--json] | use <login> <agent> | free <login>
                                      people's Claude tokens, never a value, and which agent logs in with whose | make
                                      one the login of an agent | take it back; both from the next render and up on.
                                      From an admin's own computer (docs/CLAUDE-TOKENS.md)
  people [--json]                     who may chat and how far each is set up: client version, Claude token, last file
                                      fetched, last seen, open chats; those with something missing first (admins)
  sessions [--json]                   the operator's own Claude Code sessions on fleetd's machine (the desk):
                                      where each is, what it is working on, what it waits for, and
                                      which project a lead leads (full scope)
  sessions peek <name> [--lines 40]   a session's screen now
  sessions tell <name> "<text>" [--from NAME]
                                      a message to a session's Claude Code, over Claude Code's own channel
                                      between sessions; it answers with: fleetctl tell <from> "<text>"
  skills [--json]                     the operator's own Claude Code skills, as fleetd publishes them from its
                                      machine (fleet.yaml skills), and which are installed here
  skills install <name>… | --all [--dir D]
                                      install or update them in ~/.claude/skills (--force replaces a copy
                                      fleetctl did not install); skills sync updates the ones it installed;
                                      skills rm <name>… removes ones it installed
  skills lib <project> ls | add <dir> | rm <name>
                                      a project's skills library on fleetd's machine, which run --skill and
                                      plan.yaml skills: install for a task
  events <agent> [--since 2h] [--json]
  usage [--by agent|model] [--since 7d] [--json]
  history <agent> [-n 20] [--json]
  tasks [--open] [--agent <name>] [-n 50] [--json]
  activity [--since 24h] [--bucket 15m] [--json]
  today [--json]                      tasks closed and spend since local midnight
  archive ls [--since 7d] [--json] | archive show <id> | archive prune --older 180d
  host ls [--json]                    the build hosts: fleet.yaml's and the temporary ones
  host add <name> --spec FILE|- --until TIME
                                      a build host while fleetd runs, until TIME (RFC 3339); the spec is JSON with
                                      the keys of a build_hosts entry. Without "private": true it gets only the jobs
                                      of repos in compute.public_repos that carry no secret and no change not
                                      committed. Kept over a restart. A machine of its own: one that fleetd or
                                      another host uses already is refused
  host rm <name> [--drain 60m]        no new job there from now, wait for those that run, then forget it (exit 0;
                                      4: some still run). --drain 0s stops them and queues them again, once each
  cleanup [--dry-run] [--json]        delete what finished work left unused for cleanup.stale (7d): agents'
                                      checkouts, scratch and caches, the shared code's .worktrees/<agent>, old
                                      archives; never work found nowhere else. fleetd also runs it daily.
                                      A done task's ignored files are not rescued (cleanup --help)
  cleanup release <task|path> [--drop]  a task's worktrees kept (for review) are no task's; --drop rescues
                                      each a last time, then removes it

Work (fleetd):
  run <brief…|-> [--repo R] [--branch B] [--project P] [--kind K] [--agent A] [--model M] [--skill S]… [--task ID] [--from NAME] [--queue 30m] [--attach P]… [--wait] [--timeout 2h] [--json] [--brief-file F]
                                      pick a free agent, record the task, deliver the brief; prints the
                                      task id and agent. Brief "-" reads stdin. --wait then waits for the
                                      report (exit 0; 3 down/cooling/disabled; 4 timeout); no free agent: exit 5.
                                      --attach (repeatable) copies files into /work/inbox/<task>/ before the brief;
                                      --project files the task under a project
  pick [--repo R] [--json]            who a run would pick and why the others were passed over (exit 5: none free)
  give <agent> --task <id> <brief…>   record a task and deliver its brief; the agent reports to you
  assign <agent> --task <id> [--brief <text>] [--from <name>]
  inbox [--as NAME] [--after <id>] [--follow] [--json]   what was sent to this session and to the operator
                                      (labelled), or only to NAME with --as
  wait [<agent>] [--task <id>] [--after N | --new [--as NAME]] [--timeout 30m] [--json]
                      with --task the agent is optional; it returns the agent's first report after the
                      task's latest instruction (brief, follow-up), to whomever it was sent, and ends
                      with the exact command that waits for what comes next. --new returns only the
                      messages NAME (this session) has not been handed yet, however often you call it
  request <role|person> --kind K "<text>"  ask a person of a project; request ls, request answer, request withdraw (request --help);
  answer <task> <text…> [--from NAME]  answer the question the agent is blocked on (its ask returns the text);
                                      with nothing blocked it is sent as a follow-up
  result <task> [--json]   the task's conversation (brief, reports, follow-ups) and its branch's commits
                                      until it reports, its task closes, or it stops
                                      (exit 0; 3 down/cooling/disabled; 4 timeout)
  done <agent> | --task <id> [--task <id>] [--outcome done] [--branch b] [--pr url] [--keep-session]
                                      [--learned "<fact>"|none]... (a lead says it when it closes a plan task as done)
                                      --keep-session closes the task without archiving or rotating the session
  followup <task> <text…> [--from <name>] more instructions for the agent on an open task, or one fleetd closed by itself
  cancel <task> [--from <name>] [--reason <text>] interrupt the agent and close the task as cancelled
  tell <name> <text…> [--from <name>] [--kind report|question|progress]  message a session on another host
  ask <question…> [--timeout 30m]     for agents: ask whoever gave you the task, and block until the answer
                                      arrives (printed to stdout); on timeout say so, exit 4
  cp <local>... <agent>[:<dir>]       copy files and directories into an agent's container (default /work/inbox/);
  cp <agent>:<path> [<localdir>]      or out of it. Under /work or /tmp only; symlinks are copied as links and
                                      never out of the tree; a guest: only its lent agents, not at work for others
  files ls | files get <id> [--to P]   from inside a session: the files people attached to what they wrote to it, and
                                      one of them again (into a new folder of /tmp, or to P)
  sync [--delete] [--dry-run] [--exclude P] <localdir> <agent>:<dir>   (or the reverse) rsync through fleetd
                                      (full scope; needs rsync here and in the image); --idle-timeout D (5m; 0 for none)
                                      stops a sync when nothing has moved either way for D
  rsh <agent> <cmd…>                  run a command in the container, stdin and stdout streamed (rsync -e; full scope)

Projects (fleetd):
  project add <id> --repo R [--plan P] [--base B]
                                      register a project: fleetd starts its lead and imports its plan
  project ls [--all] [--json] | project show <id> [--json]
                                      projects and their milestones, tasks, open links and loops
  project import <id>                 read the plan from its base now
  project dispatch <id> <plan-task>   start a plan task now
  project task <id> <plan-task> --by <task>
                                      a ready plan task's work is done or running as that task: the plan takes it over
  project close <id> [--now]          close a done project after its grace (--now: at once); its lead's conversation is kept
  project close <id> --outcome shipped|dropped [--merged a,b] [--reason R] [--now]
                                      close a project that is over: the named plan tasks are merged, the others cancelled
                                      (shipped without --merged: those in review are merged); open tasks, merges,
                                      approvals or jobs refuse it, and so does a lead in a turn (--now: not)
  project lead <id> --restart         give an active project its missing lead back, in its conversation
  project reopen <id>                 reopen a closed project: a new lead token, its conversation resumed
  threads [--project P] [--task T] [--agent A] [--kind K] [--thread N] [--follow] [--json]
                                      messages between agents; --follow keeps printing new ones
  block --on <task|plan-task> "<what you need>" [--park --handoff FILE]
                                      for agents: your task waits on another's, and its agent is told
  park --handoff FILE | park "<where you got to>"
                                      for agents: free your slot with a handoff; fleetd resumes the session
                                      when its links resolve
  diff <task> [--snapshot N | --commit H] [--stat] [--path P] [--color]
                                      a task's diff: its branch against its base, a snapshot of its
                                      uncommitted work, or one commit; --stat lists files, commits, snapshots

Who you are: --from NAME, else FLEET_SESSION, else the fleet container's name, else the Claude Code
session you run in (cc-<first 8 of CLAUDE_CODE_SESSION_ID>), else operator. A session's name is an inbox:
reports and questions to it are filed under the task, and wait/inbox read them.
  rotate <agent> [--dry-run]          archive its session, start fresh (--dry-run says what it would close)
  restore <archive-id> [--agent <name>]
  enable <agent>                      after fixing a disabled subscription
  model <agent> [<model>|--reset]     show the model an agent is set to run (default, override, live); with a
                                      model (sonnet, opus, haiku, fable or a full id) set a persistent override that
                                      survives fleetd restarts; --reset clears it. run --model M gives one task's
                                      session that model, and the agent goes back when the task closes

The operator's integrations (KARMAX gateway; fleetd holds KARMAX's token, never the agent):
  karmax tools [--json]               the KARMAX tools you may call, each read or write
  karmax call <tool> [k=v | k:=<json>]… [--json-args '{}'] --reason "<why>" [--timeout 30m] [--json]
                                      a read runs at once; a write waits for the orchestrator's
                                      approval, then runs and prints the result (refused or expired:
                                      exit 1, with why). k=v is a string; k:=5 or k:=true is JSON
  approvals [--all] [-n 50] [--json]  requests waiting for a decision (full scope)
  approve <id> [--code <code> | --code - (read from stdin)] | deny <id> --reason "<why>" [--by <name>]
                                      decide on one (full scope; never on your own request)

Repos (the gate on the git fleetd runs in them):
  repo ls [--json]                    each repo under the code root: clean, trusted, untrusted
                                      (url rewrites, git-lfs and the like, until trusted), changed
                                      since trusted, or refused (keys trust never covers)
  repo trust <repo>                   the operator, at a terminal: trust the repo's git config as it
                                      is now; any change to it refuses the repo again

Secrets (fleetd; a value is never listed, logged or put in an event):
  secret put <name> [--file <path>] [--allow-short]
                                      store one, the value from stdin (one trailing newline dropped)
                                      or the file as it is; replaces one of that name. One under 8
                                      bytes is refused unless --allow-short, and then never redacted
  secret ls [--json]                  names, grants and last read; never values
  secret grant <name> --task T | --agent A | --project P [--ttl 2h] [--yes] [--from me]
                                      let that task's agent, that agent, or the agent of any open
                                      task of that project read it; a task's grant ends when the
                                      task closes, any grant at its ttl. A task a project's lead
                                      gave is refused without --yes: it opens the secret to them
  secret revoke <name> --task T | --agent A | --project P | secret rm <name>
  secret audit [--name S] [--since 24h] [--json]
                                      every release of a value: when, which secret, to which agent,
                                      task, project or job, and how (exec, job; log: an older read)
  An agent, while granted, on a task the operator or the orchestrator gave it:
  secret exec NAME=<secret>… -- <cmd> [args…]  run cmd with each secret in its environment, the only
                                      way to a value (there is no get); a release is logged before it

The engine (caveman "Read less", in an agent container; agent-run starts it):
  engine serve [--listen 127.0.0.1:8787] [--home /work/.caveman] [--trim LEVEL]
                                      the loopback proxy that trims tool output before Claude reads it;
                                      foreground, logs to stderr; refuses a non-loopback --listen.
                                      FLEET_ENGINE_TRIM sets the trim level
  engine status                       health, version and the recovery store's size
  engine retrieve <ccr_handle>        the original text the engine trimmed
  engine mcp                          a stdio MCP server with caveman_retrieve, for Claude

The TUI (plain fleetctl on a terminal opens it):
  tui [--demo [--guest]] [--no-anim]  the fleet full-screen and live: agents, tasks, events, quota;
                                      --demo runs on a made-up fleet (--guest: as a guest sees it);
                                      NO_COLOR or --no-anim keeps it still; FLEETCTL_NO_SPLASH=1
                                      skips the launch animation

Your keyboard:
  ssh <agent> [--type] [--shell] [--force]
                                      the live session in this terminal, from any machine, through fleetd:
                                      watch it (read-only), --type (one typist per agent; --force, admins
                                      only, makes the typist a watcher) or --shell in its container.
                                      Ctrl-] leaves (q or Esc too, when watching)
  attach <agent>                      the same as ssh --type
  prompt <agent> <text…>              type into it, as you (fleetd)
  peek <agent> [-n 80]                its last lines (fleetd)

The operator's memory (fleetd; read-only; an agent only on the operator's tasks):
  memory recall "<query>" [--limit N] [--json]   search it
  memory suggest "<fact>" [--why "<why>"]        propose a fact; the orchestrator decides whether to save it
  mcp                                 a stdio MCP server with memory_recall, memory_suggest and the
                                      karmax tools, those your scope may use (whoami):
                                      claude mcp add --scope user fleet -- fleetctl mcp

Devices (admins: fleetd's own machine with the full token, or a device tagged admin):
  access [--json]                     tagged devices (admin, or guest with lent agents) and devices that asked
  access admin <device>               everything, as the full token; drops a guest's lends
  access lend <device> <agent>…       a guest: only these sandbox agents, its own tasks
  access unlend <device> <agent>… | access revoke <device>
                                      <device>: its tailnet name, a short name that is one device's, or its id

About fleetd:
  connect http://<host>:7878          from a machine on the tailnet: save that fleetd as this tailnet's,
                                      and say who it knows you as (no token: Tailscale says)
  fleets [--json] | fleets forget <tailnet>
                                      the fleetd saved for each tailnet, how traffic flows to the
                                      current one (direct, LAN | direct | relay <region>), when reached
  fleets use <fleet>                  switch Tailscale to that fleet's tailnet and wait until its fleetd
                                      answers (<fleet>: its tailnet, name or host; not on a fleet host)
  fleets name <fleet> <label>         a friendlier name for a fleet ("" clears it)
  whoami                              which scope this token has
  api                                 every route and the scopes it allows
  guide | skill install [--dir D] [--print] [--force]
                                      the guide; install it for Claude Code, with the fleet-memory
                                      skill for the operator and agents (a guest's is removed)

The console (fleet-console on its host, reached over ssh; or FLEET_CONSOLE_URL + FLEET_CONSOLE_TOKEN):
  console snapshot [--json]           agents, tools, load, and every source with its age
  console watch [--json]              the snapshot, then patches, one JSON object per line
  console term <agent>                an agent's terminal bytes, raw, to stdout
  console attach <agent>              the console's own keyboard on PC2's agents (one controller; Ctrl-])
  console health [--json]             the sources and their ages

Setup (on a fleet host directly, else through fleetd; --remote forces fleetd; up --when-idle and
the up plan are host-side):
  render [--out <dir>]                env files, compose files, briefs
  up [--dry-run|--plan] [--when-idle [--timeout 2h]] [<host>…] | down [<host>…]
                                      docker compose, per host. up first lists the containers it
                                      will recreate and why (image, env, brief); --dry-run stops there; --when-idle
                                      recreates each agent alone, once none of its slots works or holds a task
  image build [--tag T] [--src <repo>]  docker build of packaging/fleet/Dockerfile, its UID, GID, user,
                                      home and Claude Code version from fleet.yaml; prints the command first
  image ship <host> [--tag T]         docker save | docker --context <host> load (fleet host only)
`

// Main is the whole program: cmd and a fork's own main call it.
func Main() {
	if len(os.Args) < 2 || os.Args[1] == "-h" || os.Args[1] == "--help" || os.Args[1] == "help" {
		// Plain fleetctl on a terminal is the TUI.
		if len(os.Args) < 2 && stdioIsTerminal() {
			os.Args = append(os.Args, "tui")
		} else {
			fmt.Print(usage)
			return
		}
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		var ec exitCode
		if errors.As(err, &ec) {
			os.Exit(ec.code)
		}
		fmt.Fprintln(os.Stderr, "fleetctl:", err)
		os.Exit(1)
	}
}

// exitCode ends fleetctl with a code that says why, with nothing printed.
type exitCode struct{ code int }

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", e.code) }

func configPath() string {
	if p := os.Getenv("FLEET_CONFIG"); p != "" {
		return p
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "fleet.yaml")
}

func loadConfig() (*config.Config, error) {
	c, err := config.Load(configPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no fleet.yaml at %s (set FLEET_CONFIG); this command runs on a fleet host", configPath())
	}
	return c, err
}

// warnConfig prints what fleet.yaml let through but should be fixed, e.g. too little memory for an agent's slots.
func warnConfig(w io.Writer, c *config.Config) {
	for _, s := range c.Warnings {
		fmt.Fprintln(w, "warning: "+s)
	}
}

// client finds fleetd: FLEETD_URL and FLEET_TOKEN (or FLEET_TOKEN_FILE) from the environment, else
// fleet.yaml's listen address and the env file's token, else (no fleet.yaml:
// not a fleet host) the fleetd saved for the current tailnet, with no token.
type client struct {
	base, token string
	timeout     time.Duration // 0: six minutes
	// agent, in an agent's container, proves which agent calls (identity).
	agent string
	// tailnet is the one base was saved for; reached when it last answered,
	// and looked once discovery ran again because it did not.
	tailnet, host string
	reached       time.Time
	looked        bool
}

func newClient() (*client, error) {
	c := &client{base: os.Getenv("FLEETD_URL"), token: os.Getenv("FLEET_TOKEN")}
	// A token given in the environment is the only one: never the config's, even when it is empty (a lead's is scoped).
	_, given := os.LookupEnv("FLEET_TOKEN")
	if file, ok := os.LookupEnv("FLEET_TOKEN_FILE"); ok {
		given = true
		if c.token == "" && file != "" {
			b, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("FLEET_TOKEN_FILE: %w", err)
			}
			c.token = strings.TrimSpace(string(b))
		}
	}
	if key := os.Getenv("FLEET_AGENT_KEY"); key != "" {
		name := os.Getenv("FLEET_NAME") // the worker; its container's key
		if name == "" {
			name = os.Getenv("FLEET_AGENT")
		}
		c.agent = identity.Value(name, key)
	}
	// A sandbox's one credential is its sandbox key: its token, and with its
	// worker's name the proof of which slot calls.
	if key := os.Getenv("FLEET_SANDBOX_KEY"); key != "" && c.token == "" {
		name := os.Getenv("FLEET_NAME")
		if name == "" {
			name = os.Getenv("FLEET_AGENT")
		}
		c.token = key
		if name != "" {
			c.agent = identity.Value(name, key)
		}
	}
	if _, err := os.Stat(configPath()); errors.Is(err, os.ErrNotExist) && c.token == "" {
		// Not a fleet host: the tailnet says who this is.
		if c.base == "" {
			if err := c.tailnetFleet(); err != nil {
				return nil, err
			}
		}
		c.base = strings.TrimRight(c.base, "/")
		return c, nil
	}
	if c.base == "" || (c.token == "" && !given) {
		cfg, err := loadConfig()
		if err != nil {
			return nil, fmt.Errorf("set FLEETD_URL and FLEET_TOKEN, or %w", err)
		}
		if c.base == "" {
			c.base = "http://" + cfg.Listen
		}
		if c.token == "" && !given {
			env, _ := outbound.ReadEnv(cfg.EnvFile)
			c.token = env[cfg.TokenEnv]
		}
	}
	c.base = strings.TrimRight(c.base, "/")
	return c, nil
}

func (c *client) do(method, path string, in, out any) error {
	err := c.send(method, path, in, out)
	if c.moved(err) {
		err = c.send(method, path, in, out)
	}
	if err == nil {
		c.reachedNow()
	}
	return err
}

func (c *client) send(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.agent != "" {
		req.Header.Set(identity.Header, c.agent)
	}
	req.Header.Set("Content-Type", "application/json")
	timeout := c.timeout
	if timeout == 0 {
		timeout = 6 * time.Minute
	}
	// A connect fleetd does not answer (its host is down) fails in seconds,
	// not the minutes TCP would wait: callers retry, or queue (tell).
	// One request, one connection: kept, each would stay open for good, for no other call has this transport.
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, DisableKeepAlives: true}
	resp, err := (&http.Client{Timeout: timeout, Transport: tr}).Do(req)
	if err != nil {
		return fmt.Errorf("fleetd unreachable at %s: %w", c.base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return &statusError{Code: resp.StatusCode, msg: e.Error, Body: b}
		}
		return &statusError{Code: resp.StatusCode, msg: "fleetd: " + resp.Status, Body: b}
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// statusError is fleetd answering with an error status.
type statusError struct {
	Code int
	msg  string
	Body []byte // the response, for callers that read more than the message
}

func (e *statusError) Error() string { return e.msg }

// Status is the HTTP status fleetd answered (the TUI's Files tab tells a
// refusal from a link that broke by it).
func (e *statusError) Status() int { return e.Code }

// refused is an answer that retrying cannot change: the token is wrong.
func refused(err error) bool {
	var se *statusError
	return errors.As(err, &se) && (se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden)
}

// inboxNames is whose inboxes `inbox` reads: the one named with --as, or by
// default this session's and the operator's (labelled), so nothing sent to
// "operator" is missed. A caller with no session name of its own reads the
// operator's.
func inboxNames(as string) []string {
	if as != "" {
		return []string{as}
	}
	if me := sessionName(); me != "operator" {
		return []string{me, "operator"}
	}
	return []string{"operator"}
}

// fetchInboxes is the messages after an id in each inbox, oldest first.
func fetchInboxes(c *client, names []string, after int64) ([]ledger.Relay, error) {
	if len(names) == 0 {
		names = []string{"operator"}
	}
	var all []ledger.Relay
	for _, n := range names {
		var msgs []ledger.Relay
		if err := c.do("GET", inboxPath(n, after), nil, &msgs); err != nil {
			return nil, err
		}
		all = append(all, msgs...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	return all, nil
}

// printInboxMessage is printMessage, with whose inbox it came to when
// several are read at once.
func printInboxMessage(m ledger.Relay, asJSON, label bool) {
	if label && !asJSON {
		fmt.Printf("[to %s] ", m.To)
	}
	printMessage(m, asJSON)
}

// inboxPath is the route to an inbox's messages after an id: the operator's
// unless a session is named.
func inboxPath(as string, after int64) string {
	q := url.Values{"after": {fmt.Sprint(after)}}
	if as != "" && as != "operator" {
		q.Set("to", as)
	}
	return "/v1/inbox?" + q.Encode()
}

// restartNotice says once on errOut that fleetd is not answering and the call
// will be tried again, however many tries the outage takes.
type restartNotice struct{ said bool }

func (n *restartNotice) say(errOut io.Writer) {
	if !n.said {
		fmt.Fprintln(errOut, "fleetd unreachable, retrying")
		n.said = true
	}
}

// followInbox prints the operator's inbox after the given id, and keeps
// printing as it grows. A failed poll (fleetd restarting) is one line on
// errOut (once) and a retry, 1 s doubling to 15 s, from the last id; only an
// answer fleetd means (a refused token) or ctx ends it.
func followInbox(ctx context.Context, c *client, names []string, after int64, asJSON bool, errOut io.Writer, sleep func(context.Context, time.Duration) error) error {
	const poll, minBack, maxBack = 2 * time.Second, time.Second, 15 * time.Second
	back := minBack
	var notice restartNotice
	for {
		msgs, err := fetchInboxes(c, names, after)
		if err != nil {
			if !retryable(err) {
				return err
			}
			notice.say(errOut)
			if err := sleep(ctx, back); err != nil {
				return nil
			}
			back = min(back*2, maxBack)
			continue
		}
		back, notice = minBack, restartNotice{}
		for _, m := range msgs {
			printInboxMessage(m, asJSON, len(names) > 1)
			after = m.ID
		}
		if err := sleep(ctx, poll); err != nil {
			return nil
		}
	}
}

// retryable is a failed call another try may fix: fleetd not answering (it
// restarting) or a proxy's 502/503/504. Anything fleetd answered — a refused
// token, "no task T1" — stands.
func retryable(err error) bool {
	var se *statusError
	if !errors.As(err, &se) {
		return true
	}
	return se.Code == http.StatusBadGateway || se.Code == http.StatusServiceUnavailable || se.Code == http.StatusGatewayTimeout
}

// waitFor is `fleetctl wait`: from the inbox position after (-1: the end, now)
// until the agent reports, its task closes or it stops. fleetd restarting
// mid-wait is a line on errOut and a retry, 1 s doubling to 15 s, within the
// one timeout; only an answer (refused token, no such task) ends it early.
func waitFor(ctx context.Context, c *client, agent, task string, after int64, timeout time.Duration, errOut io.Writer, sleep func(context.Context, time.Duration) error) (daemon.WaitResult, error) {
	return waitAs(ctx, c, "", agent, task, after, timeout, errOut, sleep)
}

// waitAs is waitFor that, with a reader (a session's name), returns only the
// messages that reader has not been handed: fleetd keeps their cursor.
func waitAs(ctx context.Context, c *client, reader, agent, task string, after int64, timeout time.Duration, errOut io.Writer, sleep func(context.Context, time.Duration) error) (daemon.WaitResult, error) {
	const minBack, maxBack = time.Second, 15 * time.Second
	deadline := time.Now().Add(timeout)
	back := minBack
	var notice restartNotice
	retry := func(err error) (bool, error) { // true: try again
		if !retryable(err) {
			return false, err
		}
		if !time.Now().Add(back).Before(deadline) {
			return false, nil // no time left for another try: the wait timed out
		}
		notice.say(errOut)
		if err := sleep(ctx, back); err != nil {
			return false, err
		}
		back = min(back*2, maxBack)
		return true, nil
	}
	if after < 0 { // only what arrives from now on
		for {
			var msgs []ledger.Relay
			err := c.do("GET", "/v1/inbox", nil, &msgs)
			if err == nil {
				after = 0
				if len(msgs) > 0 {
					after = msgs[len(msgs)-1].ID
				}
				break
			}
			if again, err := retry(err); !again {
				if err != nil {
					return daemon.WaitResult{}, err
				}
				return daemon.WaitResult{Reason: "timeout"}, nil
			}
		}
	}
	left := timeout
	for first := true; ; first = false {
		if !first { // a retry waits only for what is left of the one timeout
			if left = time.Until(deadline); left <= 0 {
				return daemon.WaitResult{Reason: "timeout"}, nil
			}
		}
		c.timeout = left + 30*time.Second
		q := url.Values{"task": {task}, "after": {fmt.Sprint(after)}, "timeout": {left.Round(time.Millisecond).String()}}
		if agent != "" {
			q.Set("agent", agent)
		}
		if reader != "" {
			q.Set("new", reader)
		}
		var r daemon.WaitResult
		err := c.do("GET", "/v1/wait?"+q.Encode(), nil, &r)
		if err == nil {
			return r, nil
		}
		if again, err := retry(err); !again {
			if err != nil {
				return daemon.WaitResult{}, err
			}
			return daemon.WaitResult{Reason: "timeout"}, nil
		}
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// flags parses a subcommand's flags, allowing them before, between or after
// the positional args (Go's flag package stops at the first positional). A
// "--" ends the flags: what follows is positional as it stands, even if it
// starts with a dash. A lone "-" is positional (run's stdin brief).
func flags(name string, args []string, def func(*flag.FlagSet)) (*flag.FlagSet, []string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	def(fs)
	fs.VisitAll(func(f *flag.Flag) {
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		if nameFlags[f.Name] && !(ok && b.IsBoolFlag()) {
			f.Value = valueFlag{f.Value}
		}
	})
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			return nil, nil, err
		}
		rest := fs.Args()
		if used := len(args) - len(rest); used > 0 && args[used-1] == "--" {
			return fs, append(pos, rest...), nil
		}
		args = rest
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	return fs, pos, nil
}

// nameFlags are the flags whose value is a name or an id; the others take any text.
var nameFlags = map[string]bool{"agent": true, "as": true, "base": true, "branch": true, "by": true, "from": true, "kind": true,
	"model": true, "name": true, "on": true, "project": true, "repo": true, "secret": true, "skill": true, "tag": true, "task": true}

// valueFlag refuses a value that looks like the next flag, taken for this one's by mistake.
type valueFlag struct{ flag.Value }

func (v valueFlag) Set(s string) error {
	if len(s) > 1 && s[0] == '-' { // a lone "-" means stdin
		return errors.New("a value may not start with '-': was this flag's value left out?")
	}
	return v.Value.Set(s)
}

func need(pos []string, n int, what string) error {
	if len(pos) < n {
		return fmt.Errorf("usage: fleetctl %s", what)
	}
	return nil
}

func run(cmd string, args []string) error {
	switch cmd {
	case "status", "ls":
		var asJSON bool
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out struct {
			Agents       []daemon.Row    `json:"agents"`
			Orchestrator *outbound.Quota `json:"orchestrator"`
			Warnings     []string        `json:"warnings,omitempty"`
		}
		if err := c.do("GET", "/v1/status", nil, &out); err != nil {
			return err
		}
		if asJSON || cmd == "status" && !isTerminal() {
			return printJSON(out)
		}
		for _, w := range out.Warnings {
			fmt.Fprintln(os.Stderr, "warning: "+w)
		}
		return table(out.Agents, out.Orchestrator)

	case "quota":
		return quotaCmd(args)
	case "devpods":
		return devpodsCmd(args)
	case "people":
		return peopleCmd(args)
	case "claude-tokens":
		return claudeTokensCmd(args)
	case "sessions":
		return sessionsCmd(args)
	case "skills":
		return skillsCmd(args)
	case "desk":
		return deskCmd(args)

	case "events":
		var since string
		var asJSON bool
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.StringVar(&since, "since", "2h", "")
			fs.BoolVar(&asJSON, "json", false, "")
		})
		if err != nil {
			return err
		}
		agentName := ""
		if len(pos) > 0 {
			agentName = pos[0]
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var evs []ledger.Event
		if err := c.do("GET", "/v1/events?agent="+url.QueryEscape(agentName)+"&since="+url.QueryEscape(since), nil, &evs); err != nil {
			return err
		}
		if asJSON {
			return printJSON(evs)
		}
		for _, e := range evs {
			fmt.Printf("%s  %-9s %-24s %s %s\n", e.At.Local().Format("01-02 15:04:05"), e.Agent, e.Kind, short(e.Session), e.Detail)
		}
		return nil

	case "usage":
		var by, since string
		var asJSON bool
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.StringVar(&by, "by", "agent", "")
			fs.StringVar(&since, "since", "7d", "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var rows []ledger.UsageRow
		if err := c.do("GET", "/v1/usage?by="+url.QueryEscape(by)+"&since="+url.QueryEscape(since), nil, &rows); err != nil {
			return err
		}
		if asJSON {
			return printJSON(rows)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintf(w, "%s\tREQUESTS\tINPUT\tOUTPUT\tCACHE READ\tCACHE WRITE\tLIST PRICE $\n", strings.ToUpper(by))
		for _, r := range rows {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%.2f\n", r.Key, r.Requests, r.Input, r.Output, r.CacheRead, r.CacheCreation, r.CostUSD)
		}
		fmt.Fprintln(w, "(list-price estimate; subscriptions are not billed per token)")
		return w.Flush()

	case "history":
		var n int
		var asJSON bool
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.IntVar(&n, "n", 20, "")
			fs.BoolVar(&asJSON, "json", false, "")
		})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "history <agent>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var rows []ledger.Session
		if err := c.do("GET", fmt.Sprintf("/v1/history?agent=%s&n=%d", url.QueryEscape(pos[0]), n), nil, &rows); err != nil {
			return err
		}
		if asJSON {
			return printJSON(rows)
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "ENDED\tSESSION\tTASK\tREASON\tTURNS\tOUTPUT\tARCHIVE")
		for _, s := range rows {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%d\t%s\n", s.Ended.Local().Format("01-02 15:04"), short(s.ID), dash(s.Task),
				s.Reason, s.Turns, s.Output, dash(s.ArchiveID))
		}
		return w.Flush()

	case "archive":
		return archiveCmd(args)

	case "assign", "give":
		var task, brief, from string
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.StringVar(&task, "task", "", "")
			fs.StringVar(&brief, "brief", "", "")
			fs.StringVar(&from, "from", "operator", "")
		})
		if err != nil {
			return err
		}
		use := "assign <agent> --task <id> [--brief <text>] [--from <name>]"
		if cmd == "give" {
			use = "give <agent> --task <id> <brief…>"
			brief = strings.Join(pos[min(1, len(pos)):], " ")
			if strings.TrimSpace(brief) == "" {
				return errors.New("usage: fleetctl " + use)
			}
			brief = fmt.Sprintf("Task %s from %s. %s", task, from, brief)
		}
		if err := need(pos, 1, use); err != nil {
			return err
		}
		if task == "" {
			return errors.New("usage: fleetctl " + use)
		}
		return post("/v1/assign", map[string]string{"agent": pos[0], "task": task, "from": from, "brief": brief})

	case "inbox":
		var after int64
		var follow, asJSON bool
		var as string
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.StringVar(&as, "as", "", "")
			fs.Int64Var(&after, "after", 0, "")
			fs.BoolVar(&follow, "follow", false, "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		if follow {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return followInbox(ctx, c, inboxNames(as), after, asJSON, os.Stderr, sleepCtx)
		}
		names := inboxNames(as)
		msgs, err := fetchInboxes(c, names, after)
		if err != nil {
			return err
		}
		for _, m := range msgs {
			printInboxMessage(m, asJSON, len(names) > 1)
		}
		return nil

	case "wait":
		var task, as string
		var timeout time.Duration
		var asJSON, onlyNew bool
		after := int64(-1)
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
			as = sessionName()
			fs.StringVar(&as, "as", as, "")
			fs.BoolVar(&onlyNew, "new", false, "")
			fs.StringVar(&task, "task", "", "")
			fs.DurationVar(&timeout, "timeout", 30*time.Minute, "")
			fs.Int64Var(&after, "after", -1, "")
			fs.BoolVar(&asJSON, "json", false, "")
		})
		if err != nil {
			return err
		}
		agent := ""
		if len(pos) > 0 {
			agent = pos[0]
		}
		if agent == "" && task == "" {
			return errors.New("usage: fleetctl wait [<agent>] [--task <id>] [--after N | --new [--as NAME]] [--timeout 30m]")
		}
		if onlyNew && task == "" {
			return errors.New("fleetctl wait --new needs a --task")
		}
		if task != "" && after < 0 {
			after = 0 // the server resolves it: the answer to the latest instruction
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		who := agent
		if who == "" {
			who = "task " + task
		}
		reader := ""
		if onlyNew {
			reader = as
		}
		r, err := waitAs(context.Background(), c, reader, agent, task, after, timeout, os.Stderr, sleepCtx)
		if err != nil {
			return err
		}
		if asJSON {
			_ = printJSON(r)
		} else {
			switch r.Reason {
			case "message":
				printMessage(*r.Message, false)
				if task != "" {
					fmt.Println(nextWait(task, r.Message.ID, onlyNew, as))
				}
			case "closed":
				fmt.Printf("task %s closed: %s %s\n", r.Task.ID, r.Task.Outcome, r.Task.Branch)
			case "phase":
				fmt.Printf("%s is %s\n", who, r.Phase)
			case "timeout":
				fmt.Printf("no word from %s in %s\n", who, timeout)
			}
		}
		switch r.Reason {
		case "phase":
			return exitCode{3}
		case "timeout":
			return exitCode{4}
		}
		return nil

	case "result":
		return result(args)

	case "guide":
		return guideCmd(args)

	case "memory":
		return memoryCmd(args)

	case "access":
		return accessCmd(args)
	case "cleanup":
		return cleanupCmd(args)
	case "mcp":
		return mcpCmd(args)
	case "engine":
		return engineCmd(args)
	case "skill":
		return skillCmd(args)

	case "connect":
		return connectCmd(args)
	case "fleets":
		return fleetsCmd(args)

	case "whoami":
		return getAndPrint(args, "/v1/whoami", func(raw json.RawMessage) error {
			var w struct{ Scope, Name, Memory string }
			_ = json.Unmarshal(raw, &w)
			fmt.Printf("%s (scope %s)\n", w.Name, w.Scope)
			if w.Memory != "" {
				fmt.Printf("memory: %s\n", w.Memory)
			}
			return nil
		})

	case "api":
		return getAndPrint(args, "/v1", func(raw json.RawMessage) error {
			var idx []server.Route
			if err := json.Unmarshal(raw, &idx); err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
			for _, r := range idx {
				fmt.Fprintf(w, "%s\t%s\n", r.Route, strings.Join(r.Scopes, ","))
			}
			return w.Flush()
		})

	case "done":
		var tasks, learned repeated
		var outcome, branch, pr string
		var keep bool
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.BoolVar(&keep, "keep-session", false, "")
			fs.Var(&tasks, "task", "")
			fs.Var(&learned, "learned", "")
			fs.StringVar(&outcome, "outcome", "done", "")
			fs.StringVar(&branch, "branch", "", "")
			fs.StringVar(&pr, "pr", "", "")
		})
		if err != nil {
			return err
		}
		agent := ""
		if len(pos) > 0 {
			agent = pos[0]
		} else if len(tasks) == 0 {
			return errors.New("usage: fleetctl done <agent> [--task <id>] [--keep-session] | done --task <id> [--task <id>…]")
		}
		if len(tasks) <= 1 {
			c, err := newClient()
			if err != nil {
				return err
			}
			in := map[string]any{"agent": agent, "task": tasks.first(), "outcome": outcome, "branch": branch, "pr": pr, "keep_session": keep}
			if len(learned) > 0 {
				in["learned"] = learned
			}
			if err := doAgain(c, "POST", "/v1/done", in, nil); err != nil {
				return err
			}
			fmt.Println("ok")
			return nil
		}
		if len(learned) > 0 {
			return errors.New("done with --learned closes one task: what it says is of that step")
		}
		// Several tasks: each is closed by its own id, so an agent, branch or PR would apply to all of them.
		if agent != "" || branch != "" || pr != "" {
			return errors.New("done with several --task closes each by its id alone: drop the agent, --branch and --pr, or close one task at a time")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var failed []error
		for _, id := range tasks {
			if err := doAgain(c, "POST", "/v1/done", map[string]any{"task": id, "outcome": outcome, "agent": "", "branch": "", "pr": "", "keep_session": keep}, nil); err != nil {
				failed = append(failed, fmt.Errorf("%s: %w", id, err))
				continue
			}
			fmt.Println("ok " + id)
		}
		return errors.Join(failed...)

	case "tui":
		return tuiCmd(args)

	case "karmax":
		return karmaxCmd(args)
	case "approvals":
		return approvalsCmd(args)
	case "approve", "deny":
		return decideCmd(cmd, args)

	case "run":
		return runCmd(args)
	case "pick":
		return pickCmd(args)
	case "files":
		return filesCmd(args) // attached.go
	case "cp":
		return cpCmd(args)
	case "rsh":
		return rshCmd(args)
	case "sync":
		return syncCmd(args)
	case "followup", "cancel":
		return followupCmd(cmd, args)

	case "ask":
		return askCmd(args)
	case "answer":
		return answerCmd(args)
	case "request":
		return requestCmd(args)
	case "secret":
		return secretCmd(args)
	case "repo":
		return repoCmd(args)

	case "tell":
		return tellCmd(args) // tell.go

	case "enable":
		_, pos, err := flags(cmd, args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, cmd+" <agent>"); err != nil {
			return err
		}
		return post("/v1/"+cmd, map[string]string{"agent": pos[0]})

	case "model":
		return modelCmd(args)

	case "rotate":
		var dry bool
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) { fs.BoolVar(&dry, "dry-run", false, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "rotate <agent> [--dry-run]"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out struct {
			Closes string `json:"closes"`
			When   string `json:"when"`
		}
		if err := c.do("POST", "/v1/rotate", map[string]any{"agent": pos[0], "dry_run": dry}, &out); err != nil {
			return err
		}
		verb := "rotating"
		if dry {
			verb = "would rotate (dry run, nothing changed)"
		}
		task := "no open task"
		if out.Closes != "" {
			task = "closes task " + out.Closes + " as rotated"
		}
		fmt.Printf("%s %s: %s; takes effect at %s\n", verb, pos[0], task, out.When)
		return nil

	case "tasks":
		var open, asJSON bool
		var agentName string
		var n int
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.BoolVar(&open, "open", false, "")
			fs.StringVar(&agentName, "agent", "", "")
			fs.IntVar(&n, "n", 0, "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		q := url.Values{"agent": {agentName}, "n": {fmt.Sprint(n)}}
		if open {
			q.Set("open", "1")
		}
		return getAndPrint(jsonFlag(asJSON), "/v1/tasks?"+q.Encode(), func(raw json.RawMessage) error {
			var ts []ledger.Task
			if err := json.Unmarshal(raw, &ts); err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "TASK\tAGENT\tFROM\tASSIGNED\tCLOSED\tOUTCOME")
			for _, t := range ts {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", printable(t.ID), printable(t.Agent), printable(dash(t.Assigner)), clock(t.Assigned), clock(t.Closed), printable(dash(t.Outcome)))
			}
			return w.Flush()
		})

	case "activity":
		var since, bucket string
		var asJSON bool
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) {
			fs.StringVar(&since, "since", "24h", "")
			fs.StringVar(&bucket, "bucket", "15m", "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		q := url.Values{"since": {since}, "bucket": {bucket}}
		return getAndPrint(jsonFlag(asJSON), "/v1/activity?"+q.Encode(), func(raw json.RawMessage) error {
			var a struct {
				BucketS int                        `json:"bucket_s"`
				Agents  map[string][]ledger.Bucket `json:"agents"`
			}
			if err := json.Unmarshal(raw, &a); err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintf(w, "AGENT\tEVENTS\tBUSIEST BUCKET (%ds)\n", a.BucketS)
			for name, bs := range a.Agents {
				total, best := 0, ledger.Bucket{}
				for _, b := range bs {
					total += b.N
					if b.N > best.N {
						best = b
					}
				}
				fmt.Fprintf(w, "%s\t%d\t%s (%d)\n", name, total, clock(best.T), best.N)
			}
			return w.Flush()
		})

	case "today":
		var asJSON bool
		if _, _, err := flags(cmd, args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
			return err
		}
		return getAndPrint(jsonFlag(asJSON), "/v1/today", func(raw json.RawMessage) error {
			var t struct {
				Since        time.Time `json:"since"`
				TasksClosed  int       `json:"tasks_closed"`
				SpendUSD     float64   `json:"spend_usd"`
				OutputTokens int64     `json:"output_tokens"`
			}
			if err := json.Unmarshal(raw, &t); err != nil {
				return err
			}
			fmt.Printf("since %s: %d tasks closed, $%.2f (list price), %d output tokens\n",
				t.Since.Local().Format("Mon 15:04"), t.TasksClosed, t.SpendUSD, t.OutputTokens)
			return nil
		})

	case "restore":
		var onto string
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) { fs.StringVar(&onto, "agent", "", "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "restore <archive-id> [--agent <name>]"); err != nil {
			return err
		}
		return post("/v1/restore", map[string]string{"archive": pos[0], "agent": onto})

	case "console":
		return consoleCmd(args)

	case "ssh", "attach":
		return sshCmd(cmd, args)

	case "peek":
		var n int
		_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) { fs.IntVar(&n, "n", 80, "") })
		if err != nil {
			return err
		}
		if err := need(pos, 1, "peek <agent> [-n 80]"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out struct{ Text string }
		if err := c.do("GET", fmt.Sprintf("/v1/peek?agent=%s&n=%d", url.QueryEscape(pos[0]), n), nil, &out); err != nil {
			return err
		}
		fmt.Print(out.Text)
		return nil

	case "prompt":
		_, pos, err := flags(cmd, args, func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 2, `prompt <agent> "<text>"`); err != nil {
			return err
		}
		return post("/v1/prompt", map[string]string{"agent": pos[0], "text": strings.Join(pos[1:], " ")})

	case "render":
		return hostCmd(cmd, args)

	case "up", "down":
		return hostUpDown(cmd, args)

	case "image":
		return imageCmd(args)

	case "project", "projects", "threads", "block", "park":
		return projectCmd(cmd, args) // project.go
	case "job", "jobs", "artifacts":
		return jobCmd(cmd, args) // job.go
	case "host":
		return buildHostCmd(args) // host.go
	case "diff":
		return diffCmd(args) // diff.go
	case "merge":
		return mergeCmd(args) // merge.go
	}
	return fmt.Errorf("unknown command %q (fleetctl help)", cmd)
}

// nextWait is the line a wait that returned a message ends with: the exact
// command that waits for what comes after it. Waiting again without it
// returns the same message, until the assigner sends something.
func nextWait(task string, id int64, onlyNew bool, as string) string {
	if onlyNew {
		return fmt.Sprintf("next: fleetctl wait --task %s --new --as %s   (only messages you have not seen)", task, as)
	}
	return fmt.Sprintf("next: fleetctl wait --task %s --after %d", task, id)
}

// kindTag marks a message that is not a plain report: " [question]".
func kindTag(kind string) string {
	if kind == "" || kind == ledger.KindReport {
		return ""
	}
	return " [" + kind + "]"
}

func printMessage(m ledger.Relay, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(m)
		fmt.Println(string(b))
		return
	}
	held := ""
	if m.Held {
		held = " (held: not delivered yet)"
	}
	fmt.Printf("#%d %s %s%s%s: %s\n", m.ID, m.At.Local().Format("15:04:05"), m.From, kindTag(m.Kind), held, m.Text)
}

func post(path string, body any) error {
	c, err := newClient()
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, "/followup") {
		c.timeout = daemon.FreshHold + 6*time.Minute // it may open a task again, which waits for the repo's source
	}
	var raw json.RawMessage
	if err := c.do("POST", path, body, &raw); err != nil {
		return err
	}
	// A message fleetd holds for a receiver it cannot reach is taken: say so.
	var rep sendReply
	if json.Unmarshal(raw, &rep) == nil && rep.Queued {
		fmt.Println(rep.Why)
		return nil
	}
	if rep.Warning != "" {
		fmt.Fprintln(os.Stderr, "warning: "+rep.Warning)
	}
	fmt.Println("ok")
	return nil
}

func getAndPrint(args []string, path string, human func(json.RawMessage) error) error {
	var asJSON bool
	if _, _, err := flags("get", args, func(fs *flag.FlagSet) { fs.BoolVar(&asJSON, "json", false, "") }); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.do("GET", path, nil, &raw); err != nil {
		return err
	}
	if asJSON {
		_, err := os.Stdout.Write(append(raw, '\n'))
		return err
	}
	return human(raw)
}

func archiveCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: fleetctl archive ls|show|prune")
	}
	switch args[0] {
	case "ls":
		var since string
		var asJSON bool
		if _, _, err := flags("archive ls", args[1:], func(fs *flag.FlagSet) {
			fs.StringVar(&since, "since", "", "")
			fs.BoolVar(&asJSON, "json", false, "")
		}); err != nil {
			return err
		}
		return getAndPrint(jsonFlag(asJSON), "/v1/archives?since="+url.QueryEscape(since), func(raw json.RawMessage) error {
			var all []*archive.Manifest
			if err := json.Unmarshal(raw, &all); err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(w, "ARCHIVE\tTASK\tREASON\tTURNS\tKEPT WORKTREES\tLAST")
			for _, m := range all {
				fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", m.ID, dash(m.Task), m.Reason, m.Turns, len(m.KeptWorktrees()), clip(m.LastAssistant, 60))
			}
			return w.Flush()
		})
	case "show":
		_, pos, err := flags("archive show", args[1:], func(*flag.FlagSet) {})
		if err != nil {
			return err
		}
		if err := need(pos, 1, "archive show <id>"); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if err := c.do("GET", "/v1/archives/"+url.PathEscape(pos[0]), nil, &raw); err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(raw, '\n'))
		return err
	case "prune":
		var older string
		if _, _, err := flags("archive prune", args[1:], func(fs *flag.FlagSet) { fs.StringVar(&older, "older", "", "") }); err != nil {
			return err
		}
		if older == "" {
			return errors.New("usage: fleetctl archive prune --older 180d (archives are otherwise kept forever)")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		var out struct{ Removed int }
		if err := c.do("DELETE", "/v1/archives?older="+url.QueryEscape(older), nil, &out); err != nil {
			return err
		}
		fmt.Printf("pruned %d archives older than %s\n", out.Removed, older)
		return nil
	}
	return fmt.Errorf("unknown archive command %q", args[0])
}

func jsonFlag(on bool) []string {
	if on {
		return []string{"--json"}
	}
	return nil
}

// onFleetHost is whether this machine has a fleet.yaml, so it can run
// render, up and down itself rather than ask fleetd to.
func onFleetHost() bool {
	_, err := os.Stat(configPath())
	return err == nil
}

// hostCmd is render: directly on a fleet host, else (or with --remote)
// through fleetd.
func hostCmd(cmd string, args []string) error {
	var out string
	var remote bool
	_, _, err := flags(cmd, args, func(fs *flag.FlagSet) {
		fs.StringVar(&out, "out", "", "")
		fs.BoolVar(&remote, "remote", false, "")
	})
	if err != nil {
		return err
	}
	if onFleetHost() && !remote {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		warnConfig(os.Stderr, cfg)
		return hostctl.Render(cfg, out, os.Stdout)
	}
	if out != "" {
		return errors.New("--out writes on this host; run render here, where fleet.yaml is")
	}
	return askFleetd("render", nil)
}

// imageRun and imagePipe run the docker commands of `image`; tests replace them.
var (
	imageRun  hostctl.Runner = hostctl.ExecRunner
	imagePipe hostctl.Piper  = hostctl.ExecPiper
)

// imageCmd is `image build` and `image ship`: docker next to fleet.yaml, so
// the image's identity comes from there and never from typed build args.
func imageCmd(args []string) error {
	const use = "image build [--tag T] [--src <repo>] | image ship <host> [--tag T]"
	if len(args) == 0 {
		return errors.New("usage: fleetctl " + use)
	}
	var tag, src string
	_, pos, err := flags("image "+args[0], args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&tag, "tag", "", "")
		fs.StringVar(&src, "src", "", "")
	})
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx := context.Background()
	switch args[0] {
	case "build":
		if len(pos) != 0 {
			return errors.New("usage: fleetctl " + use)
		}
		if src == "" {
			src = "."
		}
		if src, err = hostctl.FindSource(src); err != nil {
			return err
		}
		return hostctl.ImageBuild(ctx, cfg, src, tag, os.Stdout, imageRun)
	case "ship":
		if len(pos) != 1 {
			return errors.New("usage: fleetctl " + use)
		}
		return hostctl.ImageShip(ctx, cfg, pos[0], tag, os.Stdout, imagePipe)
	}
	return errors.New("usage: fleetctl " + use)
}

// hostUpDown is up and down: on a fleet host, upDown (with its plan,
// --dry-run and --when-idle); with --remote or off a fleet host, fleetd's
// route, which brings hosts up or down without the plan.
func hostUpDown(cmd string, args []string) error {
	remote := false
	var rest []string
	for _, a := range args {
		if a == "--remote" || a == "-remote" {
			remote = true
			continue
		}
		rest = append(rest, a)
	}
	if onFleetHost() && !remote {
		return upDown(cmd, rest)
	}
	for _, a := range rest {
		if strings.HasPrefix(a, "-") {
			return fmt.Errorf("%s needs a fleet host (the plan and --when-idle run next to docker); here %s goes through fleetd, hosts only", a, cmd)
		}
	}
	return askFleetd(cmd, rest)
}

func askFleetd(route string, hosts []string) error {
	c, err := newClient()
	if err != nil {
		return err
	}
	var reply struct{ Output string }
	if err := c.do("POST", "/v1/"+route, map[string]any{"hosts": hosts}, &reply); err != nil {
		return err
	}
	fmt.Print(reply.Output)
	return nil
}

func table(rows []daemon.Row, orch *outbound.Quota) error {
	w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "AGENT\tHOST\tSTATE\tTASK\tIDLE\t5H%\tRESET\t7D%\tWEEK ROOM\tCTX%\tMODELS")
	for _, r := range rows {
		state := r.State
		if w := r.Waits; w != nil {
			state += ": " + w.Text
			if !w.Since.IsZero() {
				state += " " + daemon.Dur(time.Since(w.Since))
			}
		}
		if r.Low {
			state += ",low"
		}
		if r.Reserved {
			state += ",reserved"
		}
		if r.Reason != "" {
			state += " (" + r.Reason + ")"
		}
		five, seven, room := fmt.Sprintf("%.0f", r.FiveHour), fmt.Sprintf("%.0f", r.SevenDay), fmt.Sprintf("%.0f%%/day", r.WeekRoom)
		if !r.SignedOut.IsZero() { // its quota is from before
			state = r.State + ": " + fleetapi.SignedOutNote(r.SignedOut)
			five, seven, room, r.FiveResets = "-", "-", "-", time.Time{}
		} else if !r.SetAside.IsZero() {
			state += ": " + fleetapi.SetAsideNote(r.SetAside)
		}
		name := r.Agent
		if r.Slot > 1 {
			name = "  " + name // under its agent's slot 1
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%.0f\t%s\n", name, r.Host, state, dash(r.Task), dash(r.Idle),
			five, clock(r.FiveResets), seven, room, r.Context, strings.Join(r.Models, ","))
	}
	if orch != nil {
		now := time.Now()
		fmt.Fprintf(w, "karmax\t-\torchestrator\t-\t-\t%.0f\t%s\t%.0f\t%.0f%%/day\t-\t-\n", orch.FiveHour, clock(orch.FiveHourResets),
			orch.SevenDay, daemon.WeekRoom(orch.SevenDay, orch.SevenDayResets, now))
	}
	return w.Flush()
}

func isTerminal() bool {
	st, err := os.Stdout.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func clock(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	if time.Until(t) > 20*time.Hour || time.Since(t) > 20*time.Hour {
		return t.Local().Format("Mon 15:04")
	}
	return t.Local().Format("15:04")
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return dash(s)
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// upDown is `fleetctl up|down [--when-idle [--timeout d]] [host…]`. Up first
// says which containers it will recreate and why; with --when-idle it
// recreates the agents among them one at a time, each once fleetd says it is
// not working.
func upDown(cmd string, args []string) error {
	var whenIdle, dryRun, plan bool
	var timeout time.Duration
	_, hosts, err := flags(cmd, args, func(fs *flag.FlagSet) {
		if cmd == "up" {
			fs.BoolVar(&dryRun, "dry-run", false, "")
			fs.BoolVar(&plan, "plan", false, "")
			fs.BoolVar(&whenIdle, "when-idle", false, "")
			fs.DurationVar(&timeout, "timeout", 2*time.Hour, "")
		}
	})
	if err != nil {
		return err
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if cmd == "up" {
		warnConfig(os.Stderr, cfg)
		if err := renderCurrent(cfg, configPath()); err != nil {
			return err
		}
	}
	ctx := context.Background()
	if whenIdle && timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return hostctl.Update(ctx, cfg, cmd == "up", hosts, hostctl.Options{
		Run: hostctl.ExecRunner, Docker: runDocker, DryRun: dryRun || plan, WhenIdle: whenIdle,
		States: fleetdStates, Sleep: sleepCtx, Every: 10 * time.Second,
	}, os.Stdout)
}

// renderCurrent fails when fleet.yaml or its env file changed after the last
// render, or another fleetctl made it (its briefs may be old): up would roll
// out the old compose files, and its plan would compare against them too.
func renderCurrent(cfg *config.Config, yamlPath string) error {
	files, _ := filepath.Glob(filepath.Join(hostctl.RenderDir(cfg), "compose.*.yaml"))
	var rendered time.Time
	for _, f := range files {
		if st, err := os.Stat(f); err == nil && (rendered.IsZero() || st.ModTime().Before(rendered)) {
			rendered = st.ModTime()
		}
	}
	if rendered.IsZero() {
		return nil // never rendered: up says so itself
	}
	for _, src := range []string{yamlPath, cfg.EnvFile, hostctl.LoginDir(cfg)} {
		if st, err := os.Stat(src); err == nil && st.ModTime().After(rendered) {
			return fmt.Errorf("%s changed after the last render: run fleetctl render, then fleetctl up", src)
		}
	}
	return hostctl.SameFleetctl(cfg)
}

// runDocker runs the docker CLI for the plan; tests replace it.
var runDocker recreate.Runner = hostctl.RealDocker

// fleetdStates is each agent's state, from fleetd's status.
func fleetdStates(ctx context.Context) (map[string]string, error) {
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	var out struct {
		Agents []daemon.Row `json:"agents"`
	}
	if err := c.do("GET", "/v1/status", nil, &out); err != nil {
		return nil, err
	}
	return agentStates(out.Agents), nil
}

// agentStates is each agent's state for recreating its container, which
// holds all its slots: "working" while any slot works or holds an open task
// (a task waiting on an answer is work going on too), else its first slot's.
func agentStates(rows []daemon.Row) map[string]string {
	m := map[string]string{}
	for _, r := range rows {
		a := r.SlotOf
		if a == "" {
			a = r.Agent
		}
		s := r.State
		if r.Task != "" {
			s = "working"
		}
		if old, ok := m[a]; !ok || (s == "working" && old != "working") {
			m[a] = s
		}
	}
	return m
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// repeated is a flag that may be given more than once (--task A --task B).
type repeated []string

func (r *repeated) String() string     { return strings.Join(*r, ",") }
func (r *repeated) Set(v string) error { *r = append(*r, v); return nil }

func (r repeated) first() string {
	if len(r) == 0 {
		return ""
	}
	return r[0]
}
