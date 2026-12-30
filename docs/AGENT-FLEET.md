# Agent fleet — two PCs, eight standby coding agents

Status: plan, 2026-10-08, revision 2. Nothing here is built. Phase 0 is a half-day spike
(`packaging/fleet/spike.sh`) that proves the undocumented parts before any code is written.

## The goal

- Kali: KARMAX and its orchestrator, plus some agents. PC2 on the LAN: agents only.
- 8 coding agents always on standby. Each is a Claude Code session in its own container, on its own
  Claude subscription. You switch subscriptions for your own work; the fleet must not care.
- `~/code` is shared with every agent. Worktrees are made inside the agent's container.
- The orchestrator is itself a Claude Code session. It and the agents talk with Claude Code's own
  cross-session messaging (`ListAgents` / `SendMessage`) — no protocol of ours in between.
- You can prompt any agent's live session directly.
- Session management is first-class: every session is accounted for, stale ones are archived, and
  nothing archived is lost.
- KARMAX does not get bloated. The daemon changes are small, generic and off unless configured.
  Fleet management lives in its own binary.

## Facts the design rests on

Checked against the Claude Code docs and the 2.1.294 CLI, not recalled.

| fact | consequence |
|---|---|
| Same-machine messaging is a per-session Unix socket. Sessions find each other in `~/.claude/sessions/<pid>.json`, which records the socket path and a `pidDomain` (`linux:<boot-id>:pid:[<pid-ns inode>]`). The docs say a containerised session and a host session can't reach each other; two in one container can. | They fail because their **PID namespaces** differ. Containers that share one PID namespace, the `sessions/` dir and the socket dir should be "one machine" to Claude Code. Undocumented → spike S1. |
| Cross-machine messaging exists only through Remote Control, and only between sessions of **one account**. | Native messaging can never cross the Kali↔PC2 line here: every agent is a different account. That hop needs a relay (below). Everything on one PC is native. |
| A `-p` session binds an inbox like an interactive one. When it's idle and a message arrives, Claude Code starts a new turn by itself. | The orchestrator — a KARMAX harness session driven over stream-json — will emit turns nobody asked for. Today's supervisor reads stdout only inside `Send`, so such a turn stalls the process once 64 events back up, and its result is then handed to the *next* caller as their reply. Must be fixed. |
| Background (`--bg`) sessions that are idle and unattached are stopped after about an hour unless pinned with `Ctrl+T`. The CLI has no pin flag. A stopped session has no inbox. | Standby agents can't be `--bg` sessions: they'd go deaf within the hour. Each agent runs an **interactive** `claude` in tmux inside its container, which stays live and is also what makes direct prompting trivial. |
| `claude agents --json` is the documented scripting interface: id, state, status (`busy`/`waiting`/`idle`), sessionId, cwd, kind, startedAt, pid, name. `claude stop` keeps the conversation; `claude rm` deletes it. | Session management reads `agents --json`, never deletes a transcript it hasn't archived, and stops rather than removes. |

## Shape

```
┌──────────────────────────── Kali ──────────────────────────────┐         ┌──────────── PC2 (Debian 13 minimal) ────────────┐
│ KARMAX daemon (host, systemd)          fleetd (host, systemd)  │         │                                                  │
│   └ harness ─docker exec -i─┐            │ reconcile · archive │──ssh───►│ docker (context pc2)                             │
│                             ▼            │ attach · prompt     │         │                                                  │
│  ┌ PID ns: fleet-anchor ─────────────────┼────────────────┐    │         │  ┌ PID ns: fleet-anchor ──────────────────────┐  │
│  │ karmax-brain   agent-01  agent-02  agent-03            │    │         │  │ agent-04  agent-05  agent-06  agent-07  -08 │  │
│  │ (orchestrator)   tmux: claude --name agent-NN          │    │ relay   │  │   tmux: claude --name agent-NN              │  │
│  │      ▲ SendMessage ▲ over shared socket dir ▲          │◄───┼─fleetd──┼─►│   ▲ SendMessage, same mechanism ▲          │  │
│  └──────┴─────────────┴──────────────────────────┴────────┘    │         │  └──────────────────────────────────────────────┘  │
│        ~/code (bind, same absolute path)                        │◄──NFS───┤   ~/code (NFSv4 from Kali, same path)            │
└─────────────────────────────────────────────────────────────────┘         └──────────────────────────────────────────────────┘
```

| who → who | how |
|---|---|
| orchestrator ↔ Kali agents, Kali agent ↔ Kali agent, PC2 agent ↔ PC2 agent | native `SendMessage`, nothing in between |
| anything ↔ across PCs | `fleetctl tell <name> "<text>"`. fleetd starts a throwaway `claude -p --model haiku` **inside the receiver's namespace** that delivers it with `SendMessage`, so it still arrives as a native peer message. The relay's reply address dies with it, so replies go back through `fleetctl tell`. One cheap turn per hop, on the receiving side's subscription. |
| you → any agent | `fleetctl ssh` / `prompt` / `peek` (below) |
| you → orchestrator | unchanged: WhatsApp, the app, `karmax ask` |

The relay deliberately does **not** type into the receiver's terminal. Typed input counts as you —
it can answer permission prompts and carries operator authority. A message from another session
can't, and Claude Code tells the receiver it came from a peer. Peers must stay peers.

Upgrade path for the cross-PC hop, once the basic fleet runs: a small **channel** MCP server in
every session (Claude Code's documented way to push into a running session, research preview,
custom channels need `--dangerously-load-development-channels`). No per-message turn, proper reply
addresses. Not phase 1.

## The agent container

One process tree per agent, under tini:

```
agent-run                       # fleet's own loop, one per slot (see Slots)
└ tmux server
  ├ session "main":   claude --name agent-NN   --dangerously-skip-permissions [--resume <sid>]
  └ session "main-2": claude --name agent-NN:2 …           # slot 2, and so on
```

- **cwd `/work`** — the agent's desk, on its private volume. Worktrees go under `/work/wt/`, made by
  the agent itself with worktrunk (`wt`), locked so a `git worktree prune` on Kali can't drop them
  (see "Worktrees — worktrunk", below).
- **Name `agent-NN` is the address.** Whatever session is current answers to it. `agent-run` reads
  the session to start from `/work/.fleet/next` (empty = fresh, a session id = `--resume`), so fleetd
  rotates sessions by writing that file and killing the pane — never by typing into it.
- **Auth:** `CLAUDE_CODE_OAUTH_TOKEN` from the agent's own 0600 env file (next section).
- **Settings** (`~/.claude/settings.json`, seeded): `crossSessionInbound: accept` (explicit, so the
  bypass-vs-prompting default never holds a message), `permissions.denyInsteadOfPrompting` (what would ask a person is denied at once), `DISABLE_AUTOUPDATER=1`
  (version is pinned in the image), and the three telemetry taps in [Fleet ledger](#fleet-ledger--logs-metadata-status-quota):
  a status line script, a set of hooks, OpenTelemetry export. The one-time bypass-mode acceptance
  happens in `fleetctl init`.
- **`CLAUDE.md`** (seeded): you're `agent-NN` on `<host>`; your local peers are …; reach remote ones
  and the orchestrator from PC2 with `fleetctl tell`; one worktree per task on `fleet/agent-NN/<topic>`;
  commit early; never push to `main`; when a task ends, report to `karmax` and say "done".

Volumes per agent:

| mount | source | shared |
|---|---|---|
| `$HOME/code` | bind on Kali, NFS on PC2, **same absolute path everywhere** (worktree gitdirs and Claude's per-project keys are absolute) | all |
| `~/.claude/sessions` | named volume `fleet-peers` | per host |
| socket dir (exact path from S1) | named volume `fleet-socks` | per host |
| `~/.claude` (rest: transcripts, settings) | `agent-NN-home` | private |
| `/work` | `agent-NN-work` | private, survives rebuilds |

**After a reboot: the code mount.** A container's bind mount is resolved when it *starts*. On PC2
the NFS share is an `x-systemd.automount`, whose stub satisfies Docker's mount dependency, so after a
power loss Docker can start the agents on the empty autofs point — and nothing inside can fix that,
because the bind never changes. So `agent-run` checks first that `$FLEET_CODE` (the same absolute
path, from the container env) has entries; if not it logs to stderr and `agent-run.code_missing` to
the event log, sleeps `FLEET_CODE_RETRY` (20 s, so the restart policy does not spin) and **exits 1**
— it never loops. The compose service has `restart: unless-stopped`, which restarts on any exit with
a doubling backoff capped at a minute, and the restart re-binds the (by then mounted) share.
fleetd shows such an agent as `code_missing` (not `waiting` or `down`) and excludes it from task
assignment; the first session to come up clears it. At boot this is a race agent-run usually wins on
its next restart, so you are told (once) only if it lasts 3 minutes. Does not cover a share that stays
unmounted (friction #40: a changed DHCP address) — the agent then restarts every ~20 s, loudly, until
the share is fixed.

Two more things happen after a power cut (seen 2026-10-14). Docker starts the agents before PC2's
network or Kali is up, each one triggers the automount, and the failed attempts hit systemd's start
limit in a second: the mount unit fails, the automount with it, and nothing mounts the share again.
`host-bootstrap.sh pc2` installs a drop-in with `StartLimitIntervalSec=0` beside the mount unit, so
every later access retries. And a container whose bind Docker could not make at start (`no such
device`, exit 128) is left stopped: the restart policy never retries a failed start. fleetd starts it
again, once a minute, while Docker's `State.Error` is set — a container someone stopped has none, and
one `fleetctl down` removed is not there — and alerts if that goes on for 10 minutes.

### Slots — several sessions per agent

One agent — one container, one subscription — runs several sessions at once, each with tasks of its
own. Each is a **slot**, and each slot is a **worker**: fleetd observes it, decides on it, picks it
for tasks and archives its sessions exactly as it does an agent. `slots:` at the top of
`fleet.yaml` sets how many (default 2); `agents.<name>.slots` overrides it for one agent; 1 is the
old one-session agent, 8 the most.

| | slot 1 | slot k ≥ 2 |
|---|---|---|
| worker name (`claude --name`, SendMessage, `fleetctl`, the ledger, archives) | `agent-03` | `agent-03:k` |
| tmux session | `main` | `main-k` |
| state dir (`next`, `current`, `outbox/`) | `/work/.fleet` | `/work/.fleet/slot-k` |
| status line, hook log | `~/.claude/fleet/status.json`, `events.jsonl` | the same names in `~/.claude/fleet/slot-k/` |

Slot 1 keeps the agent's own name and files, so every state row, ledger row and archive from before
slots stays its own. `:` is safe in every place the name goes: Claude Code treats a `to` as an
address only when it starts `uds:`, `bridge:` or `did:`; Go's router, the archive paths and the
ledger take it as text. No configured agent may have `:` in its name, so none can be named like a
worker. `agent-run` (FLEET_SLOTS=N in the container env, from `fleet.yaml`) checks the code mount and
HOME once for the container, then runs one supervising loop per slot. Each slot's claude carries
`FLEET_AGENT` and `FLEET_NAME` (its worker), `FLEET_SLOT` and `FLEET_STATE` (its state dir), so its
hooks, status line, `fleetctl tell` and its outbox are its own. Every tmux target is an exact match
(`=main:`): tmux would otherwise take `main` for `main-2` while slot 1's session is gone.

What slots share, and how fleetd treats it:

- **The container.** Starting a container Docker left stopped, and saying it is down, is slot 1's;
  its siblings show slot 1's phase (`down`, `code_missing`) and recover when it does.
- **The subscription.** Quota and cooling are the account's: a sibling's newer reading of a window
  is every slot's, and a rate limit cools every slot until it resets. `fleetctl enable` re-enables all
  of an agent's slots.
- **Sessions are told apart by `FLEET_AGENT`** in each claude's environment, so a sibling's session
  is never a stray of another slot: never archived, stopped or resumed by it.
- **`/work` and the shared code.** A worktree another slot's current session has named in its
  transcript is that slot's (`used_by_slot`): a rotation never removes it.
- **One key, one `/work`: slots are not an isolation boundary.** A guest's task (assigned by a
  tailnet login) and an operator-side task (the operator, their sessions, the orchestrator) never
  share a container: a worker is not eligible while a sibling holds a task
  from the other side, and the 409 says so.

The pick spreads first: a worker on an agent whose slots are all free ranks before a worker on an
agent that already has a busy slot. Then the most **week room** — the share of the account's weekly
limit left, over the days until its 7-day window resets (a fresh week is 14 %/day) — compared coarsely
(tiers a factor of √2 wide, one centred on a fresh week's pace), because a week spent early stops an
agent for days while a spent 5-hour window costs hours, and room left at a reset is lost. Repo affinity
(any slot's last task), the 5-hour window, the 7-day one and idle time decide after that. Each account's
week resets at its own fixed time, staggered across the week, so the agents resetting soonest with room
left are the ones that get the work.

**Sizing.** Each slot is a claude process and what it runs: allow about **1.25 GB of container
memory per slot** (`agents.<name>.memory`), so 2.5 GB for the default two. tmux 3.5a crashed when a
second session's window was born under a global `window-size manual`; the image's `tmux.conf` now
sets it per window and resizes each new window to 220×50, so a slot started while someone watches
another keeps the fixed size. A changed `slots:` takes a new image (`agent-run`, the hooks,
`tmux.conf`) and recreated agents.

Every container on a host joins one `fleet-anchor` PID namespace. Not `--pid host`: that would also
make your own Kali sessions messageable, but every agent runs in bypass mode as your UID and could
then read `/proc/<pid>/environ` of KARMAX and your shell — their secrets. The anchor keeps agents
walled off from the host.

### The agents' voice

`voice:` at the top of `fleet.yaml` says what agents write in their own terminal;
`agents.<name>.voice` overrides it for one agent.

| | the brief's Voice paragraph | the caveman plugin (`CAVEMAN_DEFAULT_MODE`) |
|---|---|---|
| `megacave` (the default) | classical Chinese, at most two lines | `megacave` |
| `english` | English in the voice of the caveman skill, at most two lines at the end of a turn, no recap | `caveman` |

`caveman` is the plugin's English mode whose sentences still read in one pass; its terser
`ultracave` leaves fragments that a second person at the screen has to puzzle out.

What leaves a session (messages, reports, files, commits) is in full English in both. Any other value is
an error. Leads and the orchestrator have no voice: the setting does not reach them.

**Changing it on a running fleet** recreates no container and interrupts no turn:

1. Set `voice:` in `fleet.yaml`.
2. `fleetd -check` reads the file and changes nothing.
3. `systemctl --user restart fleetd`. fleetd reads `fleet.yaml` only when it starts. The agents'
   sessions run in their containers and go on meanwhile.

From then on, each time fleetd starts a **new session** in a slot, it first writes the brief and the
plugin's mode into that container. That new session is the step that makes the voice true:

- A session on a task keeps the brief it read until the task ends. The next task's session has the
  new one.
- A standby session with no task is archived and replaced within a few ticks (reason `voice` in the
  event log), unless a person is at its pane.
- A slot's open session is not touched when its sibling switches, though they share the files. But
  the plugin notes its mode per session and goes by that note on a compaction or a resume, so a
  switch to `english` changes every noted `megacave` in the container to `caveman`: the sibling's
  next prompt, compaction or resume asks for English. A switch to `megacave` leaves the notes alone.

Do not run `fleetctl up` for this. The brief is also in each container's environment, so `fleetctl up
--plan` and the live check's `plan` row show a pending "brief changed" once `fleetctl render` has
run. `fleetctl up --when-idle` settles it whenever recreating suits you; an image built with this
setting then starts in the right voice by itself. Until then a container that restarts comes up with
its old files, and the next new session fleetd starts there puts them right.

**The way back** is the same three steps with `voice: megacave`, or without the key. Do it before
going back to a fleetd that does not know the setting: that one ignores the key and leaves the
containers' files as they are.

## Subscriptions — one per agent

- `fleet.yaml` binds each agent to a subscription: `agent-03: { host: kali, token_env:
  CLAUDE_TOKEN_AGENT_03, models: [sonnet, opus] }`. The token (`claude setup-token`, run once while
  logged into that subscription) lives only in `~/.karmax/.env`; `fleetctl` renders it into
  `agents/agent-03.env` (0600, refuses to render into a group/world-readable dir). Never in the image,
  compose file, argv or `fleet.yaml`.
- Your `/login` on Kali changes only your `~/.claude/.credentials.json`. Containers never see it.
- The orchestrator has its own subscription the same way — `karmax-brain` is a container with its own env file.
- `models` exists because plans differ; the orchestrator's `CLAUDE.md` says which agents may take Opus/Fable work.
  `fleetctl run --model M` considers only agents whose `models` list M.
- **Which model an agent runs.** `model:` in `fleet.yaml` is its default; with none it is the best its `models` list
  allows (`opus`, else `sonnet`, else the first). agent-run passes it as
  `--model` when a session starts (a resumed one keeps the model it ran), whatever `/model` left in `settings.json`.
  An alias means the version the image pins it to (`ANTHROPIC_DEFAULT_*_MODEL` in its `settings.json`; `modelPins` in fleetd). `fleetctl model <agent> <model>` sets an override without recreating the
  container (`--reset` clears it); it is kept in the ledger, so it survives fleetd restarts. `run --model`
  sets one task's model, and the agent goes back to its override or default when the task closes and the
  session rotates. fleetd applies the wanted model by typing `/model <m>` into the session when it is
  idle (never mid-turn), or before a brief or a follow-up goes in, once per change, and checks the status line afterwards; a fresh session, process
  or resume is asked again, and an idle session that still shows another model is asked again every ten minutes, three times in all, then you are alerted once.
  Nothing is typed while the pane is taken: a client that can type is attached and was used in the last 30 minutes, or a
  draft stands in its input box (you are told once per draft nobody is there to send). A run passes over an agent whose
  pane is taken and that needs another model first, also when that happens after the pick; a run with `--agent`, or with
  its files already sent, waits a minute for the pane, then fails. A model picked by hand while attached stays until the
  agent's next task.
  A session that stands at the "Switch model?" dialog, as one can after a restart, is answered yes when the dialog names
  the model wanted (the task's, if it has one); a dialog for another model is left with Escape and the right one asked
  for. No key is pressed while a person is at the pane, or was in the last two minutes.
- **Messaging across subscriptions** is socket-level, not account-level. S1 runs the two ends on two
  accounts to prove it.

## The orchestrator: a Claude Code session in the Kali namespace

The orchestrator is KARMAX's existing `agent`-kind harness session. It just has to run *inside* the
anchor namespace, and survive being messaged. Daemon changes, all in `internal/harness` and its config,
all generic, all inert unless configured:

| change | why | size |
|---|---|---|
| **`launch:` per kind** — argv prefix put before the binary, e.g. `[docker, exec, -i, -w, "{workdir}", karmax-brain]`. The workdir root is bind-mounted into `karmax-brain` at the same path, so `CLAUDE.md` writes need no special case. | Runs the session in the fleet namespace without moving KARMAX into a container. Also works for `ssh host`, podman, kubectl. | ~30 |
| **Background turns.** The reader goroutine routes events to a waiting `Send` if there is one, else assembles them into a turn and hands it to `OnBackgroundTurn(key, Turn)` → bus event `harness.turn.background` (text, tools, cost). Usage is recorded and the breaker observes it. A `Send` arriving mid-background-turn waits for that turn's `result` before writing. | Today an unsolicited turn stalls the process and its result is misdelivered to the next caller. Needed by *any* harness session that can be messaged — including when you message KARMAX from your own sessions. | ~100 + tests |
| **`resident: true` per kind** — never idle-reaped, never LRU-evicted, not counted in `max_live`. | An orchestrator reaped after 30 idle minutes has no inbox, and every agent's report bounces. `idle: 0` today means "10 minutes". | ~15 |
| **`name:` per kind** → `--name`. | Agents address the orchestrator as `karmax`, not a generated name. | ~5 |
| **Close sends EOF first.** `Close` flushes and then signals the process. Through `docker exec`, the signal reaches the `docker` client, not `claude`. Closing stdin first is the polite exit that crosses the boundary. | Without it a stopped orchestrator can linger inside the container. | ~5 |

**What leaves the plan:** revision 1's `pool` sandbox driver, `sandbox.tell`, the credential and
reconcile seams it needed. The orchestrator assigns work by messaging a standby agent, not by
spawning a sandbox. No change to `sandbox`, `runtime`, `tools`, the store or loopkit.

The orchestrator's persona gains one paragraph: the roster and who's local; assign work with
`SendMessage` to an idle agent; track it with `task.open` / `task.update` as today; tell fleetd
when a task is finished (`fleetctl done agent-03 --task <id>`); use `fleetctl tell` for PC2 agents.

## Session management — fleetd

A separate small Go binary, **not linked into the KARMAX daemon** (its own module or repo; it needs
nothing from KARMAX). `fleetd` runs as a systemd service on Kali; `fleetctl` is its CLI. It reaches
every container through an exec prefix per host (`docker`, `docker --context pc2`), so it is as
generic as the rest. It is also the fleet's system of record — see [Fleet ledger](#fleet-ledger--logs-metadata-status-quota).

### Lifecycle

```
            spawn                 message/prompt              idle, task open
  (fresh) ─────────► standby ─────────────────────► working ◄──────────────► waiting
                        ▲                               │ rate_limit             │
                        │ rotate (fresh session)        ▼                        │ stale rules
                        └──────────── archived ◄──── cooling ──(reset)──► resume │
                                          ▲                                       │
                                          └───────────────────────────────────────┘
```

Every 30 s fleetd reconciles each agent against "exactly one live session, named `agent-NN`, inbox
bound", using `claude agents --json` (status, sessionId, pid), tmux pane liveness, the `StopFailure`
files, the status-line snapshot (quota, context) and transcript mtime/size:

| observation | action |
|---|---|
| no live session | restart the pane with `--resume <last sid>`; three failures in 10 min → archive, start fresh, alert |
| container stopped because Docker failed to start it (`State.Error`) | `docker start` it once a minute; alert after 10 min |
| session back, idle, in a new process (boot id + pane pid), with a turn its hooks opened and no `Stop` closed — or its task still owed a word (the last message on the task went to it: it was waiting on a background command of its own) | type a carry-on prompt: check the worktree, continue the task from there, do not start over; push `resumed` to the orchestrator |
| a second session in the container, or one not named `agent-NN` | archive it |
| task closed (`fleetctl done`, or the agent says done and the orchestrator confirms) | archive, rotate to a fresh standby session — **one task, one session**, so context never leaks between tasks;
whatever the old session left running (a job it detached, a server) is ended — every command Claude
Code runs carries the session's id in `CLAUDE_CODE_SESSION_ID`, and claude itself does not. fleetd looks every 5 s until it has rotated, and the agent takes no new task until its fresh session is up. A session `claude agents` calls busy only because a background command it left still runs (its hooks saw `Stop`) is rotated anyway, and any session 3 min after `done` |
| the agent's host does not answer (`docker inspect` fails: at boot before the network, the host off, Docker restarting) | nothing: the agent is unknown, not down — no push, no restart, its phase kept. It takes no new task. After 5 min it shows `unreachable`, `wait` returns, and you get one alert per host |
| standby, idle > 12 h, transcript non-trivial | archive, rotate (standby sessions must not accumulate junk) |
| waiting, owing its task a word (the last message on the task went to it), idle 10 min | type into its session: report now, resend a report that failed, or say what blocks you — once per instruction |
| waiting (task open) idle > 2 h | message the orchestrator: "agent-03 idle 2 h on <task>" |
| waiting idle > 24 h | archive (worktree kept), rotate, tell the orchestrator and you |
| transcript past a size threshold while idle | type `/compact` into the pane — a fleet action you configured, not a peer's |
| 5-hour window ≥ 80 % (status line) | `low` — still works, but the orchestrator's roster marks it so new tasks prefer other agents |
| `StopFailure: rate_limit` | `cooling` until the window's `resets_at` (from the last status-line snapshot; else 1 h). Not stale, never archived for this. Resume in place when it clears; nothing is typed if Claude Code has already carried on by itself, and while its "Continuing automatically" banner stands it gets 5 min to. |
| 7-day window ≥ 90 % | `reserved` — small tasks only until the weekly reset; you get one alert |
| `StopFailure: server_error / overloaded / unknown` | `api_error` in the agent's alerts until a turn gets somewhere. The session's own hook (`/opt/fleet/continue.sh`) continues it, as on the desk; fleetd types nothing for 6 min. After 100 wakes it stops, and you are alerted once. A changed hook reaches an agent with the new image, or by patching both its `~/.claude/settings.json` and `/opt/fleet/continue.sh` |
| a dialog in the pane (a permission prompt, a question, any known one) | fleetd presses no key in it: what it had to type waits until the dialog is gone. `fleetctl prompt` says so (409) |
| `StopFailure: authentication_failed / billing_error / account_on_hold` | `disabled`, alert you once |

All thresholds live in `fleet.yaml`.

<a id="agent-questions"></a>
### Who hears what an agent asks

Sessions, and no person:

1. The session that gave the task has the question at once. A project's lead at rest is woken, as for a report.
2. After half of `thresholds.question_escalate` (10 min by default) it is told once more.
3. After all of it the orchestrator gets the question, with who should have answered. It answers, or decides what is done. If a
   person is really needed, it asks them itself, in its own words, with `fleetctl request`.

Only an answer or a follow-up to the agent ends a question. What the agent writes next, a note to it or a reminder does not.

A task that a person gave by hand has no session behind it: its questions go to the orchestrator at once, and the person sees them at the
task. The same holds for a question held for an agent that is away: after `question_escalate` the orchestrator has it. A sandbox agent's
question on a guest's task stays with the guest.

An agent's message held for a receiver longer than `thresholds.held_alert_after` is told to the orchestrator, not to your phone.

Nothing is lost while the orchestrator is off: its messages are held, over a restart of fleetd too, and the operators see one line in the app,
without a push, until it is back. `notifications.agent_questions: people` in fleet.yaml brings back the notices to people and the alert to
your phone ([FLEET-ACCESS.md](FLEET-ACCESS.md#agent-questions)).

<a id="no-orchestrator"></a>
#### A fleet without an orchestrator

    orchestrator: {none: true}

Set it when no session of the fleet is its orchestrator. Without it messages are kept for a session named `karmax`, and fleetd says so once
when it starts, if the orchestrator is native and has no name. `none` goes with no `name`, `token_env` or `karmax_agent`. Then:

1. Whoever gave the work has the question at once and at half of `question_escalate`, as above. At its end they are told "nobody else will
   answer this: decide it, or ask a person by a request", and again each hour while it is open, at most 6 times. A lead at rest is woken for
   each. The agent is told to go on by its own best judgement and to say what it assumed: a blocked `fleetctl ask` ends with that. The
   question stays open, and a later answer reaches the agent as a message.
2. When whoever gave the work is gone, the lead of the task's project has the question as well, and its token may then answer that question,
   but not steer the task. Without a project it is one request to the
   operators, in the app alone, without a push or a chat; their answer goes to the agent, and the request is withdrawn when the question is
   answered elsewhere. Gone is: a person (no session is behind their task), a lead whose project is closed, an agent whose session of then
   has ended or that is out of reach, a desk session that does not run, and any other session that for `question_escalate` has had no
   `fleetctl wait` open, has not read its inbox, given a task or written anything. Its inbox has the question all the same.
3. `fleetctl request --kind fleet` is a request of the kind `blocked` to the admins, with the push and the chat of any other, and says so.
4. Nothing is kept for an orchestrator: a message to `karmax` is refused, and its sender hears so. What was held for one before stays as it is. Questions that were open before are told once anew.
   An agent's KARMAX call that needs approval waits for an admin, and a memory suggestion is refused.

### An idle agent with a task open

Its state is `waiting`, and `waits` says which of three it is, since when, and in plain words
(`fleetctl ls`, the TUI, the console, `/v1/status`, `/v1/snapshot` and `/v1/board`):

| `why` | Words | Means |
|---|---|---|
| `asks` | asks you / asks `<giver>` | its last word is a question, or its report says it needs something |
| `reported` | done, report not closed yet | its last word is a final report, and nothing was sent after it |
| `reported` | reported, but does not say it is done | a report fleetd cannot read as finished; it is never closed by itself |
| `silent` | stopped without a report | it owes a word on the last message to it |

A report is read as finished only when it has `needs: none` or ends in `done`, and nothing in it says otherwise.

**fleetd closes a finished task by itself** after `close_reported_after`:

    tasks: {close_reported_after: 1h}     # in fleet.yaml; the default. 0 turns this, the reminders and opening again off

- The time runs from the report, from any later message to the agent, or from the start of this fleetd, whichever is
  last. A restart therefore closes nothing early.
- The task stays open while the agent works or asks (a background command counts as work), while a job, a merge or an
  approval of it is not finished, while its commits are not in canonical, and until its report has reached whoever gave
  it. A task of a project's lead also waits until the lead read it back with `fleetctl result` or had its branch
  merged; that the lead was told of the report, or wrote something, is not enough.
- It also stays open while any message for the agent is not delivered, and while anybody waits for its answer: a
  `question` or a `blocker` sent to it, before or after the report. A progress note, a question back or a reply to an
  earlier message is no answer. `waits.open` says what keeps it open.
- At most five tasks close per tick. The first start that finds finished tasks alerts the operators once: how many
  close in an hour, how to keep one, and how to switch it off.
- The giver finds one line in the task's thread. It starts no turn. The task's secret grants end, and the line names them.
- `fleetctl followup <id>` opens such a task again, in the session that worked on it, on a free slot of the same agent.
  With no free slot, or no kept session, it says so and what to do. A task closed with `fleetctl done` stays closed.
  The reply names the secret grants that ended, for they do not come back by themselves.
- Bringing the session back takes a while. Follow-ups that come meanwhile wait for it, in order; other messages to that
  slot are held and go to the session that is brought back. The ledger records the reopening, so a fleetd that starts
  after a stop in between finishes it, or closes the task as it was and says so in the thread.

**One that asks** is reminded of once to the one it asked after the same time, and once more to the orchestrator
after as long again (its question goes there sooner, [below](#agent-questions)). That is whoever gave the task, unless the agent wrote to somebody else: then the giver is told
nothing of it. Nothing about a guest's task is told to the orchestrator.

Whom an agent asks, and whose message keeps its task open, only the operator's side sees, and the one it asks. Others who
may see the task see that it waits and why, without names (`fleetapi.Waits.For`).


**Messages are not lost to a restart or an outage.** Every relay is written to the ledger *before* it is sent
and marked delivered after, so a brief fleetd was typing when it stopped (a power cut, a deploy)
is found by the next fleetd and sent again, once its receiver's session is up, with a note that it
may be a second copy. A relay counts as delivered only when its `SendMessage` says so for the
receiver (the relay's `claude -p` exits 0 either way) and what it sent is what it was given, but for line ends: the
relay's hook refuses other words before they go out. The message stands between marks that are random for each. What the
model does not copy is tried once more, and one over 12 KB is not given to it at all: such a message is laid down as a file
(`/work/inbox/messages/`, on the host `messages/` beside the relays), and the receiver is told to read it, under the same
line of who wrote it. Such files are deleted once they are older than 14 days. When that fails too, or other words did arrive, the message is over: you are alerted, its sender is
told, and what is behind it goes on. One that did not get through — the session
was restarting or rotating — is tried twice more, 5 s and 15 s later. A follow-up, cancel notice or
`tell` whose receiver still cannot take it — its host does not answer, its container is down, or the
relay has not gone through in 75 s — is **held**: fleetd answers `queued` (HTTP 202; fleetctl prints
the line and exits 0), keeps the message on the ledger, and sends it, in order with anything held
before it, when the receiver is back, headed by a note saying when it was sent. A message to a
receiver with one still held waits behind it. A held message has no age limit and no limit on tries:
it stays until it is delivered or its task closes (the cancel notice, written as the task closes,
still goes). Tries back off — 30 s, doubled after each failure in a row, up to 5 min — and a receiver
whose host is out of reach or whose container is down is not tried at all. When one has been held
longer than `held_alert_after` (default 1 h) you get one alert, and `fleetctl result` and
`fleetctl inbox` mark it `(held: not delivered yet)`. A brief is never held: a `run` whose brief does not get through closes
the task `undelivered` and fails, so its caller places it again. In the other direction,
`fleetctl tell` in an agent's container retries for a few seconds and then queues the message in
`/work/.fleet/outbox/`; fleetd reads the outbox with each look at the container, delivers it as the
agent's, and removes it. An item that cannot be sent stays in the outbox, however long (one to a name
fleetd does not know is dropped, and you are told). A `run` repeated with the same `--task` (its answer was lost) returns the
agent that already has it instead of giving the task to a second one.

**A power cut does not close a task.** PC2 has been power-cycled dozens of times in a night, and every
open task must come back where it was. Three clocks would otherwise mistake a host that was off for
an agent that failed, so none of them runs while the host is out of reach or the container is down:
the 12 h / 24 h idle clocks (fleetd adds the time away to a per-state `idle_away` and idle ignores
it), and crash rotation. For `host_settle` (default 10 min) after a host returns, or after its boot id
changes, a pane that will not start is restarted without being counted toward `restart_failures`, and
the count is cleared; inside the container `agent-run` likewise does not count a pane's quick deaths
in the first `FLEET_BOOT_GRACE` seconds (default 300) of the host's uptime. A session that really
crashes still rotates once the host has settled.

A session that was working on a task when it was cut short is told, once, to carry on. Besides the
base text, fleetd adds what it already has: the task and the first lines of its brief, the messages
that arrived while it was down (they are sent next), each worktree's branch and `git status --short`
summary, and that background commands it started were killed and must be run again if still needed.
Worktrees are found under `/work/wt` and under `<code>/.worktrees/<agent>/`, so both appear in
archive manifests.

### Archive — copy, verify, then stop

1. Only act on an idle session (`status: idle`). A busy one waits for the next tick.
2. Write `~/.karmax/fleet/archive/<agent>/<date>-<sid8>/`:
   - `manifest.json`: agent, host, account, session id/name, task id, started/ended, turn count and usage
     summed from the transcript, cwd, last assistant message
   - `transcript.jsonl.zst` plus any subagent transcripts
   - `worktrees.json`: path, branch, upstream, clean?, unpushed commits
3. Verify by hash. Only then stop the session (`claude stop` / kill the pane).
4. Worktrees: clean and pushed → unlocked and `wt remove --no-hooks` (`git worktree remove` in an image
   without worktrunk), which also deletes the branch once it is merged. "Pushed" is every commit on some remote
   branch, not on the upstream: agents push without `-u`, and a worktree made from `origin/main` has
   main as its upstream. (Judged by the upstream, every task's worktree was kept, and resets slowed
   with each one.) Anything uncommitted or unpushed, or a worktree git cannot read → stays, locked,
   listed in the manifest and in `fleetctl ls`. Never discarded by fleetd.
5. Write `/work/.fleet/next` empty and restart the pane → fresh standby `agent-NN`.
6. Optional: hand the manifest's summary to `karmax memory add`, so the orchestrator remembers what was
   done without re-reading a transcript.

**Restore:** `fleetctl restore <archive-id>` puts the transcript back in that agent's `~/.claude/projects/…`,
archives whatever is current, writes the id to `/work/.fleet/next` and restarts the pane. Same agent by
default — its worktrees live on its private volume. Retention: until the cleanup pass (below) finds
one older than `cleanup.stale` whose task is closed; `fleetctl archive prune --older 180d` cuts sooner.

### Cleanup — what finished work leaves behind

Agents keep what tasks leave: worktrees and clones in `/work`, scratch, downloads in `/work/inbox`,
toolchains under the shared code's `.worktrees/<agent>`, and caches in the container (Go's build and
module caches, npm, pnpm, pip, Playwright's browsers). fleetd deletes them once nothing has used them for
`cleanup.stale` (default a week), in one pass every `cleanup.every` (default a day, the first 15 minutes
after fleetd starts), or now with `fleetctl cleanup [--dry-run] [--json]` (full scope; `POST /v1/cleanup`;
one pass at a time, 409 while one runs).

- **What a pass looks at.** Every agent's container whose slots have no task and none at work, and that
  is not out of reach: the entries of `/work` (not `.fleet`, fleetd's and agent-run's own files; not
  `.claude`, Claude Code's for sessions in `/work`; not `code`, a sandbox's code volume; no mount), of `/work/wt`, `/work/inbox` and `/work/.secrets`, and
  its caches. On fleetd's machine, the shared code's `.worktrees/<agent>` and a slot's `<agent>-<k>` for
  those same agents; nothing else under `.worktrees` is the pass's. And fleetd's session archives older
  than the cutoff whose task is closed (an open task may still restore one).
- **Unused** is nothing in the item written, changed (ctime) or read (a file's atime; reading a
  directory does not count, the walk itself reads them) since `now − stale`, judged by `find` in one
  file system. Go's build cache goes by entry, by mtime (Go marks a used entry so); Go's module cache by
  module version and download zip; any other cache directory by what sits in it.
- **Never deleted: work found nowhere else.** An item holding a git checkout with changes not committed
  (`git status --porcelain`, untracked files included, and the tree a temporary index makes with
  assume-unchanged and skip-worktree cleared: hidden edits are changes), commits no remote has (a
  worktree's HEAD; a repository or submodule of its own, every branch and tag), or a stash (a
  repository or submodule of its own) is kept, listed, and you are told once (an alert, one per
  item, until it goes or comes back). A squash-merged branch whose remote branch was deleted and pruned
  looks unpushed: it is kept and told, for you to delete. Worktrees go through `git worktree remove`,
  never forced, so their repository forgets them, lock and all. Git runs with no hooks, fsmonitor or
  untracked cache, and sees every untracked file, whatever the repository's config says.
- **A done task's worktrees** (`cleanup: {on_done: true}`, the default) go when its session is
  archived: what they hold found nowhere else is first pushed to a new ref
  `refs/fleet/rescue/<task>/<nanos>-<sha>` on the repository's origin (never forced; the branch is never
  pushed). A parked, stale or rotated task's are recorded as its, open, and never removed until it
  ends for good. A worktree no task's row names is never forced: `fleetctl cleanup` keeps and lists
  it, and removes it only when it is clean, fully pushed, with no untracked files and no stash.
- **Ignored files are not rescued.** Build output, `node_modules`, a `.gitignore`d `.env`: they go with
  the worktree. Untracked secrets (`.env*`, `*.pem`, `*.key`, `id_*`, `.secrets/`, `credentials*`,
  `*.p12`) and files over `cleanup.rescue_max_file` (5 MiB) are not pushed either; they, an ignored
  file on that deny-list written since the worktree was made, and a stash made on its branch keep the
  worktree `pending_review`: you are told, and it stays until you look. `fleetctl cleanup release
  <task|path>` closes its row and leaves it where it is; `--drop` rescues it a last time (no secrets,
  no big files) and removes it. A row whose worktree is gone closes at the next pass; `fleetctl
  cleanup` pushes a review worktree again only when it changed.
- **Where it runs.** `internal/cleanup`'s one shell script, in each container (`docker exec`, a host's
  agents one after another) and on fleetd's machine for the shared code, so no `find` over NFS. A pass
  is the event `fleet.cleanup`: bytes freed per place, what it kept and why, where it did not look.
  Git on fleetd's machine has a limit there: 2 minutes to look, 10 to go through a work tree, 15 to
  push or fetch. Past it git is asked to stop, and killed after 10 more seconds; the place is kept, the
  pass goes on, and the event is `fleet.cleanup.stopped`.
  A script in a container ends there too, about a minute before fleetd would give up on it (20 minutes
  in all), with the same event. It holds `/tmp/fleet-cleanup.lock` in the container while it runs, so
  one cut off from fleetd (a restart, a lost connection) never has a second beside it.
- **A rescue is on record before the removal.** The ref is in the ledger and in a `fleet.worktree.rescued`
  event before anything is removed. If the removal is cut off and what is left is rescued again, the
  reason names the earlier ref.
- **Config.** `cleanup: {every: 24h, stale: 168h}`; `enabled: false` stops the schedule (fleetctl
  cleanup still runs). `every` is at least an hour, `stale` at least a day: less deletes what an
  agent between two tasks still uses.

### Worktrees — worktrunk

Every worktree in the fleet is [worktrunk](https://github.com/max-sixty/worktrunk)'s (`wt`, pinned in
the image with its checksum). The shared code's `.git` is every container's and Kali's at once, so the
fleet's system config in the image (`packaging/fleet/home/worktrunk.toml`, at
`/etc/xdg/worktrunk/config.toml`) sets the rules where every agent's `wt` reads them:

- **Where.** The branch `fleet/<agent>/<topic>` of `<repo>` is `/work/wt/<repo>.<agent>-<topic>`: the
  agent's own volume, one directory deep, where fleetd looks. A worktree a kbuild job builds in takes
  `--path <code>/.worktrees/<agent>/<topic>` instead, which the build host can see.
- **Locked when made** (a pre-start hook). A worktree in `/work` is missing everywhere else, so an
  unlocked one is dropped by the first `git worktree prune` on Kali or in another container. wt leaves
  a locked worktree alone; fleetd unlocks the ones it removes, and locks one again that it could not.
- **Only one's own.** A pre-remove hook (`/opt/fleet/worktree.sh mine`) refuses `wt remove` and
  `wt step prune` of anything but the agent's `/work/wt` and `<code>/.worktrees/<agent>`: never the
  operator's worktrees, nor another agent's.
- **No merges.** `wt merge` would fast-forward main in the operator's own checkout: the config turns
  off its commit, squash and rebase steps, and a pre-merge hook refuses. Agents push and report.
- **Claude Code's own worktrees** (`EnterWorktree`, a subagent's `isolation: worktree`) go through
  wt too: the agents' `settings.json` routes `WorktreeCreate` and `WorktreeRemove` to
  `/opt/fleet/worktree.sh`, on the branch `fleet/<agent>/<name>`. worktrunk's own skill is in every
  container beside the fleet's, from the same pinned release.
- A repository's own hooks (`.config/wt.toml`) need an approval the first time, and nobody is there to
  give it: an agent reads them and passes `--yes`. fleetd's removals run no hooks.

On Kali, `wt` is worktrunk too, for the operator, their Claude sessions, the orchestrator and the
desk. Its config (`~/.config/worktrunk/config.toml`) puts worktrees in
`~/code/worktrees/<repo>/<branch>`: inside the shared code, so every container sees them at the same
path and never takes one for missing. zsh has its shell integration (`wt switch` changes directory),
and Claude Code has worktrunk's plugin (its own worktrees go through `wt`; `wt list` shows which
worktrees have a session working). The lead reviews an agent's branch in a worktree of its own:
`wt switch --create review/<task> --base <branch> -x go -- test ./...` (the guide has it).

## Fleet ledger — logs, metadata, status, quota

Everything about every agent is recorded by **fleetd**, not by the orchestrator's model. Bookkeeping
done in LLM turns would cost quota and miss things; a reconciler loop doesn't. The orchestrator
*reads* the ledger, and is *told* when something changes.

### What each agent emits

Three documented Claude Code taps, configured in the image, plus what fleetd observes from outside:

| tap | gives | how |
|---|---|---|
| **Status line** | Per account: `rate_limits.five_hour` / `seven_day` → `used_percentage`, `resets_at`. Per session: `context_window.used_percentage`, `cost.total_cost_usd` (list-price estimate), model, `session_id`, cwd. | `statusLine` command = a 5-line script that writes the stdin JSON atomically to `~/.claude/fleet/status.json` and prints a short line. `refreshInterval: 30` keeps idle sessions reporting. Claude Code also refreshes it when a window passes `resets_at`. |
| **Hooks** | Activity timeline: `SessionStart`, `UserPromptSubmit`, `PostToolUse` (name + success only), `Stop`, `StopFailure` (+ error type), `Notification`, `SessionEnd`. | One hook script appends one JSON line per event to `~/.claude/fleet/events.jsonl` — session id, event, time, a few fields. |
| **OpenTelemetry** | Authoritative accounting: `api_request` (model, input/output/cache tokens, cost, duration), `api_error`, `tool_result`, plus counters for sessions, lines changed, commits, PRs, active time. | `CLAUDE_CODE_ENABLE_TELEMETRY=1`, `OTEL_{METRICS,LOGS}_EXPORTER=otlp`, `OTEL_EXPORTER_OTLP_PROTOCOL=http/json`, endpoint = fleetd's OTLP receiver, `OTEL_RESOURCE_ATTRIBUTES=fleet.agent=agent-03,fleet.host=kali`. Prompts, responses and tool parameters stay **redacted** (the default) — the transcript is the full record, and it is archived. |
| fleetd, from outside | Liveness, busy/idle (`claude agents --json`), pane alive, container CPU (the cgroup counter, averaged between two looks; 100 % is one core) and RAM (`docker stats`), restarts, OOM kills, image and Claude Code version, disk use of `/work` and `~/.claude`. | Polled every 30 s through the exec prefix. |

Files inside the container are only a buffer: fleetd ingests them each tick and truncates
what it has stored.

### What fleetd keeps

SQLite at `~/.karmax/fleet/fleet.db`:

| table | holds | retention |
|---|---|---|
| `agents` | name, host, account label, plan, allowed models, container id, image digest, Claude Code version, resources, enabled/disabled + reason | forever |
| `sessions` | session id, agent, task, started/ended, end reason (task done, stale, crashed, restored), turns, tokens by kind, list-price cost, peak context %, cwd, worktrees, archive id | forever |
| `quota` | per account: 5 h and 7 d used %, `resets_at`, source (status line or `StopFailure`), time | every sample 7 days, hourly after that, forever |
| `usage` | tokens and cost per agent × model × hour, from OTel | forever (it's small) |
| `events` | hook events, OTel errors, fleetd's own actions (spawn, rotate, archive, restore, relay, cooling, disable, restart, OOM) | 90 days raw, then daily counts |
| `tasks` | KARMAX task id, agent, assigned/closed, outcome, branch, PR | forever |
| `relays` | cross-PC messages: from, to, time, size, delivered? (text kept 30 days) | 30 days |
| `host` | CPU/RAM per container, 1-min samples | 7 days |

Plus the archives (transcripts and manifests) and fleetd's own log in journald.

### Quota, specifically

- **It is the account's truth, not the fleet's guess.** The status line reports the subscription's
  real window. That includes anyone else using it: if you work on agent-03's subscription yourself,
  agent-03's quota drops and the fleet sees it on the next refresh.
- **Only after a first API call.** A freshly rotated session has no `rate_limits` until it does
  something, so fleetd keeps the last known value per account, ages it out at `resets_at`, and shows
  "as of HH:MM". No probing — a probe would spend the quota it measures.
- **The orchestrator's own windows** already reach KARMAX's breaker from every harness turn, and the
  existing `harness.list` tool returns them as `rate_limits`. fleetd reads that for the `karmax` row (not with `karmax: {quota: false}`),
  so the roster covers all nine subscriptions.
- `cost.total_cost_usd` is a list-price estimate. On subscriptions nothing is billed per token; it's
  kept to compare tasks and agents, labelled as such.

### Who writes

Whatever comes to an agent or the orchestrator begins with who wrote it (`internal/who`), after the relay's own first
line: a brief, a follow-up, an answer, a cancel's reason, a `tell`, a memory suggestion, the reason of a gateway call. So
does `fleetctl desk tell`, and `fleetctl prompt`, but for a command (`/compact`, `!ls`).

```
From: Ada Example <ada@example.com> (operator, fleetctl)
From: session review, for Ada Example <ada@example.com>
From: session agent-03, for Ada Example <ada@example.com>
```

- A person is who Tailscale says asked, whatever `--from` says. A request with fleetd's own token is
  `the operator`, or `host` of `customize.yaml`'s `people:`.
- An agent's name counts only with that agent's own key; with another's the line names who really asked. `fleetd` is
  nobody's name: a request with it is refused.
- A session has "for" where fleetd knows whose it is: the person who asked on the tailnet, or for an agent the person
  who gave its task. The words of fleetd itself (`[fleetd] …`) have no line.
- The ledger keeps the text as it was sent and the line beside it, so a held message still names its writer, and
  `fleetctl` and the console show the text without it. A line of the text that could pass for one, or for fleetd's own
  words (`[fleetd] …`), is quoted with `> `, in one place that every message passes (`seal` in `internal/daemon/writer.go`).
- What the line looks like, what it means to a session and `people:` are in
  [FLEET-CHAT-API.md](FLEET-CHAT-API.md#who-writes).

### Who sees it

| reader | how |
|---|---|
| **The orchestrator** | `fleetctl status --json`: one compact row per agent — state, task, idle, 5 h %, 7 d %, reset times, context %, allowed models. Read before assigning work. Its persona says: don't give an agent at `low` or `reserved` a big task when another is free. |
| **The orchestrator, pushed** | fleetd POSTs state changes (`fleet.agent.cooling`, `.quota_held`, `.quota_reset`, `.disabled`, `.stale`, `.idle_on_task`, `.crashed`) to a KARMAX **webhook route** — `webhooks.routes` in `karmax.yaml` already turns a POST into a bus event — so they arrive as orchestrator turns. Existing feature, no daemon code. |
| **You, at a terminal** | `fleetctl ls` (AGENT HOST STATE TASK IDLE 5H% RESET 7D% WEEK ROOM CTX% MODELS), `fleetctl quota` (each account's windows and week room, and the agents their quota holds back, until when), `fleetctl quota wait [<agent>…]` (until a hold lifts; exit 4 at `--timeout`, 12 h), `fleetctl events agent-03 --since 2h`, `fleetctl usage --by agent --since 7d`, `fleetctl history agent-03`. All take `--json`. |
| **You, in the KARMAX app** | A **Fleet** dashboard, created once with KARMAX's existing `dashboard` tool. fleetd rewrites its `data/*.json` under `~/.karmax/dashboards/<id>/` every tick; the app renders straight off those files. No daemon code. |
| **Quota holds** | An agent is held back from new tasks by its quota while it is rate-limited (`cooling`), `low` (5 h ≥ `low_5h`) or `reserved` (7 d ≥ `reserved_7d`); its slots share the hold. Slot 1's tick tells the orchestrator once when a low or reserved hold begins (`quota_held`, with when it lifts; a rate limit is told as `cooling`) and once when the hold lifts (`quota_reset`), even if the agent was down or out of reach at the reset (`quota_held` in its state remembers the hold until its end is told). Claude sessions, which get no pushes, run `fleetctl quota wait` in the background. Short of a hold, the week decides who gets work: `week_room_per_day` is on every row of `status --json`, every candidate of `pick`, and every account in the TUI's Quota tab (WEEK ROOM: amber under half a fresh week's pace, red under a quarter). The fleet skill and the orchestrator's brief say how to spend the weeks. A status line has the windows only as of a session's last turn, so fleetd also reads each account's live windows itself every `quota_probe` (default 1m, at least 20s, negative is off; one token of Haiku asked with the agent's own token, the answer's rate-limit headers read, source `probe` in `fleetctl quota`): the Quota tab, the Fleet cards and the pick always have the newest of the two. `r` in the Quota tab (or `fleetctl quota refresh`) reads every account now, the orchestrator's too (by this machine's Claude login). <br><br>An account whose Claude login no longer works is held too, as `signed out, needs a login`, with the time since when in `ls`, `quota`, the TUI and the API in place of its old quota. In doubt it is not held. Only the API's own JSON error (HTTP 401 or 403, `authentication_error` or `permission_error`) counts as a refusal, never a proxy's page, a 5xx or a timeout, and only refusals in a row at least 2 minutes apart hold: of the quota probe, or of the login in the agent's container. A session's authentication error, or a message that did not get through for the login, has fleetd try that login in the container (one token of Haiku, with `curl`). While an account is held its login is tried there every 5 minutes, and the hold ends when it works, when a session there ends a turn well, when the container has another login, or by `fleetctl enable <agent>`; a hold of the probe also ends at a good probe. When all logins heard of lately are refused, or most of them began to be within 10 minutes, nobody is held for it, or within 5 minutes after it, and you are told once: that the provider refuses all logins, or, while others work, which accounts are refused and what to do for each; those are held once that has lasted 2 hours. You are told once per dead login, and once when it has worked again, whatever ended the hold in between. A run that cannot start on its agent, because the login is dead or the session could not be put on the run's model, goes on to another agent with its files: at most two others for one run, whatever the causes, none twice, and the answer names each agent passed over and why. For a dead login a run that named its agent (`--agent`) stays with it, the giver is told at once, and the brief goes out when the login works. |
| **Dead logins** | A task that cannot start on an agent because its Claude login is refused (the API's 401 or 403, or "Not logged in") goes to another agent, and from that first failure on the agent and its other slots are *set aside*: no new task goes there, one notice names it (outside the quiet hours of `requests`, else in the morning if it still is), and `ls`, `pick` and `quota` say why. fleetd tries the login in the container on the next tick and then again and again; the first try, turn or relay that gets through brings the agent back by itself, as do `fleetctl enable` and a new login. A try that gets no answer proves nothing: then a quota probe that works brings it back at once, and 30 minutes without an answer do too. Outside a start a login counts as dead (`signed out`) only after two refusals in a row at least 2 minutes apart; a container without any login answers a try with no. When the logins of all accounts that could take a task are refused within 30 minutes, it is taken for the provider's trouble and nobody is set aside. |
| **You, on your phone** | `karmax notify` for the few things worth a push: an agent disabled, all agents cooling, a crash loop, a 7-day window ≥ 90 %. |

## Putting the fleet to work from any Claude session

Any Claude Code session on the machine running `fleetctl` (and the orchestrator) can hand work to the
fleet and read it back by task id, without knowing which agent is free:

    fleetctl skill install        # writes ~/.claude/skills/fleet/SKILL.md (and fleet-memory); `fleetctl guide` prints the same text
    fleetctl run --repo <repo> "<brief>"      # picks a free agent, prints the task id
    fleetctl wait --task <id>                 # blocks until the agent reports
    fleetctl result <id>                      # reports, branch commits, state
    fleetctl followup <id> "<fix this>"       # or: fleetctl cancel <id>
    fleetctl done --task <id>                 # after reviewing and merging; a forgotten one closes by itself

The skill carries the whole loop (briefs, fan-out, review rules, exit codes), so a fresh session that
sees a task it can delegate knows how.

## The operator's memory, read-only

The orchestrator keeps the operator's long-term memory in a gitloom namespace. fleetd lets the fleet read it
(`memory:` in fleet.yaml; without `url`, `key_env` and `namespace` there is none, and the operator's side and its tasks can have
[the shared memory](#memory-in-peoples-sessions) in its place):

    memory:
      url: http://127.0.0.1:8787     # gitloom on fleetd's host
      key_env: GITLOOM_API_KEY       # its key, in the env file
      namespace: mira                # the orchestrator's namespace

    fleetctl memory recall "<query>" [--limit N] [--json]   # GET /v1/memory/recall
    fleetctl memory suggest "<fact>" [--why "..."]           # POST /v1/memory/suggest
    claude mcp add --scope user fleet -- fleetctl mcp       # the same, as MCP tools memory_recall and memory_suggest

- **How it asks.** The way the orchestrator's own search does: gitloom's fused ranking (unranked, hits tied
  at 1.0 came back in path order), a share of content per hit (1,200 characters each, at least 3,000 and at
  most 24,000 in all: whole files ran to 145 KB for five hits) and no provenance, a git-log walk per memory.
- **Only the orchestrator writes.** A gitloom key cannot be made read-only, so it stays in fleetd, which
  sends it only on GETs of gitloom's read routes and never returns it, in an answer or an error. A
  suggestion is a message to the orchestrator (filed under the agent's task); it saves it with its own
  tools, or not.
- **Who may.** The full scope (the operator, their sessions, the orchestrator, an admin device) always.
  An agent only while its current task, in the ledger, is admin work: assigned with the full scope, for
  the operator's side (not for a login), to an agent that is not a sandbox. Never on a guest's task. A
  guest on the tailnet and the console never, not even to read. Secrets and
  the KARMAX gateway follow the same rule (`operatorWork` in fleet/internal/server).
- **Which agent.** Every agent has the same relay token, so each container also gets `FLEET_AGENT_KEY`
  from `fleetctl render`: an HMAC of its agent's name under the full token, which no agent holds. fleetctl
  sends it as `X-Fleet-Agent: <name>:<key>`; fleetd checks it and refuses one that does not verify. A
  worker in the container (agent-03:2, agent-03-s2) uses its container's key. An agent with a key tells as
  itself only. After upgrading fleetd, `fleetctl render` and recreate the agents to hand out the keys.
- **The skill.** `fleetctl skill install` writes `~/.claude/skills/fleet-memory/SKILL.md` too, for the
  scopes that may use memory (full: the operator, by token or on the tailnet; relay: an agent): recall
  before work the operator has history with, suggest durable facts, never secrets. It asks fleetd who it
  is (`GET /v1/whoami`); for a guest it writes the fleet skill alone and removes a fleet-memory skill
  fleetctl wrote earlier (one whose frontmatter is fleetctl's; nothing else in the directory). When
  fleetd cannot say, it leaves fleet-memory as it is.
- **The MCP server lists what you may use.** `fleetctl mcp` asks `GET /v1/whoami` at `initialize` (or
  the first `tools/list`), and lists `memory_*` and `karmax_*` only for full and relay; a guest, and
  anyone fleetd cannot place, sees none of them, and a `tools/call` of one is refused with JSON-RPC
  error -32602 before fleetd is asked. fleetd still decides each call; this only keeps a session from
  being offered tools it would be refused. A whoami that fails is asked again on the next request.

## Memory in people's sessions

Desk and lead sessions, and chats with agents, are told what KARMAX's memory has on a message. It is read for the person who
wrote that message, by the right `memory.recall` ([FLEET-ACCESS.md](FLEET-ACCESS.md)), and asked of KARMAX
(`karmax.api_url`), not of gitloom. The fleet's workers are not part of it.

**Reach `shared`** is what a company shares, and nothing else: KARMAX reads that section alone, whatever fleetd asks. It is the only reach unless
fleet.yaml says `wide: true`.

    memory:                # in fleet.yaml; both work without the url, key_env and namespace of the operator's memory
      boundary: acme       # a must: whose fleet this is, a name of memory.shared in karmax.yaml
      wide: false          # true allows reach own, organisation and all

- **The right `memory.recall` is the permission to read that company's section.** No login is looked up, so give it to nobody of another company,
  by a login, a domain or a device. An admin of the fleet has it too. A login that is not plain ASCII has no memory.
- **A memory right that does not fit fleet.yaml** (there is no `boundary`, or the reach is not switched on) is refused by `fleetd -check` and
  `fleetctl access check`. With one, or any other fault in customize.yaml, nobody has memory until it is put right, an admin neither; fleetd says so
  to the operator. A memory right that does not fit takes nothing else of the file away.
- **Everybody who may read the session needs the right**, its owner too. Else it gets nothing, and says so once, by the group's name.
- **People who only share its OS user do not count here.** Whoever has, starts or writes in another session of the same OS user can read this
  session's files, and in them what it was told from the section, without having the right. That is so by design: the operator has read each note in
  the section and allowed it for all groups. The same goes for those who wrote in the session before, and for the admins of the fleet. So do not
  put into the section what one of them may not know.
- **`memory keep` is refused.** `memory suggest` hands the text to the orchestrator with the writer's name; nothing is shared before a yes.
- **A session's rules** say how to search, once a group has the right. The persona (`persona:` in fleet.yaml) needs none of this, and this needs no persona.

**A project's lead** is nobody's session, so it is not read for who wrote: in each turn it has the shared section, when everybody who may read it has
the right to that, and the notes of its own project, always. `fleetd -check` warns of each group whose missing right takes the shared part from a lead.

- **A project's notes** are fleetd's own: each merged or finished step with its agent's last report, each decided gate, each answer to a question, and
  what the lead says with `--learned` (`--learned none` for nothing), which its merge and its `done` of a plan task need. What an operator writes is not
  filed, only that a gate was approved or denied. They are in fleet.db, stay when the project
  is closed, and are told to that project's lead, and to its agents by `fleetctl memory recall` while everybody who may watch them sees the project.
  What an agent says on a task of the operator's side is left out: it may come from the operator's memory.
- **`memory suggest` in a lead's session** writes to nobody. It waits 30 days, at most 50 of one project at once, in the list of approvals (`memory.share`) for an operator, whose yes goes
  to the orchestrator that saves it.
- **An agent on an operator's task** has the operator's memory only while nobody else may watch that agent. Else it has the shared one, or none, and of KARMAX's
  tools only those that `karmax.watched_tools` names.

What follows on people's own notes, and the tables, is for `wide: true`.

- **Who asks** is what fleetd knows: the caller whose message it typed in, or whose Enter came through it. A `From:` line in a text
  proves nothing. When it is not sure, no memory is read and the session is told so. That is so for two people's words in one message, for
  words typed on fleetd's host itself, while somebody else's message waits, one of an agent's or of fleetd's too, and after somebody else typed
  at the session's terminal. After a start of fleetd the first Enter in an older session is not sure either: what stood in its box is not known.
  A login with characters that are not plain ASCII is nobody's.
- **What they are told**: `own` is their member namespace in KARMAX, `organisation` that and their company's shared section, `all` that and the
  operator's memory. The directory must map their login (`karmax directory map tailnet <login> <member>`), and their person needs the company.
- **Where others may read the session**, what is the writer's alone never comes into it, whatever those others have. A search says that it was left
  out, and that a chat of their own is the place to ask. On the rest the reader with the fewest rights decides: `all` is cut to `organisation` where
  one has only that, and where one has no right to memory the session gets none, and says so once and at each search.
- **Others are** the session's owner when somebody else writes, the people whose groups may read it, and those who can read the files of its OS
  user: whoever has a session there, may start one by `user:` or `as_operator`, or may write or answer in another session of that OS user
  (`desk.send`, `desk.answer`, `chat.send`), whose Claude Code runs commands for them. Somebody who once had one there counts too, but only for what
  is the writer's alone; `desk.json` remembers them. Where an OS user is shared like that, `memory keep` is refused. While it cannot be told who
  shares it, the session gets no memory.
- **An admin of the fleet reads every session**, with what its writer was told of their own in it. They count as others only where a group names them too, and then have `all`. The notes say so
  where a person's own can be among them.
- **Readers added later** can read what the session was told before, its answers too. From then on nothing of the writer's own is added. To keep
  the earlier ones from them, end the session before you give the right.
- **Beside a message** stand at most 5 notes of 1,500 characters, within 300 ms. In a session: `fleetctl memory recall`, `memory keep` (the
  writer's own memory) and `memory suggest` (for all, after a yes). In a chat: the tools `recall` and `remember`.
- **The app** shows only "Looked into memory".
- **An older KARMAX** gives no memories, and the log says why.

Which set-up gives a person their **own** notes in a session of the desk:

| The session | Their own notes |
|---|---|
| Theirs, under an OS user of their own, and no group lets anybody else read it, or write in any session of that OS user | Yes |
| The same, and a group lets others see, write or answer in it | No |
| The same, and others may write or answer in **another** session of that OS user | No |
| Theirs, under an OS user that a group's `user:` gives to others too, or to a whole domain or device | No |
| Theirs, under an OS user where somebody else has a session, or once had one | No |
| Somebody else's | No |
| Under fleetd's own user, its owner no admin of the fleet | No memory at all: it can read that user's files, fleetd's tokens too |
| Under fleetd's own user, an admin's or the desk's own, and only that one person may write in the sessions of that user or start them | Yes |
| Under fleetd's own user, and a group lets anybody else, another admin too, write or answer in any session of that user | No |
| Any, and one of those others has no `memory.recall` for this session | No memory at all, for nobody |
| A chat with an agent, theirs, and no group lets others read the chats of its profile | Yes |

So give each person an OS user of their own. A lead runs under one user with every other lead: who may write to one of them counts in all. Where
a group may write in one session of an OS user, give it `memory.recall` for all sessions of that user, or the others there lose memory altogether.

Each session has a key of its own, in its environment (`FLEET_DESK_MEMORY`). It ends with the session. A session that ran before gets one when it
is started again.

**Outside the desk** the same right gives the shared memory alone: never anybody's own notes, and never the operator's memory.

- **A person at their own machine**, on the tailnet: `fleetctl memory recall` and `suggest`, by their login. The entry may name any
  session, project or profile. `fleetctl whoami` says `memory: shared`, and only then do `fleetctl mcp` and `fleetctl skill install`
  offer it. `suggest` goes to the orchestrator with their login on it.
- **An agent**, while it works on a task that such a person gave from a device of their own, or that the lead of a project gave which an
  entry names (`projects`). Asked anew each time, by the groups as they are now. At most 5 notes stand beside the brief, too; a brief
  waits 2 s for them at most and goes out without them. Never on a guest's task, and never in a sandbox.
- **Whoever can read the agent's work counts**: when somebody whom a group lets watch that agent on that project, steer it on any
  project (its sessions share a container), or give it `trusted` tasks, has no right to the shared memory, the agent gets none. On a
  task of a lead, whoever may read or write in the lead's session counts too.
- **Whoever may write or answer in any lead's session counts for every agent** (`desk.send` or `desk.answer` with `projects`, or with
  `sessions` that can name a lead: `lead-shop`, `lead-*`, `*`), because that lead can give work to an agent beside this one in its container. One
  such person without the right, and no agent has the shared memory on these tasks: give them `memory.recall` with `reach: shared`, or narrow
  the entry. Where all of them have it, nothing changes.
- **A task of the operator's side** (the orchestrator, an admin, their sessions) has the operator's own memory where fleet.yaml names one
  (`namespace`), and only that. Where it does not, but has a `boundary`, such a task has the shared memory in its place, with the limits
  above: 5 notes beside the brief, none in a sandbox, and none when somebody without the right reaches the agent. More people count here:
  who may watch the agent on any project, whoever runs commands as the operator (`as_operator`), whoever may read, write or answer in a
  session of the desk that runs as the operator or in any lead's (`desk.view` too: a task can be filed under a project later), and whoever
  sees the agent's calls for the operator's accounts (`approvals.view`, unless its `agents` or `kinds` leave them out). Whoever started a
  session that runs as the operator counts by their rights now, also when their group has lost `as_operator` since.
- **Rights are checked when notes are fetched.** What already stands in a transcript stays there: whoever may read that session later reads it too.
- **The operator's side itself** has the shared memory there too. An admin at their own device is a person like any other: by their login, and
  only when a group of theirs has `memory.recall`; else the answer says why not. The full token and the operator's name nobody: they are
  answered as a task of the operator's is that no agent has, so not while somebody without the right may read one of the operator's sessions.
  A session of the desk keeps the rule of its own above.
- On a fleet without the operator's own memory, `fleetctl memory recall` says in its first line that it asked the shared one; with `--json`
  it is `asked: shared`. Elsewhere both are as ever, and `fleetctl whoami` says which memory it is.
- **While customize.yaml is bad or is being changed, nobody has it**, from the first moment.

In karmax.yaml:

    memory:
      shared: {acme: acme-shared}            # what each boundary shares: a namespace of its own
      people: false                          # true: sessions also read and keep a person's own memory, and read the operator's
      sources: [{boundary: acme, repo: acme/web}, {boundary: acme, channel: slack, chat: C0123}]   # their facts may be shared; never a direct chat

    karmax memory open propose --boundary acme --dry-run          # how many calls of the model it would take
    karmax memory open propose --boundary acme --out list.json    # sorts the notes, opens nothing
    karmax memory open --boundary acme --list list.json --read 12 # after you have read and cut the list: it has each note whole
    karmax memory close --boundary acme --list list.json          # all of it back; or close <id>..., or --unknown, or --all

- **What no list holds:** a person's page, a rule, a how-to, a secret, what was said in a direct chat, a note of which any part has no recorded
  source, and one that another note outdates. `propose` says how many of the last two there are, the dry run too.
- **Notes of which it is not known where they are from.** Older notes have no recorded source, and a scheduled run may have written down
  what it read in a direct chat. They are left out and counted. `propose --with-unknown` makes a list of those alone, each with a
  warning: any may come from a direct chat, and that the model sorted it to the organisation is no reason to open it. Only a person at a
  terminal who has read every one opens that list, with `open --unknown-read`; no agent, loop or script may. What is private or outdated
  stays out with the flag as well. `close --unknown` takes back all that were opened so.
- **Chats that you know to be groups.** Older notes do not say that a chat space or a Slack channel has several people in it, so they count
  as a direct chat's and are in no list. `open propose --groups FILE` takes your word for it: one conversation on a line, as a note's source
  has it (`conv:gchat:<account>/spaces/<id>`). Open the list with the same `--groups FILE`. A thread counts as its space. An older note of a
  thread may have a shortened key without the space's id; name that key itself. New notes store what the chat's service said, and that makes
  the older notes of the same chat known too. Each line says in `group` where that is from. The word of the file is kept with the copy
  alone, not with the note. **A direct chat's id looks the same as a space's**, so look up each one: only a chat whose notes already say
  that it is a direct one is refused.
- **Notes that are only partly for all.** The list judges each fact. Of a note that also has a fact of a direct chat, the others are listed
  one on a line, with `fact`, and only that fact is copied, without the heading it stood under.
- **The full token can go round both checks.** That a person has read the list is asked by the command alone. The daemon cannot see it:
  `/api/memory/open` believes whoever sends the operator's full token, whatever name is in the call, and a program can answer the
  command's question too. The same is so of a correction on the review page, which counts as typed by the operator and may be on the
  usual list: the daemon cannot tell it from one that a program posted with that token. So "no agent may" is a rule here and not a
  barrier. Give the full token to no agent, loop or script.
- **What a turn was shown of memory counts.** A note that a turn saves is no better known than what it recalled: after a direct chat's
  note it stays private, and after one with no recorded source it is not known where it is from, whatever it says itself. A group's
  extraction is shown only what this same group said and what is for all of its company, whatever `KARMAX_MEMORY_SCOPES` says, so what a group corrects in one is a note of its own beside it.
- **What a turn read elsewhere counts too:** another chat, mail, a document, a file, a shell, the web. A note it saves after that is
  no longer its own chat's: it is on no usual list, and that chat is not told it. A tool that does not say what it read counts as one of
  which it is not known (`ToolManifest.NotesReads`).
- **A session remembers it.** What one turn was shown counts for every later turn of the same session, after a restart of the daemon too,
  until the session starts over with an empty conversation. A session that was open before this was kept counts as shown something of
  which it is not known where it is from. What a session reads with the `karmax` command or the HTTP API counts as well.
- **Not noted yet:** the profile that is put before a turn, answers kept or shared between loops, a loop's own reads while circles are
  off, and what the operator says in a direct chat to a session that also answers others.
- **Every list is opened by who has read it.** `open` asks at the terminal how many notes the list has; elsewhere `--read N` says it. With
  another number nothing is opened, by the daemon neither. The usual list needs it as much as the other: notes that were saved before
  reads were noted may have a source that is not all of the truth.
- **`From` says where a note was written**, not that it was never said in a direct chat: judge each line by what it says. The list says so
  at its top, and `open` when it asks.
- **A list from an older version** is made anew for the same notes: `propose --from-list old.json --out new.json`, with `--with-unknown`
  where they have no recorded source. The model judges them again.
- **Closing.** `close --boundary acme --all` takes back everything. A list or an id by which nothing is open is an error that names what is
  shared still.
- **Whole notes only.** Take whole entries out of the list. One whose text was changed in the list is not opened.
- **`--max-calls`.** What the model said of a note is remembered by its text, so the next run goes on with the rest.
- **A copy follows its note.** When the note is forgotten, corrected or outdated, the copy is taken back at once, and what the note says now
  is listed again by the next `propose`. What is only added to a note leaves the copy open.
- **A list is known by what is in it.** `open` prints its name, `<file>@<sum>`. `close` takes the file, that name, or the file name alone if
  only one list was opened by it.

## From anyone's machine — the tailnet

fleetd has a fourth listener, on Kali's Tailscale address (`tailnet:` in fleet.yaml). It takes no token:
each request is from whichever device tailscaled's WhoIs says owns the calling address, and that
device's tag decides what it may do.

    tailnet:
      listen: 100.64.0.1:7878        # bound even before tailscale0 is up (IP_FREEBIND)
      guest_open: 2                  # open tasks one guest login may hold

- **Devices, not logins.** Only devices the operator tags may use the fleet. A tag binds the device's
  Tailscale StableID and the login that owned it when tagged; the device's name is only shown. Renaming
  another machine to an admin device's name gets nothing, and neither does the admin's login on
  another device. Tags live in fleetd's ledger and take effect on the next request: no restart, no
  fleet.yaml edit. `tailnet.operators`, `members` and `member_open` are gone, and a fleet.yaml that
  still has them fails to load.
- **Admin or guest.** An admin device has the full token's scope, and may change access. A guest
  device may use only the sandbox agents lent to it (`sandbox: true` in fleet.yaml; an ordinary agent
  can never be lent): run tasks on them as its login, at most `guest_open` open at once; read, follow
  up, cancel and close its own tasks (`wait --task`, `result`, `followup`, `cancel`, `done --task`,
  `tasks`); `peek`, `cp`, `sync` and `rsh` on a lent agent that is not at work on someone else's task;
  and `ls`, `pick`, `quota`, `usage`, `activity` and `events`, cut to its lent agents and its own tasks.
  Never the operator's memory, gateway or secrets, `prompt`, `tell`, `assign`, `model`, rotate,
  enable, restore, archives, the inbox, or access. The agent reports to their login (`fleetctl tell
  name@example.com`); fleetd files it under the task, and their `wait --task` returns it.
- **Tagging.** From fleetd's machine (the full token) or an admin device:

      fleetctl access                                 # tagged devices, lends, and devices that asked
      fleetctl access admin <device>                  # everything; a guest's lends are dropped
      fleetctl access lend <device> <agent>...        # a guest with these sandbox agents
      fleetctl access unlend <device> <agent>...
      fleetctl access revoke <device>                 # its tag and lends

  An unlend, a revoke or a change of role ends what the device has open at once (a terminal, a copy of
  files, a watch), with a message that says why. So does a project's close for its lead.
  While fleetd cannot read its access list ("database is locked") what is open goes on and the list is
  read again every second; after 30 s a guest's ends, an admin's stays. A queued run is placed by what
  is lent when it is placed, not when it was asked for.

  `<device>` is the full tailnet name (`friend-laptop.tail1234.ts.net`), a short name that is exactly
  one known device's (`friend-laptop`), or its StableID. A device is admin or guest, never both: `lend`
  on an admin device is refused. Whoever types into an agent can read its Claude login, so lend agents
  whose subscription you are happy to share. Every change is a `fleet.access.*` event naming who made it.
- **Knocks.** A device with no tag is refused with its name as fleetd sees it and the command to run
  (`fleetctl access lend friend-laptop <agent>`), and its request is kept as a knock, listed by
  `fleetctl access`. A device must knock (any fleetctl command from it) before it can be tagged by name.
  The first knock of a device in a day is told to the operator through the notifier
  (`friend-laptop (friend@example.com) asked for fleet access`).
- **Who is nobody.** A tagged Tailscale device (a subnet router, whose traffic may be anyone's), an
  address tailscaled does not know (a subnet-routed VPC range: the ACL lets it reach Kali, WhoIs does
  not name it), and any device with no tag: 403. A token sent here counts for nothing. If fleetd cannot
  read its access list, the tailnet is refused (503) while fleetd's own machine, with the full token,
  still works, so it can be repaired.
- **Install.** fleetd serves fleetctl to any person's device on the tailnet, tagged or not, so they can
  knock with it: `curl -fsSL http://<kali>.<tailnet>.ts.net:7878/install.sh | sh`
  (Windows: `irm http://<kali>.<tailnet>.ts.net:7878/install.ps1 | iex` in PowerShell, or
  `powershell -NoProfile -ExecutionPolicy Bypass -Command "irm …/install.ps1 | iex"` in cmd; the sh
  script hands Git Bash to it) downloads the build for
  their OS from `/dl/`, runs `fleetctl connect` (saved in their config dir; it prints who fleetd knows
  them as), and `fleetctl skill install` (the fleet skill; fleet-memory too for an admin). Then, if
  `claude` is on their PATH, it registers the MCP server in their Claude Code user config:
  `claude mcp add --scope user fleet -- <installed fleetctl> mcp`. A `fleet` server already there with
  the same fleetctl is left alone; one with another path is removed and added again; no other server is
  touched. It prints one line saying which, or, without `claude`, the command to run later. Run again,
  it upgrades in place and leaves one fleetctl: install.sh replaces the fleetctl on PATH where it is,
  and removes a copy an earlier run left in its other place (`~/.local/bin` or `/usr/local/bin`; one it
  may not remove is named, with the `sudo rm`). install.ps1 keeps one `%LOCALAPPDATA%\fleetctl\fleetctl.exe`:
  a running one (Claude Code keeps `fleetctl mcp` running) is renamed aside and removed, now or on the
  next run, and its settings stay out of the caller's session. The builds come from `fleet/scripts/dist.sh`, into
  `~/.karmax/fleet/dist`; rerun it after changing fleetctl.
- **The fleet's own name.** fleetctl's TUI shows KARMAX (the opening logo, the title bar, the window
  title) unless `customize.yaml`, beside fleet.yaml on fleetd's host, gives another:

      client:
        name: Nyx        # 1 to 10 letters, digits, spaces or dashes

  fleetd serves the `client:` part alone at `/install.yaml`, to any person's device on the tailnet, and
  reads the file on each request: no restart. The `groups:` part never leaves the host. `fleetctl
  connect`, which both install scripts run, saves it with that fleet's own files, so a switch of fleet
  switches the name; every start reads the saved copy, with no network. Once the TUI has its
  connection it asks for the file again in the background: a changed name is in the titles at once and
  in the logo at the next start; no answer keeps the saved one. On fleetd's own host fleetctl reads
  customize.yaml itself. No file, a broken one there, or a fleetd without the route at `connect`
  leaves KARMAX. A name too wide for the terminal is shown as plain text in place of the block letters.
- **What the agents can read.** An admin device can brief any agent, and an ordinary agent reads all
  of `~/code` and pushes as the fleet's GitHub account; a guest briefs only its lent sandboxes. Credentials kept under `~/code` are hidden from
  agents with `hide_from_agents: [secrets]`: each name (a single top-level directory of `~/code`, not a path) is covered by an empty read-only tmpfs in the
  agent containers (not in the orchestrator's). Anything else under `~/code` an agent can read, an admin
  can ask for. To give an agent a key for one task, use a secret (next section), not a file under `~/code`.

## Secrets — a key for one task

Every agent's env file holds the same fixed set of credentials, so before this a key meant for one
task ended up in the shared code directory, where every agent and every guest's task could read it.
Now the operator, the operator's sessions and the orchestrator (the full scope) give the key to fleetd,
and grant it to a task or an agent:

    fleetctl secret put openai < key.txt            # stdin (one trailing newline dropped), or --file
    fleetctl secret grant openai --task T42         # or --agent agent-02, or --project karmax [--ttl 2h]
    fleetctl secret ls                              # names, grants, last read: never a value
    fleetctl secret audit --since 24h               # every release: when, what, to whom, how
    fleetctl secret revoke openai --task T42 ; fleetctl secret rm openai

A task that a project's lead gave is refused unless you add `--yes`: the grant would open the secret to the lead.

The brief names the secret, never its value. The agent uses it without seeing it:
`fleetctl secret exec OPENAI_API_KEY=openai -- <cmd>` runs a command with the value in its environment.
That is the only way to a value: `secret get`, `--to` and `--print` are gone. An ssh key goes into an
ssh-agent the same way (`fleetctl secret exec K=<key> -- sh -c 'env -u K ssh-agent … && printenv K |
ssh-add -'`), never onto disk; `env -u K` keeps the key out of the long-lived agent's environment. A scheduled job gets its secrets in a docker `--env-file` on tmpfs (`JobSecretEnv`): one
`NAME=value` line each, verbatim, so a value with a NUL, CR or LF, that is not UTF-8, or whose line is
over 64 KiB is refused rather than mangled.

Exec-only is a guarantee of the client and an audit trail, not a sandbox: nothing stops an agent running
`fleetctl secret exec K=openai -- printenv K`. What it buys is that no value is printed, written to disk
or put in a message by fleetctl, and that every release is on record. The audit says so plainly: a
release `via exec` means the value went to the agent's fleetctl for a command's environment, and what
that command did with it fleetd cannot see.

- **At rest.** Values are sealed with AES-256-GCM, with the secret's name as associated data, in the
  ledger's `secrets` table. The key is `secrets.key` in fleetd's state dir (0600, 32 random bytes),
  created on first use. A key file that others can read is refused. If you lose the key you lose the
  secrets, so back it up apart from the ledger. A value is never logged, put in an event or an error, or
  returned by `ls`.
- **Who may read.** Only an agent whose identity fleetd has verified (the agent-identity header, not a
  name the agent sends), that is not a sandbox, whose current task is open and its own on the ledger,
  and admin work: assigned with the full scope (the full token or an admin device) by the operator's
  side (any assigner name without an @), not for a login. A task a guest ran never gets one, even if
  granted. The grant must name that
  task, that agent, or the task's project. A task's grant ends when the task closes (done, close, cancel or superseded), and
  any grant ends at its `--ttl`. A grant may be given ahead, to a task id that has not run yet: it opens only if
  the granter's side then gives that task (the operator, their sessions and the orchestrator are one side), and
  if a lead or a guest takes the id first it ends, with one line to whoever granted it. Guests (the tailnet `guest` scope) and the console cannot use the
  secret routes at all, not even `ls`.
- **Audit.** Every release of a value is a row of the ledger's `secret_releases` (`fleetctl secret
  audit`): when, the secret, the agent, its task, project and job, and `via` exec, job, or log (a read
  by an older fleetd, copied from its event log). The row is written before the value is opened; if it
  cannot be, the read is refused. Every read is also a `fleet.secret.read` event; a refusal is
  `fleet.secret.denied`. Put, grant, revoke and rm are events too. `secret ls` shows the last read. An
  agent's hooks cannot write a `fleet.*` event: fleetd refuses those kinds from its event log, so no
  agent can forge an old read (the kind is matched in any case, spaces trimmed). `rm` forgets a
  secret's readers once their first reads are alerted (its releases stay in the log), so a secret put
  again under that name has its first reads alerted afresh.
- **Alerts.** fleetd tells you (KARMAX notify) of an agent's first read of a secret, of more reads by
  one agent in `secrets.burst_window` than `secrets.burst_reads` (default 20 in 10m), and of a read in
  `secrets.quiet_hours` (once per night), all in fleet.yaml's `secrets:`. Each agent has its own window,
  so one reading at the limit hides no other's burst. A burst is one alert, again each time its count
  doubles past the last one told: it ends only once a full window has passed at or under the limit, so
  a job reading just under the limit's pace is not an alert a read. Alerts go out from a sender fleetd starts at
  boot (a pass at once, for what a restart left untold) and stops at shutdown, never on the read's
  path; an alert is marked sent only once Notify takes it, and is tried again (30s, doubling to 10m)
  until it does. When this release log first appears on a ledger, it is seeded from the
  `fleet.secret.read` events still kept, and each secret's last reader. An older fleetd let hooks
  write those events, so readers found only there are one summary alert at boot; each secret's last
  reader is taken as told. There is no grace period: another agent's first read after the upgrade is
  alerted.
- **Project grants** match the task's project as the projects core files it (`tasks.project`);
  a task under no project matches none, and a ledger with no `tasks.project` refuses `grant --project`.
- **Redaction.** Before fleetd stores or delivers any message (tell, report, brief, follow-up, the outbox),
  it replaces every stored secret's value with `[secret:<name>]`. That covers secrets granted now or
  earlier, and each long line of a multi-line key. This is one hook, `redactSecrets` in
  `fleet/internal/daemon/secrets.go`. It is a backstop, not a licence: agents are told never to print
  or send a value.

## The operator's integrations — the KARMAX gateway

KARMAX holds the operator's integrations: WhatsApp (wacli), Google mail, calendar and drive, GitHub,
Slack, Notion, Jira and more, behind its tool API (`GET /api/tools`, `POST /api/tools/{name}`) and a
token that can do everything, a shell included. Agents never get that token. fleetd holds it and calls
the tools for them, under the operator's rules:

    fleetctl karmax tools                       # what this agent may call, each read or write
    fleetctl karmax call <tool> k=v … --reason "<why>"   # k:=<json> for numbers and lists; --json-args '{}'

- **A read runs at once.** A tool is a read when fleet.yaml's `karmax.tools` says so, else when a word
  of its name after the first (words split on dots, underscores and hyphens) is a read verb (`list`, `get`,
  `read`, `search`, `view`, `show`, `find`, `recall`, `retrieve`, `monitored`, `lookup`, `query`,
  `history`, `status`, …) and none is a write verb (`send`, `set`, `delete`, `create`, `edit`, `add`,
  `update`, `sync`, …): `google.mail.search`, `notion.query_database`, `whatsapp.monitored`,
  `whatsapp_list_chats`, but not `whatsapp_set_chat_locked`. Every read is free, so KARMAX's read-only
  tools whose names do not say so are reads too (checked against their descriptions): `slack.channels`,
  `slack.user`, `google.chat.spaces`, `activity.recent`, `cost.report`, `karmax.capabilities`,
  `tools.load`, and wacli's `whatsapp_status`, `whatsapp_logs`, `whatsapp_message_receipts`,
  `whatsapp_webhook_deliveries`, `whatsapp_group_info`, `whatsapp_call_status`,
  `whatsapp_check_numbers`, `whatsapp_resolve`, `whatsapp_download_media`.
  `whatsapp_group_participants` (it adds and removes people), `whatsapp_group_invite_link` (it can
  reset the link) and `whatsapp_sync` stay writes.
- **A write waits for the orchestrator.** Everything else is a write. fleetd files it on the ledger
  (`approvals`: id, agent, task, tool, arguments, reason, state, who decided, when) and tells the
  orchestrator at once through the relay: the tool, its arguments, the reason, the first line of the
  task's brief, and how to answer. She approves low-risk writes herself; for anything destructive, or
  that sends or deletes on the operator's behalf, she asks the operator on WhatsApp first and decides
  from their answer: `fleetctl approve <id>`, `fleetctl deny <id> --reason "…"`, `fleetctl approvals`
  for what is pending. The agent's `call` blocks until then (`--timeout`, 30m by default; a request
  nobody decides expires), runs the tool once, and prints the result — or exits 1 with the refusal.
  Nobody decides on their own request, and an agent cannot decide at all (the routes are full scope).
- **A tool nobody listed is classed by its name, and may run at once.** When no entry of `karmax.tools` fits a name, fleetd looks at its
  words (split at dots, underscores and hyphens, in any case, the first one left out): a read verb such as `list`, `get` or `status` and no
  write verb it knows make it a read, which runs without an approval. That is a guess from a word, not knowledge of the tool: `crm.wipe_list`
  is a read today, because `wipe` is not a verb fleetd knows. A new integration in KARMAX is therefore open to agents as soon as it is there.
  To close it, give `karmax.tools` a bare star, which is the class of everything not listed: `'*': write` makes each such tool wait for an
  approval, `'*': deny` refuses it. Quote the star, or YAML does not read it. Listed names and longer prefixes win over it, also over a tool
  fleetd knows to only read, so list the reads you want free (`google.mail.search: read`). `'*': read` would let every unlisted write run
  unasked. Case never matters in an entry; of two that differ only in case the stricter one holds.
- **Some tools are always denied**, whatever `karmax.tools` says: `shell.exec`, `file.*`,
  `http.request`, `harness.*`, `task.*`, `scheduler.*`, `proposal.*`, `memory.ingest` and
  `memory.forget` (the orchestrator alone writes memory), anything named for credentials or secrets,
  anything fleet-related, and anything that runs code or starts an agent: `claude_code.call`,
  `codex.call`, `sandbox.start`, `subagent.spawn`, `orchestrator.send`, and every `*.exec`, `*.run` and `*.spawn`. They are left out
  of `karmax tools` and refused with nothing filed.
- **All of it off**: `karmax: {gateway: false}` in fleet.yaml, for a fleet that uses KARMAX only for memory. `karmax tools` and `karmax call` are
  refused for everybody before KARMAX is asked, nothing is filed, a write that still waits does not run, and `fleetctl mcp` does not offer them.
  Memory, `karmax ask`, notify and the quota read go on. `quota: false` ends that read (`harness.list`, once each tick) where nobody looks at the
  orchestrator's quota. `fleetd -check` says in one line what is on.
- **From an MCP client.** `fleetctl mcp` serves the same two calls as tools, `karmax_tools` and
  `karmax_call` (`tool`, `args`, `reason`, `timeout`); a write's call waits for its approval like the
  CLI's, while the session's other calls go on.
- **Who may use it** is decided by fleetd, as for memory and secrets: the full scope (the operator,
  their sessions, the orchestrator, an admin device) may; a guest on the tailnet never may, not even to
  read; an agent may only while its current task is admin work by the ledger — never by anything the
  agent sends — and it is no sandbox, and it proves which agent it is with its
  container's key (`X-Fleet-Agent`).
- **Audit.** Every call and decision is an event (`karmax.call`, `karmax.decision`) with the tool, agent,
  task, class and decision. Events carry argument names, never their values; the values are in the
  approvals ledger, which only the full scope reads.

    karmax:
      api_url: http://127.0.0.1:9091     # KARMAX's API; fleetd's env file holds KARMAX_API_TOKEN
      tools:                             # explicit classes override the name; prefix* entries allowed
        linkedin.post: deny
        github.*: write
        x.post: deny
      watched_tools: []                  # the default; full names of the tools open on an operator's task that others may watch

## Project approvals — the operator's alone

A project's gates (a merge that touches risky paths, a change to the plan or
the specs, a milestone's sign-off) are decided by the operator only, and by
whom the operator gave `approvals.decide` for them (FLEET-ACCESS.md, Approvals):

- by KARMAX's callback, when the operator answers the ask in a chat. The ask
  is in the app and the terminal at once, and follows `requests.chat_group` to
  the chat: by default when nobody decided for an hour (`requests.next_after`,
  not at night), at once with `now` or with one operator only, not at all with
  `never`, unless the fleet knows no operator's login. One that would expire
  before its turn is asked at once. With `requests.chat_to`, name the login of the operator whom KARMAX
  asks as `karmax.asks.login`: if the list does not have it, approvals go out
  as notices, as without `karmax.asks`. The callback is
  taken only on the listener `karmax.asks.callback_listen` names (`api`, the
  loopback `listen`, by default; or `relay`, or `tailnet`), with the
  approval's own one-time token, at most 10 a minute per address;
- by `fleetctl approve` / `deny` or the TUI, from a caller verified as the
  operator: an admin device on the tailnet, or the operator's own token.
  fleetd keeps only that token's hex sha256, never the token: put it in the
  env file as `<operator_token_env>_SHA256` (default
  `FLEET_OPERATOR_TOKEN_SHA256`), made with
  `printf %s "$token" | sha256sum | cut -d' ' -f1`, and keep the token itself
  where only your fleetctl reads it (`FLEET_OPERATOR_TOKEN`, or
  `~/.karmax/fleet/operator.token`, 0600; a machine that follows its
  tailnets' fleets keeps one per fleet,
  `<user config>/fleetctl/fleets/<tailnet>/operator.token`, sent to that
  fleet only, while Tailscale is on its tailnet; there
  `FLEET_OPERATOR_TOKEN` is sent only to the tailnet
  `FLEET_OPERATOR_TOKEN_TAILNET` names, and the single file is read on a
  fleet host alone). The token goes only to the device that was saved: its
  address comes from Tailscale, and another device under the same name gets
  no token until you run `fleetctl hosts add <address>` for it. A short name
  means the device that Tailscale itself calls so on this tailnet, never one
  that only calls itself so. A token given in the environment together with
  `FLEETD_URL` goes to that address as it is, and to no other: not to a saved
  host's, a link's or a redirect's. A saved host
  on this machine, by its loopback or its tailnet address, gets a token only
  over a connection whose other end is your own account's or root's, or that of
  the account you named with `fleetctl hosts add <address> --account <user>`;
  where the system does not say (Windows), it gets none. The same holds for
  fleetctl on the fleet host itself: there the owner of `fleet.yaml` may run
  fleetd as well, if nobody else can write that file or its folder (on Linux
  the owner's private group may, with only the owner in it). While no interface
  of the machine has the `listen` address, as with Tailscale down, no token is
  sent there; for a fleetd on another machine set `FLEETD_URL`. A
  host over ssh is whatever listens on its loopback port there: save one only
  on a machine whose users you trust. fleetd compares the hash in
  constant time, and refuses one that is another fleet token's. A plain
  `FLEET_OPERATOR_TOKEN` left in fleetd's env file is no longer read (fleetd
  warns at start): replace it with its hash.

The full token (the orchestrator's) decides KARMAX writes agents ask for, and
never a project gate nor a request filed with the full token itself. Who
decides is who the request proved to be, never a `by` in the body (`--by` is
ignored): an admin device's tailnet login, else `operator` for the operator's
token and the full token alike. Only the operator's token and an admin device
count as the verified operator a project gate (merge, plan, spec, milestone,
view) needs. A lead's token, an agent, the console and a guest device decide
nothing. A decision lands only while the approval has not expired.

Each project's lead runs on the desk with a token of its own, scope `lead`,
made by fleetd per project (`<state_dir>/leads/<project>.token`, 0600). The
lead's session gets `FLEET_TOKEN_FILE` with its path, never the value on a
command line, and `FLEETD_URL`. A lead token reads, runs and steers tasks,
imports and dispatches its plan, posts to threads, runs jobs and queues
merges, always as `lead-<project>`; it never decides an approval, nor reaches
secrets, the gateway, the operator's karmax notes, repo trust, model
overrides, access, view runs, the skills library routes, the desk, host
files, rotate, restore or cleanup. It names no project but its own: a run's
`--project` (and so its library's skills; never the operator's published
ones), a plan's import or dispatch, a merge, a view's file. It reaches only tasks it
gave (assigned by `lead-<project>`, and filed under no other project): never
the operator's, another project's, or fleetd's own merge reviews; its task
list, inbox and threads are its own project's. What it reads is its project's
too: diffs, events, past sessions, archives, jobs, artifacts, merges, the
watch stream, and an agent's screen only while that agent is at work on the
project; finished tasks of the project stay readable, whoever gave them. Of
the rest of the fleet it sees which agents are busy, their quota and usage,
never with what. What it may act on is narrower: it assigns
only to a free agent and only under a new task id or its own, and tells only
an agent at work on the project. An agent whose session still holds somebody
else's task keeps its screen hidden until the session is a fresh one. An id
that is not the caller's is refused in the same words as one that does not
exist (403). `maySee` and `mayAct` decide this for leads, guests and agents
(`internal/server/sight.go`). A lead's runs, and its plan's
tasks, are never admin work: their agents get no memory and no gateway, and
of secrets only what is granted to the project or the task
(`fleetctl secret grant --project`), never a grant to the agent. The lead's
session gets `FLEET_TOKEN=` and `FLEET_OPERATOR_TOKEN=` set empty, exported
again after the login shell's profile so a profile's tokens never reach it,
and fleetctl never swaps a token set in its environment (`FLEET_TOKEN`, even
empty, or `FLEET_TOKEN_FILE`) for the env file's, nor reads the operator's
token file while `FLEET_OPERATOR_TOKEN` is set, even empty.

**Residual risk.** A lead runs as the same OS user as fleetd, so a determined
lead can read fleetd's env file (and with it the full token, and the
operator's token's hash) or the ledger. The lead token stops a lead that follows the rules from
approving its own work; it does not contain one that sets out to break them.
Full isolation (future work) runs each lead as a separate OS user:

1. `sudo useradd --system --create-home --shell /bin/bash fleet-lead` and
   `sudo groupadd fleet-code; sudo usermod -aG fleet-code fleet-lead`, adding
   fleetd's user to `fleet-code` as well.
2. Keep the env file and the state dir fleetd's alone:
   `chown <fleetd-user>: <env_file> && chmod 0600 <env_file>`;
   `chmod 0700 <state_dir>`, and the same for the ledger file.
3. Hand each lead its token file:
   `install -d -o <fleetd-user> -g fleet-lead -m 0750 <state_dir>/leads` (with the state dir
   `0711` so the lead can reach it), then `chown fleet-lead: <state_dir>/leads/<project>.token`
   with `0600`, so only that lead reads it.
4. Leave fleetd's repository fleetd's: no group write on `<code>/<repo>`
   (a lead that can write it can plant hooks or `.git/config` that fleetd's
   merge pipeline runs). Give the group read only,
   `chgrp -R fleet-code <code>/<repo> && chmod -R g+rX,g-w,o-rwx <code>/<repo>`,
   and give the lead a clone of its own to work in
   (`sudo -u fleet-lead git clone <code>/<repo> ~fleet-lead/code/<repo>`),
   started there by the desk. The lead pushes its branches to the shared
   remote, and fleetd fetches them like any agent's.
5. Let fleetd start a lead as that user and nothing else, in
   `/etc/sudoers.d/fleet-lead` (with `visudo -f`):
   `<fleetd-user> ALL=(fleet-lead) NOPASSWD: /usr/bin/tmux -L <desk-socket> *`.
6. Have the desk start a lead's session through `sudo -u fleet-lead`, with
   its environment (`FLEET_TOKEN` empty, `FLEET_TOKEN_FILE`, `FLEETD_URL`) passed with
   `--preserve-env=FLEET_TOKEN,FLEET_TOKEN_FILE,FLEETD_URL`, and its Claude login under
   `~fleet-lead`.

## Merges — fleetd's own clone

Agents can write the shared code's `.git` (its refs, its config, its hooks), so
the merge pipeline never trusts it. Every merge-pipeline git runs in fleetd's
own bare clone, `<state_dir>/merges/<repo>.git`, whose config fleetd writes:

- The base is fetched from the push remote into the clone; the task's branch
  is fetched from `<code>/<repo>` as data only (no hooks, monitors or
  submodules, every object checked, `--upload-pack=git-upload-pack`). A fetch
  that fails fails the step: nothing stale is used.
- The diff, the risky paths, the rebase, the checks' worktrees and the plan
  import (`plan.yaml` at the fetched base) all read the clone.
- The push is `--force-with-lease` on the base commit fleetd checked: a base
  that moved meanwhile refuses it, and the merge goes back to ready.
- The canonical repo then gets the result by a hardened fetch from the clone:
  its `refs/remotes/<remote>/<base>` always, its local base only forward and
  only where no worktree has it checked out. fleetd never checks out there.
- The push remote's URL is read from `<code>/<repo>` once, when the clone is
  made, and kept in the clone's config: change it there
  (`git -C <state_dir>/merges/<repo>.git config remote.push.url <url>`).
- The reviewer's brief names fleetd's base and head commits and the head's
  tree, and puts fleetd's own diff in the task's inbox (`review.diff`): the
  reviewer reviews that file and checks the tree with
  `GIT_NO_REPLACE_OBJECTS=1 git rev-parse <head>^{tree}`. fleetd assigns the
  review, not the lead; no agent the ledger has on the branch (any slot) reviews
  it: a task on it, or a sync back or a checkout of it when it reported. From
  its pick, before its task is placed, only fleetd and the operator can tell
  the reviewer anything (a word held for it before is refused), and its session
  is archived and started fresh before the brief. Its model is switched first,
  and the brief waits until the screen shows it. fleetd reads the verdict
  from the reviewer's report and closes the task itself; a report without
  one is asked for it once, and the review fails 20 minutes later.

**Push remote.** `merge.push_remote` (or `merge.push_remotes.<repo>`) in
fleet.yaml is the URL every base is fetched from and pushed to: `ssh://`,
`user@host:path` or `https://`, never a path, `file://` or `ext::`, and never
the shared repo's own remotes, which agents can rewrite. Without one, merges
are refused. A URL with credentials in it is refused at load (every `ps`
shows git's argv): for an https remote, `merge.push_token_env` names the
environment variable that holds the token (`push_token_user`, default
`x-access-token`), and fleetd hands it to git in its environment only, as an
`Authorization` header for that URL.

**Leads.** `leads.user` runs each lead as an OS user of its own
(`sudo -n -u`, with a NOPASSWD sudoers rule for fleetd's user and
`Defaults use_pty`); fleetd refuses to start if that user can read its state
dir, its env file or the operator's token. Unset, a lead runs as fleetd's
user and can act as the operator: fleetd warns, `fleetctl status` carries the
warning, and a gate approved with `fleetctl approve` also takes the code
fleetd then sends to the operator's chat (`--code -`, read from stdin). With
it, everything fleetd does for a lead (its pane, finding its session, a
message to it, its skill) runs as that user, in their home. The macOS setup is
`fleet/docs/FLEET-MACOS.md`.

**Risky paths.** A merge that touches one waits for the operator. Built in
(`config.RiskyDefault`): views and `.fleet/`, plans and specs, Makefiles and
justfiles, Dockerfiles and compose files, CI configs (`.github/**` and the
like), package manifests and lock files, `.gitattributes`, `.gitmodules`,
and what steers an agent (`.claude/`, `CLAUDE.md`, `CLAUDE.local.md`, `AGENTS.md`,
`AGENTS.override.md`, `.mcp.json`, `.codex/`, `.cursor/`).
A submodule (gitlink) added, moved or removed is always risky.
`merge.risky` in fleet.yaml adds to them; `merge.risky_defaults: false` says
the list replaces them. A plan's `risky:` adds per project.

**Protect the base branch on the remote.** fleetd is the only writer the
pipeline expects: on GitHub, a branch protection rule (or ruleset) on the base
that blocks force pushes and deletion, and lets only the fleet's account push,
keeps an agent with the remote's credentials from moving it under a merge.

## Files to and from an agent

An agent's `/work` is a private volume, and fleetctl users on other machines have no Docker access, so
files travel through fleetd:

    fleetctl cp ./notes.pdf ./data agent-03            # into /work/inbox/ (a directory is copied whole)
    fleetctl cp ./logs agent-03:/work/scratch          # into another directory
    fleetctl cp agent-03:/work/wt/topic/out ./results  # out of the container, into ./results
    fleetctl run --attach ./spec.pdf --attach ./data "Build to the spec."
    fleetctl sync ./site agent-03:/work/site           # rsync; or: sync agent-03:/work/site ./site

The transport is a tar stream over HTTP (`PUT` and `GET /v1/agents/{agent}/files?path=`). fleetd pipes
it into `tar -x` or out of `tar -c` run in the container through the host's exec prefix, and never
holds an archive in memory. Rules, enforced by fleetd, by the container-side script and again by
fleetctl on whatever it unpacks:

- Inside the container only `/work` and `/tmp` (a path that leads out through a symlink is refused too).
- File modes are kept, minus setuid, setgid and sticky; owners are dropped.
- Only files, directories and symlinks. A symlink must be relative and point inside the copied tree;
  an absolute link or one that climbs out is refused (copying a tree that holds one fails, naming it),
  and no entry is written through a link the archive made. Nothing is followed on the way in or out.
- One transfer is at most `files.max_bytes` of tar (`files:` in fleet.yaml, default 2 GiB); past it the
  stream is cut with a clear error (HTTP 413). Files unpacked before that stay.

`run --attach` places the task (`attach: true` on `POST /v1/run`), copies the files into
`/work/inbox/<task>/`, and only then delivers the brief (`POST /v1/tasks/{id}/brief`), with one more
sentence naming that directory. If the copy fails the task is closed as `undelivered`. The task id must
be letters, digits, `.`, `_` and `-`.

Access: the operator's token and admin devices may copy to and from any agent. A guest device only to
and from an agent lent to it that is not at work on someone else's task (the same rule as `peek`).
Agents (relay scope) and the console may not.

`fleetctl sync` runs `rsync -a -e "fleetctl rsh"`. `fleetctl rsh <agent> <cmd…>` is a stream both ways
through `POST /v1/agents/{agent}/rsh` that runs the command in the container: the full scope, or a
guest on a lent agent, as for `cp`. It needs `rsync` in the image (the Dockerfile installs it), so it works once the new image is
deployed, and rsync on the machine that runs `sync`.

## Prompting an agent directly

The live panel, the 3D office and the console's own keyboard handover (`fleetctl console attach`) are described in [FLEET-CONSOLE.md](FLEET-CONSOLE.md).

| command | does | authority |
|---|---|---|
| `fleetctl ssh agent-05` | the live session in your terminal, from any machine with fleetctl, through fleetd (below): read-only | you, or a guest on a lent agent |
| `fleetctl ssh agent-05 --type` (`attach`) | the same with the keyboard: one typist per worker. `Ctrl-]` leaves; the session keeps running and receiving messages | you, or a guest on a lent agent |
| `fleetctl ssh agent-05 --shell` | `bash -l` in the container, in `/work` | you, or a guest on a lent agent |
| `fleetctl prompt agent-05 "…"` | types into the pane (`tmux send-keys -l`, then Enter). If it's mid-turn, Claude Code queues it as your next message. | you |
| `fleetctl peek agent-05 [-n 80]` | last lines of the pane, no attach | — |
| `fleetctl ls` | AGENT HOST ACCOUNT STATE SESSION TASK IDLE WORKTREES | — |
| `fleetctl history agent-05` / `archive ls --since 7d` | past sessions and archives | — |
| `fleetctl tell agent-05 "…"` | peer message (the relay) | peer |

### `fleetctl ssh` — terminals through fleetd

`fleetctl ssh <worker>` opens a websocket to fleetd's `GET /v1/term/{worker}`, and fleetd runs, under a
pty, the host's exec prefix with `exec -it <container>`:

| mode | in the container |
|---|---|
| watch (default) | `tmux attach -t =<pane> -f read-only,ignore-size`: keystrokes are dropped, and the window keeps its size |
| `--type` | `tmux attach -t =<pane>`: the window takes your terminal's size while you type, and goes back to 220×50 when you leave |
| `--shell` | `bash -l` in `/work` |

(`<pane>` is slot 1's tmux session `main`, or slot k's `main-k`.) It needs no fleet.yaml, ssh or docker on your machine:
it works from wherever fleetctl reaches fleetd (a fleet host, or `fleetctl connect` over the tailnet), on
macOS, Linux and Windows. The terminal goes raw, a resize is sent at the start and on every change, and
`Ctrl-]` leaves, printing `[detached from agent-05]`, in whichever encoding the terminal sends it (the
control byte, or an escape sequence once tmux or Claude Code in the session has asked for extended
keys). A watcher also leaves on `q`, `Esc` or `Ctrl-C`, which reach nothing anyway; the window's title
says which keys leave while a session is open.

In `fleetctl tui`, `s` on the Fleet tab is `--shell` in the selected agent's container and `t` is
`--type`; on the Screens tab `s` watches the selected tile's session and `t` types into it.

**Sessions tab** (admins). The TUI's third tab is [the desk](#the-desk--your-own-sessions-on-fleetds-machine)
as workspaces, cmux's way, and it takes the whole terminal:
- **Sidebar.** Every workspace is listed there: its name and session count, who needs you (`◆ web needs
  you`) or how many work, and where its sessions are (directory and git branch). The one shown is a sand
  card with its sessions under it. `⌘B` (when the terminal passes ⌘ on) or `b` hides and shows it.
- **Live sessions.** The shown workspace's sessions are live, each in its own terminal emulator inside
  fleetctl, laid out as its layout says: `tabs` (one at a time, under a bar of tabs: the focused one lit and
  read whole, the rest sharing the room, with `‹n` and `n›` when more do not fit), `columns`, `rows`,
  `grid` or `main` (the first large on the left), each split pane with a head line. `l` (or the layout name on the top line) cycles
  it, kept on fleetd; `z` zooms the focused pane.
- **Two modes.** Typing (the top line says `TYPING`) gives every key to the focused session, Ctrl-C and the
  digits too. `Ctrl-]` steps out (`NAV`), where `↑↓` walk the workspaces and the shown one's sessions (the
  view follows the cursor), and `⏎` types again.
  - In NAV: `[` `]` change session, `{` `}` change workspace, `alt+1`–`9` go to workspace N; the digits stay
    the TUI's tab keys.
  - In NAV: `n` launches a session into the shown workspace (the launch form: a directory completed from
    fleetd's machine, a command, a name), `W` makes a workspace, `r` renames (a session's label, or a
    workspace), `m` moves a session to another workspace, `K`/`J` move it (or a workspace) up and down,
    `x` ends a session (or removes a workspace) after asking.
  - With ⌘ passed on: `⌘1`–`9`, `⌘[` `⌘]`, `⌘←→↑↓` (between panes) and `⌘N` work in both modes.
  - The mouse: a click picks a workspace, a session or a pane (and types into it), and the wheel scrolls the
    session's history (the desk's tmux has the mouse on); Shift- or Option-drag selects text as the terminal
    does.
- **Pastes.** A file or folder dropped on the terminal, or copied in Finder and pasted (`⌘V`), arrives as its
  path on your machine. fleetctl sends it to fleetd (`POST /v1/desk/paste`) and types its path there instead,
  and Claude Code takes an image's path as `[Image #N]`. **`Ctrl+V`**, Claude Code's own image key, reads
  this machine's clipboard itself (osascript on a Mac, xclip or wl-clipboard on Linux): an image (a
  screenshot) or the files on it go the same way, and with neither the key reaches the session as `^V`.
  Text pastes go in as they are. On fleetd's own machine a pasted path is typed as it is.
- **Copying out.** What a program in a session copies (tmux's copy mode, OSC 52) reaches this machine's
  clipboard through the terminal.
- **Notifications.** Every desk Claude Code runs with fleetd's hooks (see the desk, below), so the TUI knows
  in Claude Code's own words what it needs ("needs your permission to use Bash", "has a question for you")
  and when a turn ends.
  - A session that asks for you, or finishes, while it is not on screen (or is on screen in a window you are
    not looking at; the terminal reports focus) gets a mark on its card, row and tab, and a line in the
    footer. It also gets a desktop notification through the terminal (OSC 777, which cmux, Ghostty and
    iTerm2 show).
  - What a session asks shows under it in the sidebar and in its pane's head, the top line counts who
    needs you, and so does the window title.
  - `u` (`⌘U` while typing) jumps to the newest news, and `!` lists the last 50 (`⏎` goes there, `c`
    clears). The desk keeps listening while another TUI tab is shown.
  - A session started before the hooks (or a command not Claude Code) is still news when its status
    changes: asking, or done working.
- **Efficiency.**
  - Each session you have looked at keeps its screen for as long as fleetctl runs. Its connection stays for
    5 minutes after it leaves the screen (the 10 most recent), so switching is instant; an older one
    reconnects when shown (tmux redraws it), showing its last screen meanwhile.
  - Each other workspace's focused session is connected before you first go there, at its pane's size.
  - The desk's state comes by one long poll (`GET /v1/desk?since&wait`), answered when something changes.
  - The terminals' bytes are deflated on the wire.
- **What it remembers.** The workspace shown, each one's focused session and the sidebar are kept per fleet in
  the user config directory (`fleetctl/fleets/<tailnet>/desk-ui.json`; on a
  fleet host, `fleetctl/desk-ui.json`).

**Files tab** (admins). The TUI's fourth tab browses fleetd's machine's files and moves them to and from
this one, over the local network when it can: [Fleetd's machine's files](#fleetds-machines-files--fleetctl-tuis-files-tab).
With ten tabs, the tenth (Access) is `0`.

- One typist per worker. A second `--type` is told who holds it (`held by …`) and exits 1; an admin may
  `--force`, which turns the holder into a watcher (it is told so, and watches on).
- Watchers are many and never resize the session. A watcher that sends nothing for 12 hours is closed.
- An admin may use any worker in any mode; a guest only the workers of the agents lent to its device.
- Every session's start and end is a `fleet.term` event (who, worker, mode, length, how it ended).
- When the session's websocket closes, fleetd ends the exec and whatever it left in the container (each
  session's processes carry `FLEET_TERM=<id>`). A container that is gone ends the session with its error.

`GET /v1/screens?workers=a,b&lines=N` is the TUI's screen previews: each worker's last lines with ANSI.
fleetd captures every asked slot of a container in **one** exec (`tmux capture-pane`, which starts nothing
in the agent's session), shares a capture among every viewer for 2 seconds (and viewers who ask at once
share the capture in flight), and runs at most two captures per host at once. A capture runs to its end
(at most 20 seconds) even when the viewer who started it has gone, so the next one finds it; a viewer
waits at most 20 seconds, and a slot not captured by then says so. The TUI waits longer than that, and a
failed capture never blanks a screen it already shows: the tile keeps it, marked `⚠ 14s old`.

`prompt` is your keyboard, so it is not a model-callable tool anywhere: KARMAX's orchestrator uses
`SendMessage` / `tell`, never `prompt`. From your phone, go through the orchestrator. If you later want
operator-authority prompts from WhatsApp, make it a fixed command KARMAX parses itself, not a tool the
model can reach for.

## The desk — your own sessions on fleetd's machine

The desk is the operator's tmux sessions on fleetd's own machine (Kali), not in any agent container: each
runs a command in a directory, Claude Code by default. You launch them from `fleetctl tui` (or
`POST /v1/desk`), attach and detach like any worker with `fleetctl ssh desk:<name>` (`--type`, `--shell`),
and after the machine restarts every session comes back in the same order, its Claude Code session
resumed. It is for admins only: guests, agents and the console are refused, and the console's screens never
show a desk session. Code: `internal/desk`; routes: `internal/server/desk.go`.

```yaml
desk:
  socket: fleet-desk     # its tmux server: tmux -L fleet-desk, never your default one
  question_alert: 5m     # a session's question open this long: one notification; 0 is never
  # enabled: false       # on by default
  # terminals: false     # a login shell through the API: absent as before, false never, true also over the local network
```

A session whose command is not plainly Claude Code is a **terminal** (a login shell of fleetd's account,
or `bash`, or `claude; bash`): only an admin device and the operator's own account on the host open,
list, watch, type into or end one, and `desk.terminals` closes them all. See
[FLEET-DESK-TERMINALS.md](FLEET-DESK-TERMINALS.md).

- **Launch.** A directory (`~` expanded, relative ones under home; it must exist), a name (from the
  directory's name when empty, made of letters, digits, `-` and `_`, and made unique with `-2`, `-3`…) and
  a command: empty or `claude` is Claude Code with a session id fleetd chooses (`--session-id <uuid>`);
  `claude --model opus` adds its arguments; `shell` is a login shell; anything else runs as given. Every
  Claude Code the desk starts or resumes runs with `--dangerously-skip-permissions` (the operator's rule:
  no permission prompts), whatever the command says. Every
  command runs in your login shell (`$SHELL -lc '<command>; exec $SHELL -l'`), so PATH and the rest are
  yours, and the session stays when the command ends. A session starts detached, 200×50, in its
  directory. A **branch** as well (the launch form's Branch, `branch` in `POST /v1/desk`) starts it in a
  worktree of that directory's repository on the branch instead: worktrunk's (`wt switch`, in your login
  shell, so your config says where), made if there is none, and the branch with it when no remote has it.
  The name is then the worktree's directory's. What wt says when it fails is the answer (a repository's
  own hooks that are new to you: approve them once with `wt config approvals add`). Its environment is fleetd's without fleetd's own (`FLEET_*`, systemd's per-service variables,
  anything named like a token or secret); the login shell adds yours.
- **Its own tmux server, outside fleetd's cgroup.** fleetd is a systemd user service, and stopping or
  restarting it kills everything in its cgroup. So the desk's tmux server is started with
  `systemd-run --user --scope --collect --unit=fleet-desk-<hex> tmux -L fleet-desk new-session …`: it lives
  in a scope of its own, and sessions made later are its children. When `systemd-run` is not there (or
  cannot reach the user manager) the server starts plainly, and fleetd says in its log that a restart of
  fleetd will end it. You can attach locally too: `tmux -L fleet-desk attach -t <name>`.
- **The record.** `desk.json` in fleetd's state directory (0600, written whole by rename): each session's
  name, directory, command, order, creation, Claude Code session id and last restore, and the machine's
  boot id (`/proc/sys/kernel/random/boot_id`).
- **Following Claude Code.** Its session id changes after `/clear` or `/resume`. On every list, and every
  30 seconds on its own, fleetd walks each pane's process tree (`/proc/<pid>/task/*/children`) for a
  claude process and reads `~/.claude/sessions/<pid>.json`, Claude Code's own file (accepted only when its
  `procStart` is the process's start time, as a pid is reused): its `sessionId` becomes the session's, and
  its `status` busy is the list's `busy`.
- **After a restart.** When fleetd starts (and every 30 seconds after), a boot id other than the recorded
  one means the machine restarted: every recorded session that is not running is made again, in order, in
  its directory, Claude Code with `claude --resume <its session> <its other arguments>` (whatever chose a
  session at the launch, `--resume`, `--continue`, `--session-id`, is replaced). A session never written to
  has no transcript to resume, so it starts afresh with the same id. One that cannot come back (its
  directory is gone) is listed with why, until you end it. A tmux server that died on the same boot counts as
  a restart: it is set to outlive its last session (`exit-empty off`), so one that is gone was not emptied by
  hand. On the same server, a session that is not running was closed by you (you exited its shell, or killed
  it): it is forgotten, never brought back. That holds for a project's lead too: the operator is told once, its
  conversation is kept, and `fleetctl project lead <id> --restart` resumes it. If the server still runs but
  its socket's file is gone, nothing is made again: the sessions show why, and `kill -USR1 <pid>` makes the socket.
- **Workspaces.** Sessions are grouped in workspaces (at least one; a desk.json from before them puts
  every session in Main), each with a name and a layout (`tabs`, `columns`, `rows`, `grid`, `main`) that
  the window shows it in. A session's workspace, its place in it and a label (the name shown; tmux's name
  stays) change with `PATCH /v1/desk/<name>`; workspaces are made, renamed, moved, given a layout and
  removed (refused while sessions are in it, unless `?end=1`) under `/v1/desk/workspaces`.
- **The server's options.** Whatever your tmux.conf says, the desk's server has the mouse on (the wheel
  scrolls a session's history), no status line, `escape-time 10` (Esc reaches Claude Code at once),
  `set-clipboard on` (a program in a session may set the clipboard of the terminal looking at it, OSC 52),
  focus events and 20000 lines of history. They are set when the server starts, and when fleetd does.
- **Nothing waits for you but a question.** Every Claude Code the desk starts, a project's lead too, gets these
  hooks from the desk's settings file (`desk-hooks-v4.json` beside `desk.json`; a lead with `leads.user` has its own
  copy in that user's `~/.claude/fleet`). Code: `internal/claudehooks`.
  - A turn that ends on a temporary API error (`server_error`, `overloaded`, `rate_limit`, `unknown`) is continued
    after 30 s, then 60, 120, 240 and 300 s. It is not if you wrote in the session meanwhile, cleared it or closed
    it. 20 quiet minutes start the count again; after 100 wakes it stops. Sign-in, billing and bad-request errors
    are left alone, and so is a usage limit that names its reset (`· resets …`): Claude Code continues by itself then,
    unless you press Esc. Esc does not stop a wake after any other of these errors; a new message, `/clear` or closing
    the session does.
  - A Bash command that would wait for your approval is denied at once, and the model is told to do it another way or
    to ask you. That is a removal Claude Code's guard is not sure of, and also what your own `ask` rules name: in the
    `bypassPermissions` and `auto` modes nobody may be there to answer. A session in the `default`, `acceptEdits` or
    `plan` permission mode still asks you.
  - The model does not open plan mode by itself; your own plan mode works as before.
  - Its questions wait for you. One still open after `desk.question_alert` is one notification, with the session's
    label and none of the question's text; questions due at the same look share one. One that could not be sent is
    tried again after 1, 5 and 30 minutes, then no more, and never when it may have arrived (a timeout).
  - The folder you open is marked trusted in `~/.claude.json`: its git root, or for a linked worktree its main
    repository, as Claude Code asks. Your home, anything above it and `/` never are: Claude Code asks you there.
- **Sessions you start by hand** get the same hooks from `fleetctl desk hooks --install`, which merges them into this
  machine's `~/.claude/settings.json` (`$CLAUDE_CONFIG_DIR` when set). It prints what it added, keeps a backup
  (`settings.json.bak-<time>`) and everything already there, and a second run changes nothing. A file it cannot parse
  is refused and left as it is. Running sessions pick the hooks up within seconds. `--uninstall` takes out what
  `--install` added and nothing else, with a backup too; it leaves the script (`fleet/desk-continue.sh`), which a
  lead's session may run. `--print` only shows them. A desk session that has them twice is woken once.
- **Claude Code's notes.**
  - Every Claude Code the desk starts or resumes also runs with `--settings desk-hooks-v4.json` (fleetd
    writes it, and `desk-hook.sh`, in its state directory). Sessions started before it keep
    `desk-hooks.json`, which is no longer written: the settings file gets a new name whenever the hooks
    change, so a running session's hooks never change under it.
  - Those hooks run `desk-hook.sh` at a notification (it needs a permission, asks something, or waits for
    you), at the end of a turn, when you send a prompt, and before each tool the session's own turn runs
    (not a subagent's). The script leaves a note for the session in `desk-notes/<name>`: tmux gives each
    session `FLEET_DESK_SESSION`, and a prompt's or a tool's note keeps nothing of either. A tool's note is
    written only when the note does not already say a turn runs.
  - The list carries each session's note (`note`: `needs` with Claude Code's words, or `done`); a prompt
    clears it.
  - Claude Code's "still waiting for your input" a minute after a turn ended is not news again.
  - Claude Code keeps its session file at busy after a turn ends while work the turn started (a
    background command or agent) runs on. A session whose note says its turn ended (a Stop, or that
    reminder) at least a second ago while its file still says busy from before then is `background`
    ("idle · background"), not `working`: a prompt, a tool of its own, or the file changing after the
    Stop makes it `working` again.
- **Pastes.** `POST /v1/desk/paste?session=S&file=F` writes a file pasted, dropped or Ctrl+V'd into a session in the TUI (the
  body, at most 512 MB; `kind=tar` a folder's tar, unpacked: directories and regular files only, each
  inside it) to `desk-paste/<day>/<random>/<F>` in fleetd's state directory, and answers its path: typed
  into Claude Code, an image's path becomes `[Image #N]`. Pastes are kept 7 days. `GET /v1/desk/file?path=P`
  is a file the other way, as a download, for those whom the terminal gate lets in ([FLEET-DESK-TERMINALS.md](FLEET-DESK-TERMINALS.md#who-gets-in)).
- **Ending.** `DELETE /v1/desk/<name>` kills the tmux session and forgets it; the rest close up the order.
- **Listing.** `GET /v1/desk?lines=N`: the workspaces and the sessions in order, running or not, attached
  clients, each session's Claude Code status (`working`, `waiting` when it asks you something, `idle`,
  `background` when its turn is over but work it started runs on),
  its title (what Claude Code calls the conversation, without the spinner), its pane's directory now and
  that directory's git branch, and with `lines` (at most 500) each screen's last lines with ANSI: one
  `tmux list-sessions` and one `capture-pane` per session. Without `lines`, `?since=<version>&wait=<s>`
  (at most 50) answers once the list is no longer that version: every window waiting shares one look at
  the desk a second, and none is taken while nobody waits. `GET /v1/desk/dirs?prefix=P` completes the launch form's directory: up to 30;
  nothing typed is home, `~/code` and the latest sessions' directories; a directory is its subdirectories;
  anything else is the directories beside it that start so, in any case; dot-directories only when what is
  typed starts with a dot.
- **Terminals.** `fleetctl ssh desk:<name>` goes through the same `GET /v1/term/{worker}` as an agent, but
  fleetd runs it here, no container: watch is `tmux -L fleet-desk attach -t =<name> -f
  read-only,ignore-size`, `--type` attaches (the window takes your terminal's size, and keeps it when you
  leave), `--shell` is your login shell in the session's directory. The processes carry `FLEET_TERM=<id>`,
  as in a container, and fleetd ends them when you leave.

Deploying it needs nothing beyond fleetd: lingering is on already (`loginctl enable-linger`, for fleetd
itself), which keeps the user manager, and so the desk's scope, up while you are logged out and starts
them at boot.

### Other sessions see the desk and write to it — `fleetctl sessions`

The orchestrator, and any session of the operator's, can know what is open on
the desk and say something to it, without a terminal:

    fleetctl sessions [--json]                       # each session: workspace, state, directory @branch, what it is working on, what it waits for
    fleetctl sessions peek <name> [--lines 40]       # its screen now, as text
    fleetctl sessions tell <name> "<text>" [--from NAME]

With several hosts saved (`fleetctl hosts`), `sessions ls`, `peek` and `tell` are over all of them, and a session is
`<host>/<session>`; `sessions new`, `attach`, `stop` and `archive` are there too. `F` in the TUI lists the hosts, and
`fleetctl desk` opens the sessions alone. A host without agents shows the Sessions tab only. See
[FLEETDESK.md](FLEETDESK.md). With one host, or on a machine with a `fleet.yaml` or `FLEETD_URL`, all is as above.

With one host saved for each tailnet, the TUI goes along when this machine's tailnet changes, as long as only a list is
on the screen; it says where it is, and no key acts until `⏎`. While a session, a form, a question or `F` is open it
stays: it says once that the host is gone, sends nothing, and goes on by itself when the first tailnet is back. Only `F`
leaves the host.

"What it is working on" is Claude Code's own summary of the conversation (the
pane's title); "needs" is the last thing its hooks said it waits for, and is
blank while it is in a turn. A session is named by its name or by a label
only one has.

`tell` sends the session's Claude Code a message over Claude Code's own
channel between sessions (`POST /v1/desk/{name}/tell`): fleetd reads the name
that Claude Code registered for the session (`~/.claude/sessions/<pid>.json`,
checked to be a plain name) and has a relay on its own machine deliver it,
the way a word to the orchestrator is delivered. It arrives beside whatever
the session is doing, headed with who sent it, and the session answers with
`fleetctl tell <from> "<text>"`: to the orchestrator that is a message like
an agent's; to another session it waits in that session's inbox. A shell, a
stopped session and one whose Claude Code has not registered yet are refused
with the reason. The routes are the full scope's, as the rest of the desk is.

The orchestrator's brief says when to use it: to know what the operator has
in hand before answering about it or starting the same work, and to ask a
session what it knows. It is told never to give a session orders, and never
to answer a session's permission prompt for the operator.

## The karmax skill's private part

`fleetctl skill install` writes, on the operator's side, a `karmax` skill: what
KARMAX is and how to reach it. The part about the operator themselves (their
machines and what each is for, their accounts, their rules) is not in fleetctl,
which is public and ships everywhere: it is a markdown file on fleetd's
machine, `karmax.skill_notes` in fleet.yaml (default
`~/.karmax/fleet/karmax-skill.md`), which fleetd gives only to the operator's
side (`GET /v1/karmax/notes`) and `skill install` appends under "The operator's
setup". Edit the file, then run `fleetctl skill install` again on each machine.

## The operator's skills — `fleetctl skills`

fleetd publishes the operator's Claude Code skills from its own machine, so
that any session on the operator's side installs them with one command:

    fleetctl skills [--json]                         # what is published, and whether it is installed here
    fleetctl skills install <name>… | --all [--dir D]   # replaces the copy here; one edited or made by hand is kept in .replaced
    fleetctl skills sync                             # update the ones fleetctl installed here
    fleetctl skills rm <name>…                       # remove ones fleetctl installed
    fleetctl run --skill <name> [--skill …] "<brief>"

```yaml
skills:
  enabled: true                  # default
  dirs: [~/.claude/skills]       # default; the first directory to have a name wins it
  except: [fleet, fleet-memory, karmax, synced]   # default: the three `skill install` writes, and Claude Code's own synced folder
```

A skill is a directory holding a `SKILL.md` that opens with front matter; its
name is the directory's. The registry (`internal/skills`) reads the
directories each time it is asked, so a skill written or edited on fleetd's
machine is published as it is, with no step in between. A link is followed to
a directory that exists; a dangling one, a folder without a `SKILL.md`, and a
skill over 64 MB are not published. Each skill has a sum over its files'
paths, modes and contents.

`install` downloads a skill as a gzipped tar of its regular files (links,
`.git`, `node_modules` and the marker are left out), unpacks it beside its
place and swaps it in whole, then writes the sum it installed to
`.fleet-skill` in it. That marker is how `sync` and `rm` know a copy is
fleetctl's: a skill in the directory that fleetctl did not install is left
alone, and replaced only with `--force`. `GET /v1/skills` and
`GET /v1/skills/{name}` are for the operator's side: the full scope, the
console and agents. A guest device and a sandbox are refused.

`run --skill` checks the names against what is published and opens the brief
with them and the command that installs them, so the agent has the skill
before it reads the task. Skills an agent installs live in its own
`~/.claude/skills` volume and outlast its sessions.

## Skills and checks by rule

fleetd can choose a task's skills itself, and hold the work to checks that are
code. A library is a directory of skills with a `rules.yaml` beside them:

```yaml
skills:
  library: [~/.karmax/fleet/library, ~/KARMAX/packaging/fleet/library]   # default: none, and no rules
```

`packaging/fleet/library` has seven general skills and `rules.example.yaml`,
with made-up repositories. Copy the example as `rules.yaml` into a directory
of your own, and list both. The files are read each time they are needed.

Rules that check nothing are loud. A file that does not parse, a second YAML
document in one, a `rules.yml` with no `rules.yaml` beside it, or a library
without a single rule is an error: the last good rules stay in force and the
operator is alerted once. With none read since fleetd started, nothing is
dispatched and no merge passes until they are. A pattern with `.*` or `.+` in
it is a warning, as it also matches a run that tests less. When no rule is
about a task or a merge, or it has no kind in a repo whose rules go by kind,
the lead is told and the merge notes "no rule applies: nothing was checked".

A rule matches on `repos` (globs of the path under the code directory),
`kinds` (`fleetctl run --kind K`, or `kind:` on a plan task) and `paths`. It
gives `skills`, up to five `core` lines and `checks`.

- **At dispatch** (a run of the operator's side or a lead, and every plan
  task) the skills are installed, and the core lines go into the brief itself.
  A rule for paths is announced with its paths, for it is not known yet what
  the task will touch. A running session lists a new skill only some 20
  seconds later, so the brief names the files to read. A skill a rule names
  comes from the library, also when the project has one of that name. A plan
  task that cannot start (a missing skill, broken rules, a kind no rule knows)
  stays ready with the reason in its note, is tried again, and its lead is
  told once.
- **A plan task that reaches no agent** (its skills do not install, its brief
  does not get through) is told to its lead once, after three runs in a row,
  with the error. fleetd goes on trying, less and less often, up to every 30
  minutes, and the task goes on by itself once a run gets through. `fleetctl
  project dispatch` runs it at once. If the lead gave the work out by another way meanwhile, `fleetctl project task
  <project> <plan-task> --by <task>` says so: the plan task takes that task as its own, and is not run again.
  A hand-out that failed before fleetd counted them is not repeated by itself: it waits for one of these two commands.
- **On the report** fleetd compares the rules with the real diff. A report
  that lacks something fails in the agent's `tell` with the reasons. After
  three times, or when it was queued while fleetd was away, it is delivered
  with a note of what it lacks: a report is never lost.
- **At the merge gate** the same checks run again before the plan's own. What
  cannot be checked (rules that do not read, a git that fails) is nobody's
  failed work: the merge stays pending with the reason, is tried again, and
  the lead is told once of each kind of trouble. A check job that ended
  without testing anything (lost, cancelled, never placed within
  `compute.queue_timeout`), or whose files could not be compared with the
  commit (`not_compared`), is queued again, three times in all; then the merge
  waits until its lead queues it again with `fleetctl merge <task> --queue`. A
  check that ran into its timeout is the change's own failure, and the message
  says that it was the timeout. A check that passed
  without a test of the commit, held back by the host for its name (as
  `.env.test.ts`), holds the merge until the test is renamed; so does one
  without more such files than fleetd names, for a test may be among them. One that passed
  on otherwise different files is noted on the merge. A corrected report on the same commit runs the gate
  again. Merges that people make on the forge
  are outside it: require `fleet-check` and the forge's own checks there.

| Check | Holds when |
|---|---|
| `tests` | a source change brings a test, or a commit has the trailer `No-Tests: <reason>`; no new skip or `.only` |
| `report` | the report has its branch and commit, a tests line and the proof |
| `job` | the jobs the report names are the task's, ended 0, and ran on exactly the files of the reported commit; it names at least one |
| `browser` | such a job left `browser-results.json` (Playwright's json report) with a test passed and none failed |

`report` alone proves nothing: it reads what the agent wrote. A rule that wants
the tests to have run has `job` too.

A job counts by what fleetd shipped, not by what git in the agent's container
says: every file is compared with the commit's own, so a change hidden by
skip-worktree, assume-unchanged or `status.showUntrackedFiles=no` shows.
Files that `compute.ship_deny` holds back by their own names are allowed and
stand in the note, unless one looks like a test or there are too many to name.

A job whose files could not be compared (`not_compared` says which and why) is
nobody's failed work. A report that names one is delivered with a note. At the
merge gate fleetd runs its command itself on the commit, three runs in all
with the agent's; when none proves the commit, the merge waits and the lead is
told once. A job that ran with secrets is not run so, for they were granted to
the agent's task and not to fleetd: the lead is told at once to have it run
once more and reported.

A job that ended 0 proves only what its command does: `true` ends 0 too. So a
rule names the commands that count for its `job` and `browser` checks:

```yaml
    checks: [job]
    commands: ["go test -race ./...", "cd web && npm test"]   # the exact text
    command_patterns: ['go test( -race)? \./\.\.\.']           # a regular expression for the whole command
```

The command is the one fleetd recorded; run below the worktree's top it begins
with `cd <dir> && `. What a pattern matches must be a single command: one with
`;`, `|`, `&`, a redirection, `$`, a bracket or `#` in it never counts by a
pattern, only as exact text. One of the rule's commands is enough; two that
must both run are two rules. The brief tells the agent which count. Without
either, any command counts and the report is delivered with the note "command
not checked". What the command runs is in the repository (a `Makefile`, a
script), so a change to that is the reviewer's to see.

The first also runs in a repository's CI, with the whole history checked out:

    go build -o fleet-check ./cmd/fleet-check          # in fleet/
    fleet-check tests --base origin/main --head HEAD   # 0 holds, 1 does not, 2 could not tell

It runs git as fleetd does, and answers 2 for a repository whose own
`.git/config` includes another file or names a program. In GitHub Actions give
`actions/checkout` `persist-credentials: false`, as some versions keep the
token in an included file.

Of skips, `.skip`, `.only`, `it['skip']`, `xit`, `@pytest.mark.skip` and
`@unittest.skip` are always red. One that can depend on the machine (Go's
`t.Skip`, `pytest.mark.skipif`, `skipTest`) is red unless a commit has a
`No-Tests: <reason>` trailer. Words in strings and comments do not count.

What the `tests` check does not see yet, and a reviewer must:

- a test file deleted with no source changed
- assertions removed from a test, or a test changed only in a comment
- source put into a directory that is named like one for tests, as `spec/`
- a change of only `.sql` or `.sh` files

It is also red for a generated file ("Code generated … DO NOT EDIT") whose name
does not say so; `No-Tests:` is the way past.

A plan without `checks` passes the gate's CI step unchecked. With
`require_checks: true` in `plan.yaml` such a merge waits, and the lead is told.

## Every session knows KARMAX — the `karmax` skill and `fleetctl karmax ask`

A Claude Code session on any machine with fleetctl is one of the operator's
sessions, and KARMAX is the colleague that knows the rest: their memory,
their accounts, the fleet, what their other sessions are doing, and how to
reach them. Two things make that true everywhere fleetctl is installed.

`fleetctl skill install` (which the tailnet installer runs, and an upgrade
runs again) writes a third skill beside `fleet` and `fleet-memory`:
`~/.claude/skills/karmax/SKILL.md`. It says what KARMAX is, when to turn to
it, and the commands that reach it from where the session runs: `karmax ask`,
`memory recall`, `karmax tools` and `call`, `sessions`, `skills`, `run`. Like
the memory skill it is for the operator's side: a guest's install does not
write it, and removes one fleetctl wrote earlier.

    fleetctl karmax ask "<question or request>" [--from NAME] [--timeout 10m] [--json]

puts the question to the orchestrator and prints its answer
(`POST /v1/karmax/ask`, the full scope and the console). fleetd relays it as
a question from the session's name, headed with how to answer; the
orchestrator answers with `fleetctl tell <that name>`, and the first thing it
files for the asker after the question is the answer. A session that has
never run a task has no inbox, so asking gives it one (`askers` in the
ledger). When the orchestrator is in a turn the question is held and
delivered when it can be. With no answer inside the timeout the command says
so on stderr and exits 4, as a wait that timed out does; the answer is then
in `fleetctl inbox --as <name>` when it comes. An agent does not ask this
way: it asks whoever gave it its task (`fleetctl ask`).

All of it travels over the tailnet to fleetd, which is the one thing a
device needs to reach: KARMAX's own API is never exposed to a device.

## Fleetd's machine's files — `fleetctl tui`'s Files tab

The Files tab (admins only) browses the files of fleetd's own machine (Kali), and moves them between it and
the machine fleetctl runs on. Guests, agents and the console are refused; an admin device can already run
anything there through the desk, so it gives no more than that. Code: `internal/hostfiles`; routes:
`internal/server/files.go`; the tab: `internal/tui/tab_files.go` and `files_*.go`.

```yaml
host_files:
  lan_listen: ":7877"   # the bulk routes on the local network, over TLS; "off" for none
  # enabled: false      # on by default
```

- **Browsing.** `GET /v1/files?path=P` lists a folder (`~` is fleetd's user's home; a file's path is its
  folder, the file in focus), its links with what they point at, at most 20 000 entries, gzipped when big.
  The tab lists a folder from its cache at once and asks again behind it. It lists the folder under the
  cursor before you open it, and previews the file under it once the cursor rests:
  - code in its colours;
  - markdown as a page;
  - other bytes as hex;
  - a picture.

  Dot-files are hidden until `.`; `s` sorts by name (file2 before file10), time or size; `/` filters;
  `g` goes to a path; `~` is home; `y` copies a path.
- **The viewer.** `⏎` on a file opens it full screen. Text is read up to 4 MB, with line numbers, wrap
  (`w`) and find (`/`, `n`, `N`); markdown is shown as a page (`m` shows its text). `[` `]` (`←` `→` for
  pictures) step through the folder's files.
- **Pictures.** `GET /v1/files/preview?path=P&w=W&h=H` is a picture of an image (PNG, JPEG, GIF, WebP,
  BMP, TIFF, turned the way the camera says), a video's frame (ffmpeg) or a PDF's first page (pdftoppm,
  when installed), made at the size it is shown: a 12 MB photo crosses a slow link as a few dozen KB. A
  terminal that speaks kitty's graphics protocol (kitty, Ghostty, cmux) gets the picture itself, sent once
  and placed with Unicode placeholders, so it moves and clears with the frame; any other gets it in
  coloured half blocks. `FLEET_IMAGES=kitty|blocks|off` chooses.
- **Transfers.** `d` downloads to `~/Downloads` (`D` changes where), `o` fetches a file and opens it with
  this machine's own app, `u` or a file dropped on the window uploads into the folder shown, and Ctrl+V
  uploads the clipboard's files or image. `L` shows this machine's files beside fleetd's (`tab` moves
  between them, `c` copies across). Transfers run two at a time; `T` lists them, with `x` to stop one.
  - A file goes on from where a broken link left it, either way: `GET /v1/files/read` takes `Range`, and
    `PUT /v1/files/put?dir&name&id&offset&size` takes an upload in parts (`GET ?id=` is how much fleetd
    holds).
  - A folder moves as one tar (`GET /v1/files/tar`, `PUT /v1/files/untar`), gzipped on the tailnet,
    unpacked beside its place first so a broken one leaves nothing half there.
  - Nothing is written over: a name that is taken becomes "name 2".
- **The local network.** When the client is on fleetd's local network, the bytes go there directly, not
  over the tailnet:
  - `GET /v1/files/lan` (on the tailnet) answers fleetd's LAN addresses (not the tailnet's, not
    containers' bridges), the SHA-256 of the certificate it made at start, and a 12-hour token.
  - The client tries every address at once, for under a second, and keeps the first that shows that
    certificate and takes that token.
  - The LAN listener serves only the routes that move bytes (read, preview, tar, put, untar), to the
    token's holder. The local network sees neither the files nor the token.
  - If the link breaks there (the laptop left home), the transfer goes back to the tailnet at once and
    resumes. The LAN is looked for again two minutes later.
  - The tab's head says which route is in use. On fleetd's own machine there is no route to choose.
- **Changes.** `POST /v1/files/op`: `n` makes a folder, `r` renames, `x` moves to fleetd's trash
  (`trash/<day>/` in its state directory, emptied after a week), `X` deletes for good. The root, home, any
  folder above home and fleetd's state are refused. On this machine's side, `x` uses its own trash (a Mac's
  `~/.Trash`, or the freedesktop one).

## The AWS account — `fleetctl tui`'s AWS tab

The AWS tab (admins only) shows one AWS account at a glance: who fleetd reads it as, the month so far,
the forecast to the month's end against last month, the last 14 days' spend and the services it went on,
a count per service, and every resource in a table to filter (`/` text, `s` service, `r` read again past
the cache, `e` what could not be read). fleetd reads it with the AWS CLI v2 (`GET /v1/aws`); code:
`internal/awsdash`, route: `internal/server/aws.go`.

```yaml
aws:
  keys_csv: ~/code/secrets/aws/reader_accessKeys.csv  # the CSV the IAM console downloads for an access key
  # regions: [all]   # the default: every region the account has enabled; or a list, e.g. [ap-south-1, us-east-1]
  # every: 5m                          # resources are read again this old (at least 1m)
  # cost_every: 6h                     # Cost Explorer, which charges per call (at least 1h)
  # cli: ~/.local/bin/aws              # default: the PATH's aws, else ~/.local/bin/aws
```

- **Keys.** fleetd reads the CSV at each read and hands the key to the `aws` process in its environment
  alone, with none of fleetd's own `AWS_*` settings and no config or credentials file; no log, error or
  report carries it (a key ID in an AWS error is blanked). Read-only keys are enough: `ReadOnlyAccess`
  (or `ViewOnlyAccess` plus `ce:Get*`).
- **What it reads.** `sts get-caller-identity`; in each region EC2 instances, Lambda functions (never
  their environment), RDS instances, ECS clusters (with services and running tasks), EKS clusters,
  DynamoDB tables, load balancers, API Gateway (HTTP and REST), ECR repositories, Cognito user pools, SQS
  queues and SNS topics; once, S3 buckets (with their regions) and CloudFront distributions. Eight calls
  at a time, 30 s each; a part that fails (a service in a region: `AccessDenied`, a timeout) is listed and
  the rest shown. Keys that do not work stop the read at the first call.
- **Cost.** Cost Explorer (us-east-1): every day since the first of last month by record type, this month
  by service, and the forecast. Amounts are what was used: credits and refunds are left out and shown
  apart, or an account on credits would show $0. Each call is charged $0.01, so a cost read (three calls)
  happens every `cost_every` (6h: about $0.12 a day), and `r` reads it again only once it is an hour old.
  A new account has no forecast yet; that is not an error.
- **Sharing and cache.** The read is fleetd's, cached and shared: callers at once share one read, and a
  caller who leaves does not end it. What is old is answered at once from the cache and read again behind
  the answer, so the tab never waits on a read of every region; only a first read with nothing cached, and
  `r`, wait. The cache is kept in `<state_dir>/aws-cache.json` (0600; what the tab shows, no keys), so a
  restart starts with the last read and does not pay for the cost again. The tab reads when shown, then
  every 5 minutes while shown.

## Heavy jobs — not in an agent's container

An agent's container has a CPU or two and a few GB, shared by its slots: it writes code and runs small
tests and builds. Anything heavier runs elsewhere (the `fleet-agent` skill and the agent's brief say how):

1. `kbuild <cmd>`: on the build host (`fleet.yaml` `build:`), in the fleet image, in the same directory under
   the shared code.
2. `ssh ${DOCKER_HOST#ssh://}`: a shell in the build host's own account (the build key), for jobs that
   outlive a turn or need files outside the shared code; it cannot read the shared code, so the agent copies
   work to `jobs/<task>/`, runs it detached under `nice`, fetches results and deletes the directory.
   **One heavy job at a time on the build host, fleet-wide**: a heavy job (render or encode, data processing,
   training, a long benchmark) goes this way, never through `kbuild`, and starts under `flock -o ~/heavy.lock` in
   that account, so it queues behind the one running; its steps run one after another. (2026-11-01: seven 4K
   renders at once filled the host's 16 GB and its swap and stalled every agent.) Many heavy jobs at once go to EC2.
3. A temporary EC2 instance, which the agent asks its assigner for (`fleetctl ask`). On the fleet host,
   `fleet/scripts/fleet-ec2` (installed as `fleet-ec2`) does it with `aws.keys_csv`'s keys:
   `fleet-ec2 up <task> [--type c7i.4xlarge] [--hours 4] [--disk 100] [--region R]` makes a key pair whose
   private key goes straight into fleetd's secret store as `ec2-<task>`, granted to the task; a security
   group open to this network's public address on 22 only; and Ubuntu 24.04 (arm64 for a Graviton type)
   with `shutdown -h +<hours>` in its user data and shutdown behavior `terminate`, so it ends whatever
   else happens. It prints the `fleetctl answer` to send. `fleet-ec2 down <task>` terminates it and deletes
   the key pair, the group and the secret; `fleet-ec2 ls` lists what is not gone yet. Everything is tagged
   `fleet-task=<task>`.

## Hosts

The operator's panel on PC2 (virtual display, kiosk, RustDesk) and how to install, undo and troubleshoot it: [FLEET-CONSOLE.md](FLEET-CONSOLE.md).

**Kali (orchestrator + 3 agents).** Docker from Kali's repos (`docker.io`, `docker-compose`),
`nfs-kernel-server` exporting `~/code` to PC2's IP only (`rw,sync,no_subtree_check`, NFSv4), firewall
allowing NFS and fleetd's relay port from PC2 only. NFSv4 delegations are off (`fs.leases-enable = 0`
in `/etc/sysctl.d/90-fleet-nfs.conf`): the code is used on Kali too, and with them an open on Kali of a
file PC2 holds one on waits for PC2 to hand it back — 45 s a file when PC2 is cut off or powered down
(seen after a partition: every review stalled 45 s). Kali is rolling — `apt-mark hold` docker and nfs,
and don't `full-upgrade` with agents mid-task.

**PC2 (5 agents).** Don't build a custom distro: a hand-rolled ISO is one more thing to maintain.
Install **Debian 13 netinst** with only "SSH server" + "standard system utilities" (~250 MB idle,
same base as the containers). `host-bootstrap.sh`: Docker CE, `nfs-common`, a `fleet` user in the
`docker` group with key-only SSH (docker group ≈ root), `$HOME/code` via fstab
`_netdev,x-systemd.automount`, suspend masked, `unattended-upgrades` for security only, compose up at
boot. Flatcar is the immutable alternative if you want an appliance.

**Sizing.** ~3–4 GB RAM and 2 cores per agent (the CLI is ~0.5 GB; builds and tests are the rest).
The 3/5 split is a starting point — change `fleet.yaml`, nothing else.

`gc.auto=0` in the image's gitconfig; `git gc` runs from a Kali cron, so eight agents never gc one
`.git` at once.

**A host with its own copies of the code** (`link: ssh`, `code: mirror`; [FLEET-REMOTE-HOSTS.md](FLEET-REMOTE-HOSTS.md))
is trusted less than fleetd's own machine:

- **Repos:** only a repo directly in the code directory goes there; a task on a nested name (`team/app`)
  is refused, naming the flat repo when one exists. `sync.repos`, when set, is an allow-list for every
  mirror host: a run, follow-up, plan task, sync round or restart never sends a repo it does not list, and
  the refusal names `sync.repos`. Unset, every repo a task names goes. A task without a repo is not affected.
- **Branches:** by default origin's branches go (the agent sees them as `origin/<branch>` after a plain
  `git fetch`, and its own local branches stay as they are), and a local branch of the shared clone that
  is on no remote does not. `sync.branches` (patterns: `release-*`, `team/**`) limits which go and lets a
  local one go. The repo's base and the branches open tasks start from (`fleetctl run --branch B`) always
  go; a named base whose local branch diverged from origin's goes beside it as `base/<branch>`, and the
  brief says so. Agents' `fleet/<agent>/…` branches never go to another host.
- **Memory and tools:** `hosts.<name>.karmax: false` keeps the operator's memory and KARMAX's tools from
  every agent on that host, whoever gave its task (the operator, the orchestrator or a guest): fleetd
  refuses them `memory recall`, `memory suggest`, `karmax tools` and `karmax call` (403), memory's notes
  do not go beside their briefs, and their brief leaves those parts out. The operator, desk sessions, other
  devices and the orchestrator keep them. An agent moved to another host has that host's rule.

## Sandbox agents — lent to guests

`sandbox: true` on an agent in `fleet.yaml` makes it one the operator can lend to a guest device
(`fleetctl access lend`). Defaults: `slots: 1`, `memory: 1536m`. The point is that nothing of the
operator's is in its container, so `fleetctl render` gives it, compared with an ordinary agent:

- its own `<agent>-code` volume at `/work/code` (`FLEET_CODE`), not the code directory, and none of
  `fleet-peers`, `fleet-socks` or the hidden-path tmpfs;
- its own PID namespace (`init: true`), not the anchor's;
- no `DOCKER_HOST`, build key, GitHub tokens, git identity, SSH aliases or KARMAX address;
- one fleet credential: `FLEET_SANDBOX_KEY`, HMAC-SHA256 of its name under the full token, which fleetd
  takes as scope `sandbox` (whoami, its own task, and tell or ask its task's assigner) and as its
  telemetry token. No relay token and no agent key;
- the `fleet-sandbox` network: a bridge on `sandbox.subnet` (default `172.30.250.0/24`), no traffic
  between its containers. The subnet must be one the host routes to the bridge: a tailnet subnet
  route over it (check `ip route get <an address in it>`) sends the sandboxes' replies into the
  tailnet, and the hourly probe then finds fleetd does not answer and disables them.

Its brief and the fleet-agent skill tell it what it is: code comes in with `fleetctl sync` into
`/work/code`, and results go back the same way. Picks pass a sandbox over unless the run is a guest's
it is lent to; an admin may still name it with `--agent`. A sandbox agent's question on a guest's task is
told to the guest again after `question_escalate`, never to the orchestrator.

### The network rules — install once per host, with sudo

`fleetctl render` writes, for each host that runs a sandbox, `sandbox-net.<host>.sh` and
`fleet-sandbox-net.<host>.service` beside its compose file. The rules let the subnet reach fleetd's
relay and telemetry ports (on fleetd's host, the host itself; elsewhere, the address `fleetd_url`
names), drop everything else to the host, and drop forwarded traffic to 10/8, 172.16/12, 192.168/16,
100.64/10 and 169.254/16; the internet is allowed. They live in chains of their own
(`FLEET-SANDBOX-IN`, `FLEET-SANDBOX-FWD`, from `INPUT` and `DOCKER-USER`), flushed and added again on
each run. On each such host, as root:

    install -m 0755 sandbox-net.<host>.sh /usr/local/sbin/fleet-sandbox-net.sh
    install -m 0644 fleet-sandbox-net.<host>.service /etc/systemd/system/fleet-sandbox-net.service
    systemctl daemon-reload && systemctl enable --now fleet-sandbox-net

Install them again after a render that changes `fleetd_url`, `otlp_url` or the subnet. The unit runs after
Docker and again whenever Docker restarts. fleetd needs no root to check them: each hour it runs a probe
inside every sandbox (ssh on the host and on fleetd's address must not answer within 3 s; fleetd's
`/healthz` must). A sandbox that fails is disabled (`sandbox network unguarded`) and you are told once; it
comes back by itself when the probe passes. A probe that could not run, its container
or host being down, changes nothing and is made again after 5 minutes; after an hour without a verdict you are
told once. The image makes `/work/code` the agent's, so rebuild it
(`fleetctl image build`) before the first sandbox starts.

## Packaging — `packaging/fleet/` (assets only)

`Dockerfile` (debian:trixie-slim, tini, tmux, git, gh, jq, ripgrep, Go, Node 22, Bun, Python, pinned
Claude Code, the `karmax` and `fleetctl` CLIs, your UID/GID), `agent-run`, `home/settings.json`,
`home/CLAUDE.md.tmpl`, `compose.yaml` (anchor + `karmax-brain` + agents, parameterised per host),
`fleet.yaml.example`, `host-bootstrap.sh`, `spike.sh`.

## Phases

Each lands on its own and is verified before the next.

**0 — Spike (Kali, half a day).** `spike.sh`:
- S1: two containers in one anchor namespace, **on two subscriptions**; a session in one messages an
  interactive tmux session in the other, which writes a file. A control container outside the
  namespace must fail.
- S2: a `-p` stream-json session gets messaged while idle — does it start a turn on its own, and what
  does that look like on stdout? (Shapes the background-turn change.)
- S3: `tmux send-keys` into a live session runs as a prompt (`fleetctl prompt`).
- S4: a session started with a bad token: the `StopFailure` hook fires; print its payload.
- S5: closing a stream-json session's stdin through `docker exec -i` ends the process inside.
- S6: the ledger taps — inside a container on a `setup-token` subscription, the status line carries
  `rate_limits` (5 h / 7 d used %, `resets_at`), and the hooks write the event log.
- Plus, by hand: PC2 over NFS — `git worktree add --lock`, and a `go build` timed on `/work` vs `~/code`.
- *Decides:* the socket dir path, the version to pin, the `StopFailure` fields fleetd reads, the
  background-turn wire shape, whether quota is proactive (status line) or only reactive (`StopFailure`).

**1 — Hosts.** Kali prep, PC2 install + `host-bootstrap.sh`, `docker context create pc2
--docker host=ssh://fleet@pc2`. *Verify:* `docker --context pc2 ps`; a file touched on PC2 in `~/code`
shows on Kali with your UID.

**2 — Agents by hand.** Image, compose, `agent-run`, settings, `CLAUDE.md`, the status-line and hook
scripts, OTel env. *Verify:* `docker exec -it … tmux attach` works; two agents on one host message each
other; kill a container and it comes back on the same session; `status.json` shows the account's
windows and `events.jsonl` grows; OTel lines arrive at a throwaway `nc -l` listener.

**3 — KARMAX harness changes.** The table above, with tests. *Verify:* the orchestrator runs in
`karmax-brain`; `/list-agents` from an agent shows `karmax`; an agent messages it while idle →
`harness.turn.background` on the bus, and the next `karmax ask` gets *its own* answer; idle an hour →
still live.

**4 — fleetd / fleetctl.** Reconcile, archive, restore, attach/prompt/peek/ls, relay, the ledger
(ingest, OTLP receiver, retention), the webhook push and the dashboard writer. *Verify:* `fleetctl ls`
matches what each pane shows; usage per agent agrees with the transcripts to within rounding; push one
agent past 80 % and see `low` in the roster; kill a
pane → resumed; `fleetctl done` → archived and fresh; restore it; leave a dirty worktree and confirm
archive keeps it; a relayed message Kali→PC2 and its reply; a bad token → `disabled` + one alert.

**5 — Orchestrator wiring.** The persona paragraph. *Verify:* ask KARMAX on WhatsApp to fix
something in a repo; watch it pick an idle agent, message it, get the report, close the task;
`fleetctl ls` shows the agent back on standby with the old session archived.

## Risks

- **The anchor-namespace trick is undocumented.** If a Claude Code release changes discovery, the
  fallback is one container per host holding all its agents (a tmux window each, own token per window
  via env). fleetd doesn't change: a target is an exec prefix plus a pane name.
- **`agents --json` and the registry are young interfaces.** Pin the version; a contract test runs
  `agents --json` against the image on every rebuild.
- **Shared namespace, shared blast radius.** Agents on a host see and can signal each other's processes.
  Acceptable on a home LAN; the fallback has the same property.
- **Quota is per agent.** One agent can't starve another, but a big task can outlast its agent's
  5-hour window. It cools and resumes in place. If it can't wait, the orchestrator starts it on another
  agent from the branch the first one committed so far. The transcript doesn't move with it: two agents
  believing they did the same work is worse than a handover note.
- **Nine long-lived tokens.** Only in `~/.karmax/.env` and 0600 per-agent env files. `setup-token`
  tokens can only make model requests, which caps what a leaked one can do.
- **Cross-PC is the weak link.** It is a relay because Claude Code offers nothing native between
  different accounts on different machines. If Kali can hold all eight agents, there is no relay at all.
