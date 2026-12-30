# Fleet console — the operator's guide

The fleet console is a live panel on PC2, the host that runs the agents. It shows every agent at once,
lets you take the keyboard of any agent's Claude Code session, and shows the same fleet as a 3D office.
Everything it shows or does is also available over HTTP and `fleetctl`.

This guide describes what is built. The design is `superpowers/specs/2026-10-11-fleet-console-design.md`; the
fleet itself is `AGENT-FLEET.md`.

- [What it shows, and where the data comes from](#what-it-shows-and-where-the-data-comes-from)
- [Getting in](#getting-in)
- [Keys](#keys)
- [The CLI and HTTP doors](#the-cli-and-http-doors)
- [Install, upgrade, undo on PC2](#install-upgrade-undo-on-pc2)
- [Troubleshooting](#troubleshooting)
- [Working with the fleet as a lead](#working-with-the-fleet-as-a-lead)

## What it shows, and where the data comes from

**Overview** (1920×1080, scaled to fit the window):

- **Header:** console name, host vitals (uptime, load, memory), the clock, the connection state, and the
  browser's WebGL renderer string, so a software fallback is visible.
- **Left — roster:** one card per agent: phase, alerts, idle time, model, context / 5 h / 7 d bars, CPU and
  memory, its last task, and for a working agent the tool it is running and for how long. An agent with
  several slots (docs/AGENT-FLEET.md, "Slots") is one card too: on its left the agent's name, its host, the
  account's 5 h / 7 d (the freshest slot's reading) and the container's CPU and memory, which its slots
  share; on its right a line per slot — `S1`, `S2` … with that slot's phase, what it is doing (its tool,
  else its task, else how long it has been idle) and its context. Clicking a line selects that slot. Two
  lines a card keep 12 agents of 2 slots (24 workers) on one 1920×1080 screen without scrolling.
- **Centre:** the selected agent's — or slot's — real terminal (its own tmux session, `main` or
  `main-k`), scaled to fit.
- **Right:** the orchestrator's quota, the open tasks, today's totals, and the event stream.
- **Bottom:** a 24 h activity track per agent, its slots' events added together.

**Focus** hides the side columns and gives the terminal the full width. **Office** is the 3D view, with
a desk per slot.

A down container, a cooling account and a disabled one are each one banner per agent, named for it: its
slots share the container and the subscription. A stuck slot is its own banner.

Phases on screen:

| phase or alert | look |
|---|---|
| `working` | amber |
| `waiting` | cyan pulse, "task open, idle" |
| `standby` | dim |
| `cooling` | frost blue, with the reset time |
| `disabled` | grey, with a lock |
| `down` | red |
| `stuck` (alert) | red banner naming it |

### Live and recorded: two clocks

fleetd reconciles every 30 s and is the system of record. A 30 s clock cannot drive a live panel, so the
console observes the agents on its own host directly. When the two disagree, live wins for display.

| live, from the console (seconds) | recorded, from fleetd (30 s) |
|---|---|
| terminal bytes | phase and alerts |
| hook events as they are written (current tool, prompts, stops) | tasks: open, closed, outcome, assigner |
| the status line (model, context %, 5 h / 7 d) | sessions, cost, usage, quota history |
| container CPU, memory, network | archives |
| host load, memory, uptime; git | the orchestrator's quota |

An agent on a different host from the console has recorded data only. Its card says "on <host>", and
its quota bars are fleetd's, dated when fleetd last knew them. The header counts every agent whose
session runs (standby, working, waiting, cooling), on any host. With nine or more agents the cards drop
their meta line (what the agent is doing moves beside its name), so twelve fit at 1080p.

### Staleness: nothing shows an old value as live

Every source in the snapshot carries `ok`, the time it last succeeded (`at`), and an `error`. The sources and
how often each is refreshed:

| source | what | cadence |
|---|---|---|
| `terminals` | each agent's tmux, read-only | streamed |
| `events` | each agent's hook events, tailed | streamed |
| `statusline` | each agent's `status.json` | 5 s |
| `docker` | container stats | streamed (~1 s) |
| `host` | `/proc` | 2 s |
| `git` | the watched repos | 10 s |
| `fleetd` | status, tasks, events, activity, usage, quota | 5 s |

A source is **stale** when it failed, never answered, or last succeeded at least twice its cadence ago. A
stale source's values are replaced by their age ("6 m ago"), or "no data" / "no record" when it never
answered. The agent card shows how old fleetd's record is instead of the phase when fleetd is stale. The event
stream is one list: the console matches a live event with fleetd's later copy and keeps one.

## Getting in

The console listens on `127.0.0.1` only (any other address in its config is refused) and every request needs
the client token.

**RustDesk to PC2's kiosk (the normal way).** PC2 runs Chrome in kiosk mode on a virtual 1920×1080 display,
and RustDesk shares that display. Connect with RustDesk, using the unattended password you set (below). The
kiosk logs itself in; you do nothing.

**SSH tunnel and `/login` (no RustDesk).** Forward the console's port and log in once with the client token;
the console sets a cookie and redirects, so the token does not stay in the address bar:

```
ssh -L 7880:127.0.0.1:7880 pc2
# on your machine, open:  http://127.0.0.1:7880/login?k=<client token>
```

The token is the file `client.token` in the console's directory on PC2 (mode 0600). Fetch it without printing
it into a log, for example `ssh pc2 cat <dir>/client.token | pbcopy`. For scripts, send it as
`Authorization: Bearer <token>` instead.

**Setting RustDesk's password** is the one step the install script never does. On PC2, once:
`sudo rustdesk --password <a password you choose>`.

## Keys

Outside control:

| key | does |
|---|---|
| `1`–`9` | select that agent (counting slots: with two slots each, `3` is agent-02's slot 1) |
| `F`, or click the terminal | Focus: the terminal fills the width |
| `Enter` | take control of the selected agent (always in Focus) |
| `P` | prompt bar: type into the selected agent's session as you; `Enter` sends, `Esc` closes |
| `M` | the same, to the orchestrator (a brief) |
| hold `R` for 1 s | rotate the selected agent (below) |
| `O` | switch to the 3D office, and back |
| `Esc` | close the prompt bar; else release control; else leave Focus |

**Control.** `Enter` opens a control connection and the frame turns amber with **YOU HAVE THE KEYBOARD**. From
then on every key goes to the agent — `1`, `R`, `O`, `Esc` included — except **`Ctrl+]`**, which gives the
keyboard back. (The agents' tmux also binds `Ctrl+]` to detach, and has no prefix and no other binding, so a
held keyboard can never run a tmux command.) There is one controller per agent: a second request is refused
with the holder's name, and closing the connection, or reloading the browser, releases it.

**Every key has a button.** Over a remote desktop, `Ctrl+]` or `Esc` may be taken by your own machine and never
reach the page. While you hold the keyboard, TAKE CONTROL becomes **GIVE BACK**. In Focus, **◂ OVERVIEW** leaves
it, giving the keyboard back first. In the office, the desk's **TAKE CONTROL**, **GIVE BACK** and **LEAVE**
buttons do the same. **OFFICE ▸** / **◂ MISSION CONTROL**, bottom right, is the `O` key.

**Prompt** types into the session as the operator through fleetd. It is instant and costs nothing; there is no
relay hop.

**Rotate** archives the agent's session and starts a fresh one. Pressing `R` first asks fleetd what it would
do and shows the answer — "closes task `<id>` as rotated; takes effect at the next idle tick", or "no open
task" — while a ring fills. Keep holding for a second to confirm; releasing early drops it. The same preview
is `fleetctl rotate <agent> --dry-run`.

**Office.** Drag to orbit; the camera also drifts slowly. Click a desk to fly in (about 1.2 s); the agent's
real terminal fades in over its laptop screen. `Enter` takes control (same rules as above), `Ctrl+]` gives it
back, `Esc` or a click on empty floor flies out. Each desk shows the agent's name, task and 5 h ring; its look
follows the phase table; a light runs along the floor from desk to desk for each message between agents (and
to the orchestrator's desk for the operator). The corner shows the measured frame rate; below 40 fps, bloom
turns itself off until the page is reloaded.

## The CLI and HTTP doors

One capability is one function on the server; its HTTP route is a thin adapter, and its `fleetctl` command a
thin client of that route. The panel uses only these public routes.

### The console (on PC2, loopback only)

| HTTP | fleetctl | what |
|---|---|---|
| `GET /login?k=` | — | sets the session cookie, redirects to `/` |
| `GET /healthz` | `fleetctl console health [--json]` | every source and its age (no token needed) |
| `GET /v1/snapshot` | `fleetctl console snapshot [--json]` | agents, tools, load, every source with its age |
| `GET /v1/watch` (WebSocket) | `fleetctl console watch [--json]` | the snapshot, then RFC 6902 patches, one JSON object per line |
| `GET /v1/term/{agent}` (WebSocket) | `fleetctl console term <agent>` | the agent's terminal bytes, raw |
| `GET /v1/term/{agent}?control=1` (WebSocket) | `fleetctl console attach <agent>` | the held keyboard: one controller, `Ctrl+]` to give it back |
| `POST /v1/prompt` | full, console | proxied to fleetd's prompt |
| `POST /v1/rotate` | full, console | proxied to fleetd's rotate |

`fleetctl console …` reaches the loopback listener over SSH: it reads the client token from the console's
directory on its host and dials through `ssh <host> -W`, so nothing is opened on the LAN. The host and
directory come from the `console:` section of `fleet.yaml`. To reach a console you have tunnelled yourself, set
`FLEET_CONSOLE_URL` and `FLEET_CONSOLE_TOKEN`. `fleetctl attach` goes through the console when the agent's host
runs one, so the one-controller rule binds it too; otherwise it falls back to `docker exec -it`.

### fleetd (the system of record)

Three token scopes: `full` (you and the orchestrator), `relay` (agents), and `console` (the console, speaking as
the operator: every read, plus `prompt` and `rotate`). A 403 names what the token may do. `fleetctl whoami`
says which scope you hold; `GET /healthz` returns only the version and uptime and needs no token.

A sandbox agent holds no relay token: its one credential is its sandbox key (`FLEET_SANDBOX_KEY`), scope
`sandbox`. With it the agent may ask who it is, read and wait on its own task, and tell or ask the one who gave
it that task; a tell to anyone else, and every other route, is 403.

The table is the API index, `GET /v1` — what `fleetctl api` prints. A test
(`TestGuideRoutesMatchIndex` in `fleet/internal/server`) fails when this table and the index differ, so it is
the index written out, not a separate list. To refresh it after a route changes: run
`FLEET_PRINT_ROUTES=1 go test ./internal/server -run TestGuideRoutes -v` in `fleet/` and update the rows.

<!-- routes:begin -->
| route | scopes | fleetctl | what |
|---|---|---|---|
| `GET /v1` | full, relay, console, guest | `fleetctl api` | the index of every route and the scopes that may call it |
| `GET /v1/whoami` | full, relay, console, guest, group, sandbox | `fleetctl whoami` | which scope and name this token has (on the tailnet: your login, device and, for a guest, its lent agents) |
| `GET /v1/x` | full, guest, group | the TUI | the extensions of this fleetd that you may use, each with the APIs you have ([FLEET-EXTENSIONS.md](FLEET-EXTENSIONS.md)); none for a guest |
| `GET /v1/status` | full, relay, console, guest, group | `fleetctl status`, `ls` | one row per agent (phase, task, `waits`: why it is idle with a task open, idle, model, alerts, quota windows and `week_room_per_day`), plus the orchestrator's quota; a guest's lent agents only. A lead and a guest see that an agent is busy with someone else's task, not which |
| `POST /v1/tell` | full, relay, console, sandbox | `fleetctl tell` | deliver a message to a session; to `operator`, a person or a session that assigned a task it is stored in the inbox; `kind` is `report` (default), `question` or `progress` |
| `POST /v1/ask` | relay, sandbox | `fleetctl ask` | an agent files a question under its task to its assigner and blocks until the answer arrives (`answer`) or `timeout` (default 30m) passes (`timed_out`); it waits for nothing else; while fleetd shuts down it answers 503 (the question stays filed, and is not asked again) |
| `POST /v1/tasks/{id}/answer` | full, relay, guest, group | `fleetctl answer` | answer the question the task's agent is blocked on: the text is the output of its ask; with nothing blocked it is a follow-up. An agent (relay) may answer only a task it assigned |
| `POST /v1/assign` | full | `fleetctl assign`, `give` | record a task for an agent, and with a brief deliver it; a new task supersedes the agent's old one. A project lead's goes only to a free agent (409), and only under a new task id or its own (403) |
| `POST /v1/run` | full, guest, group | `fleetctl run` | pick a free agent (or the one named), record the task with its repo, deliver the brief; 409 with the candidates when none is free (`queue` retries); `model` runs the task on that model, and only agents whose `models` list it are candidates (a guest only among its lent agents) |
| `POST /v1/done` | full, guest | `fleetctl done` | close a task (`agent` may be left out when `task` is named); archives and rotates the session unless `keep_session` |
| `POST /v1/tasks/{id}/followup` | full, guest, group | `fleetctl followup` | relay more instructions to the agent on an open task (409 when closed) |
| `POST /v1/tasks/{id}/cancel` | full, guest, group | `fleetctl cancel` | interrupt the agent, tell it, close the task as `cancelled` (409 when closed) |
| `POST /v1/tasks/{id}/brief` | full, guest | `fleetctl run --attach` | deliver the brief of a task placed with `attach`, naming its inbox; run it only once the files are in |
| `PUT /v1/agents/{agent}/files` | full, guest | `fleetctl cp <local>… <agent>[:<dir>]` | a tar stream, unpacked by `tar -x` in the container under `path` (default `/work/inbox`; only under `/work` or `/tmp`); checked entry by entry, never held; 413 over `files.max_bytes`; a guest only on an agent lent to its device that is not at work on someone else's task |
| `GET /v1/agents/{agent}/files` | full, guest | `fleetctl cp <agent>:<path> [<localdir>]` | a tar stream of `path` (under `/work` or `/tmp`), checked on the way out; a break after the status is sent ends the stream with an `X-Fleet-Error` trailer |
| `POST /v1/agents/{agent}/rsh` | full, guest | `fleetctl rsh`, `fleetctl sync` | runs the `arg` query values as a command in the container, the request body as its stdin and its stdout as the response; the exit status and stderr tail come as trailers (`X-Fleet-Exit`, `X-Fleet-Stderr`) |
| `POST /v1/rotate` | full, console | `fleetctl rotate` | archive the session and start fresh; `dry_run` replies with what it would close and when |
| `GET /v1/agents/{agent}/model` | full, console | `fleetctl model` | the agent's configured default, its override, its open task's model and the live model |
| `POST /v1/agents/{agent}/model` | full | `fleetctl model` | `{model}` sets a persistent override, `{reset: true}` clears it; fleetd types `/model` into the idle session. Members may not change models |
| `POST /v1/enable` | full | `fleetctl enable` | re-enable an agent disabled for a subscription problem |
| `POST /v1/restore` | full | `fleetctl restore` | restore an archived session |
| `GET /v1/inbox` | full, console | `fleetctl inbox` | what agents reported to the operator, or to the session named by `to` (`after=<id>` cursor) |
| `GET /v1/wait` | full, console, guest, sandbox, group | `fleetctl wait` | long poll: returns when the agent reports, its task closes, or it stops; with `task` (`agent` then optional) it returns the agent's first report after the task's latest instruction (brief, follow-up), to whomever it was sent, unless `after` is set; with `new=<reader>` (and a task) it returns the oldest message that reader has not been handed and moves their cursor past it, so a repeated wait never returns the same message twice; while fleetd shuts down it answers 503 at once, and `fleetctl wait` tries again when fleetd is back |
| `GET /v1/guide` | full, console, guest | `fleetctl guide` | the guide to putting the fleet to work (`{"text": …}`), also installed as a skill by `fleetctl skill install` |
| `GET /v1/events` | full, console, guest | `fleetctl events` | an agent's recorded events; a guest's lent agents' only, without other people's tasks; a project lead's its project's only |
| `GET /v1/usage` | full, console, guest | `fleetctl usage` | tokens and cost, by agent or model; a guest's lent agents' only, by agent |
| `GET /v1/history` | full, console | `fleetctl history` | an agent's past tasks; a project lead's its project's only |
| `GET /v1/board` | full, group | your own client | each agent, its state and the title, project and repo of its task; no brief |
| `GET /v1/quota` | full, console, guest, group | `fleetctl quota` | each subscription's 5 h and 7 d windows |
| `POST /v1/quota/refresh` | full, console | `fleetctl quota refresh`, Quota tab `r` | fleetd reads every account's live windows now (one token of Haiku by each account's own token; the orchestrator's by this machine's Claude login) and answers when they are in; a refresh within 5 s of the last is that one; an error naming `quota_probe` when it is off in fleet.yaml |
| `GET /v1/tasks/{id}` | full, console, guest, sandbox, group | `fleetctl result` | a task with its conversation (brief, reports, follow-ups, oldest first, each with from/to) and the commits on its branch; 404 unknown |
| `GET /v1/tasks` | full, console, guest, group | `fleetctl tasks` | tasks, open or all; a guest's own, a project lead's the ones it gave |
| `GET /v1/activity` | full, console, guest | `fleetctl activity` | event counts per agent in time buckets; a guest's lent agents' only |
| `GET /v1/today` | full, console | `fleetctl today` | tasks closed and spend since local midnight |
| `GET /v1/pick` | full, console, guest | `fleetctl pick` | which agent a new task would go to, and why each other was passed over (each candidate with its `week_room_per_day`) |
| `GET /v1/peek` | full, console, guest | `fleetctl peek` | the last lines of an agent's pane; a guest's only on a lent agent not at work on someone else's task, a project lead's only on one at work on its project |
| `POST /v1/prompt` | full, console | `fleetctl prompt` | type into an agent's session as the operator |
| `GET /v1/archives` | full, console | `fleetctl archive ls` | list archived sessions; a project lead's its project's only |
| `GET /v1/archives/{id...}` | full | `fleetctl archive show` | one archive |
| `DELETE /v1/archives` | full | `fleetctl archive prune` | delete archives older than a cutoff |
| `POST /v1/cleanup` | full | `fleetctl cleanup` | a cleanup pass now (`dry_run`: delete nothing): what finished work left unused for `cleanup.stale`, deleted or kept, per place; 409 while a pass runs |
| `POST /v1/cleanup/release` | full | `fleetctl cleanup release` | a task's recorded worktrees (or one by `target` path) become no task's; `drop` rescues each a last time, then removes it; 404 when none is recorded |
| `POST /v1/up` | full | `fleetctl up` | docker compose up for hosts (the plan and `--when-idle` are host-side) |
| `POST /v1/down` | full | `fleetctl down` | docker compose down for hosts |
| `POST /v1/render` | full | `fleetctl render` | regenerate env files, compose files and briefs |
| `GET /v1/memory/recall` | full, relay, group | `fleetctl memory recall` | search the operator's long-term memory (read-only); an agent only on a task the operator's side gave it. A member with `memory.recall`, and an agent on a task of theirs or of a lead, gets the shared memory instead |
| `POST /v1/memory/suggest` | full, relay, group | `fleetctl memory suggest` | send a fact worth keeping to the orchestrator, which alone saves it; same rule for agents |
| `GET /v1/karmax/tools` | full, relay | `fleetctl karmax tools` | the KARMAX tools the gateway lets through, each with its class (read, write); denied tools are left out. An agent only on a task the operator's side gave it |
| `POST /v1/karmax/call` | full, relay | `fleetctl karmax call` | call a KARMAX tool with fleetd's token: a read runs and returns its result; a write files a pending approval, tells the orchestrator, and returns it; a denied tool is a 403. Same rule for agents |
| `GET /v1/approvals/{id}` | full, relay | `fleetctl karmax call` (its wait) | long poll (`wait`, default 5m) on the caller's own request: an approved one runs once and returns the result; denied or expired is a 403 with why |
| `GET /v1/approvals` | full | `fleetctl approvals` | approval requests (`state`: pending by default in fleetctl, or all; `n` newest) |
| `POST /v1/approvals/{id}/approve` | full | `fleetctl approve` | approve a pending request (409 when it is not pending or past its time; 403 on one's own). A project's approval (merge, plan, spec, milestone) only with the operator's token or from an admin device; a `by` in the body is ignored, the caller's verified identity is recorded |
| `POST /v1/approvals/{id}/deny` | full | `fleetctl deny` | deny a pending request; `reason` is required and the agent is told it; same rule as approve |
| `GET /v1/approvals/board` | full, group | your own client | the approvals the caller may see: what waits, and what was decided in the last 7 days; with an ETag and `wait`, held until it changes ([FLEET-ACCESS.md](FLEET-ACCESS.md)) |
| `GET /v1/approvals/{id}/detail` | full, group | your own client | one of them, with its exact arguments (secrets masked); 404 for one the caller may not see |
| `POST /v1/approvals/{id}/decide` | full, group | your own client | yes or no to one by a person (`seen`: the version they looked at, 409 when it is another by now; a no wants a `reason`) |
| `GET /v1/devices` | full, guest, group | your own client | the caller's devices that take notifications; like the next seven, a person's own alone, from their device on the tailnet: a token has none ([FLEET-ACCESS.md](FLEET-ACCESS.md#notifications)) |
| `POST /v1/devices` | full, guest, group | your own client | have this device (`token`, `platform`, `version`) take the caller's notifications, or say that it is still there |
| `DELETE /v1/devices` | full, guest, group | your own client | the phone with this `token` takes none any more, whoever registered it; the answer is the same for a token fleetd does not know |
| `DELETE /v1/devices/{id}` | full, guest, group | your own client | it takes none any more: on signing out |
| `GET /v1/notifications` | full, guest, group | your own client | the caller's inbox of the last 30 days, 100 at a time (`before`: go on from this id), and how many are unread; with an ETag and `wait`, held until it changes |
| `POST /v1/notifications/read` | full, guest, group | your own client | mark `ids`, or all up to `upto`, as read |
| `GET /v1/notifications/settings` | full, guest, group | your own client | the kinds the caller switched off, and their quiet hours |
| `PUT /v1/notifications/settings` | full, guest, group | your own client | set them |
| `GET /v1/requests` | full, console, guest, group | `fleetctl request ls` | what people are asked ([FLEET-ACCESS.md](FLEET-ACCESS.md#requests)): all of it for the operator's side, else the caller's own |
| `GET /v1/requests/{id}` | full, console, guest, group | your own client | one of them |
| `POST /v1/requests` | full | `fleetctl request` | ask a contact of a project, or a person; a lead for its own project. The kind `fleet` goes to the orchestrator alone; [without one](AGENT-FLEET.md#no-orchestrator), to the admins as `blocked` |
| `POST /v1/requests/{id}/answer` | full, guest, group | `fleetctl request answer`, your own client | answer one: only who was asked |
| `POST /v1/requests/{id}/withdraw` | full | `fleetctl request withdraw` | nobody has to answer it any more |
| `POST /v1/requests/{id}/change` | full | `fleetctl request change` | an open one with other words, or for somebody else: a new request in its place |
| `POST /v1/requests/{id}/chat` | callback | KARMAX | an answer from a person's own chat |
| `PUT /v1/projects/{id}/contacts` | full | `fleetctl project contacts` | who is asked about a project |
| `POST /v1/notifications/send` | full, group | `app.notify` of KARMAX | send a message to a person (`to`: login, email or name) or a `group`; says for each whether it went to devices or is in the inbox alone, and sends nothing when nobody or several people fit |
| `POST /v1/approvals/{id}/callback` | callback | KARMAX | KARMAX's answer to an approval's ask, with no fleet token: the approval's own callback token (401 with none, 403 when wrong or the approval is not there). Only on the listener `karmax.asks.callback_listen` names (default `api`), 10 a minute per address |
| `POST /v1/secrets` | full | `fleetctl secret put` | store a secret (`name`, base64 `value`), sealed with fleetd's key; replaces one of that name |
| `GET /v1/secrets` | full | `fleetctl secret ls` | each secret's name, grants and last read; never a value |
| `POST /v1/secrets/{name}/grant` | full | `fleetctl secret grant` | let a `task`'s agent, an `agent`, or the agent of an open task of a `project` read it, for `ttl` if set; a task's grant ends when the task closes. `from` is who grants (a session, the orchestrator; `operator` by default). A grant to a `task` id not yet run opens only for a task the granter's side gives, and ends, with a line to the granter, if somebody else takes the id |
| `POST /v1/secrets/{name}/revoke` | full | `fleetctl secret revoke` | end a grant to a `task`, an `agent` or a `project` (404 when there is none) |
| `GET /v1/secrets/audit` | full | `fleetctl secret audit` | the release log, oldest first: of one secret (`name`), from `since` (RFC 3339); names, never values |
| `DELETE /v1/secrets/{name}` | full | `fleetctl secret rm` | drop a secret and its grants |
| `POST /v1/secrets/{name}/read` | relay | `fleetctl secret exec` | a granted secret's value, for a verified agent, not a sandbox, whose open task is admin work (403 otherwise); the release is logged before the value is opened, and every read and refusal is an event |
| `GET /v1/access` | full | `fleetctl access` | tagged devices (role, lent agents, last seen) and the devices that asked and are not tagged |
| `POST /v1/access` | full | `fleetctl access admin`, `lend`, `unlend`, `revoke` | change a device's tag (`op`, `device`, `agents`); only sandbox agents can be lent, and an admin device is never lent to; the new listing |
| `GET /v1/access/explain` | full | `fleetctl access explain` | What a login may do by its groups, and by which line of `customize.yaml`: `?login=&api=` |
| `GET /v1/access/check` | full | `fleetctl access check` | Whether `customize.yaml` as fleetd reads it is good |
| `POST /v1/access/check` | full | `fleetctl access check` | Whether a `customize.yaml` not saved yet is good: `{text}` |
| `GET /v1/access/log` | full | `fleetctl access log` | Who asked what with a group's rights, allowed or refused: `?login=&n=` |
| `GET /v1/watch` | full, console, guest | `fleetctl tui` | the TUI's one stream: a long poll (`since`, the last snapshot's `seq`) answered at once when fleetd has another snapshot, else when the next is made, and after 25 s at most; one `fleetapi.Snapshot` (workers with their activity, tasks, events, quota with burn and run-out, today, hosts, fleetd) cut to the caller: a guest sees only its lent agents and its own tasks, a project lead only its project's tasks and the agents at work on them |
| `GET /v1/term/{worker}` | full, guest | `fleetctl ssh`, `attach` | a WebSocket to the worker's session: `mode` watch (read-only, never resizes it), type (the one keyboard; `held` frame when someone has it, `force=1` for an admin, who turns the holder into a watcher with a `released` frame) or shell (`bash -l` in `/work`); `cols`, `rows`. Terminal bytes are binary frames, `fleetapi.TermFrame` JSON text frames; each session is a `fleet.term` event. A guest only on a lent agent not at work on someone else's task: once it goes on to one, the session ends with an `error` frame |
| `GET /v1/screens` | full, console, guest | `fleetctl tui` (Screens) | each worker's last `lines` (default 40) with ANSI, for `workers` (a comma list; none is all) the caller may see (as for `peek`): one exec per container, shared for 2 s, at most two per host at once |
| `GET /v1/desk` | full | `fleetctl tui` (Sessions) | the desk: the operator's workspaces and tmux sessions on fleetd's machine, in order, each session with its workspace, label, title, Claude Code status (working, waiting, idle, background: its turn over while work it started runs on), cwd, branch, command, Claude Code session and clients; with `lines` (at most 500), its screen. Without `lines`, `since=<version>&wait=<s>` (at most 50) waits for the list to change: every window shares one look at the desk a second. `fleetctl ssh desk:<name>` attaches through `GET /v1/term/{worker}`, for admins only |
| `POST /v1/desk` | full | `fleetctl tui` (Sessions) | start a session (`fleetapi.DeskCreate`: `dir`, `name` from the dir when empty, `command` claude by default, `shell`, or any command; `branch`: in a worktree of the dir's repository on it, worktrunk's, made if there is none) in the operator's login shell; 400 for a dir that is not one, or what wt says |
| `DELETE /v1/desk/{name}` | full | `fleetctl tui` (Sessions) | end a session and forget it; 404 for no such session |
| `GET /v1/desk/dirs` | full | `fleetctl tui` (Sessions) | up to 30 directories on fleetd's machine completing `prefix`, for the launch form |
| `PATCH /v1/desk/{name}` | full | `fleetctl tui` (Sessions) | change a session's `label` or `workspace`, or move it in front of `before` (`""`: its workspace's end) (`fleetapi.DeskUpdate`) |
| `POST /v1/desk/workspaces` | full | `fleetctl tui` (Sessions) | make a workspace (`name`, `layout`: tabs, columns, rows, grid or main) |
| `PATCH /v1/desk/workspaces/{id}` | full | `fleetctl tui` (Sessions) | rename a workspace, change its layout, or move it in front of `before` |
| `DELETE /v1/desk/workspaces/{id}` | full | `fleetctl tui` (Sessions) | remove a workspace; 409 while sessions are in it, unless `end=1` ends them; the desk keeps one |
| `POST /v1/karmax/ask` | full, console | `fleetctl karmax ask` | put a question `text` from one of the operator's sessions (`from`; the console's is the operator) to the orchestrator and hold the request for its answer, up to `timeout` (10m): `{answered, from, text, at}`, or `answered: false` with a `note` saying the answer will be in the asker's inbox; the asker is given an inbox if it has none |
| `GET /v1/karmax/notes` | full, console | `fleetctl skill install` | the operator's own notes the karmax skill carries on their side (`{text}`, "" when none): a private markdown file on fleetd's machine, `karmax.skill_notes` (default `<state_dir>/karmax-skill.md`) |
| `GET /v1/skills` | full, relay, console | `fleetctl skills` | the operator's Claude Code skills fleetd publishes from its own machine (`fleet.yaml` `skills`): each one's `name`, `description`, `files`, `bytes` and `sum`, which changes when any file in it does (`fleetapi.SkillList`); 404 when `skills.enabled` is false |
| `GET /v1/skills/{name}` | full, relay, console | `fleetctl skills install`, `skills sync` | that skill as a gzipped tar of its regular files under its name (links, `.git` and the install marker left out), its sum in `X-Fleet-Skill-Sum`; 404 for a name not published |
| `POST /v1/desk/{name}/tell` | full | `fleetctl sessions tell` | send the Claude Code in session `name` (its name, or a label only one has) a message `text` from `from` (`fleetapi.DeskTell`), over Claude Code's own channel between sessions, by a relay on fleetd's machine; the session answers with `fleetctl tell <from>`; 400 without `from` or when no Claude Code in it takes messages, 404 for no such session |
| `POST /v1/desk/paste` | full | `fleetctl tui` (Sessions) | write a file pasted, dropped or Ctrl+V'd into session `session` (the body, at most 512 MB, named `file`; `kind=tar`: a folder's tar, unpacked) on fleetd's machine, kept 7 days; answers the `path` to type |
| `GET /v1/desk/file` | full | `fleetctl tui` (Sessions) | the regular file at `path` on fleetd's machine, as a download; asks the terminal gate ([FLEET-DESK-TERMINALS.md](FLEET-DESK-TERMINALS.md#who-gets-in)) |
| `GET /v1/chat/profiles` | tailscale | your own client | the kinds of chat with a fleet agent the caller may start (`FLEET-CHAT-API.md`) |
| `GET /v1/chat/folders` | tailscale | your own client | the folders `desk.create` lets the caller start a session in, by name |
| `GET /v1/about` | tailscale | your own client | fleetd's version, and what may be attached, `files`, when it has a store (`FLEET-FILES.md`); `terminals: 1` to who may open one (`FLEET-DESK-TERMINALS.md`), `lan: 1` to an admin device when the local network is on (`FLEET-LAN.md`) |
| `GET /v1/lan` | full | fleetctl, the app | the local network: its addresses and the hash of fleetd's key; an admin device over Tailscale only (`FLEET-LAN.md`) |
| `PUT /v1/lan/key` | full | fleetctl, the app | gives the calling device's own key in, for the local network; an admin device over Tailscale only |
| `DELETE /v1/lan/key` | full | fleetctl, the app | takes the calling device's key out |
| `POST /v1/files` | tailscale | your own client | announce a file for a chat; answers a signed upload to the store |
| `POST /v1/files/{id}/done` | tailscale | your own client | it is uploaded: fleetd looks whether the store has it as announced |
| `GET /v1/files/{id}` | tailscale | your own client, `fleetctl files get` | a file's facts and a signed download, for who may read its chat; an agent (`FLEET_AGENT_KEY`) or a desk session (`X-Fleet-Session`): its own |
| `GET /v1/chat/files` | tailscale | your own client, `fleetctl files ls` | the files of `chat`, newest first; also as `GET /v1/files?chat=` |
| `GET /v1/chat/sessions` | tailscale | your own client | the chat sessions the caller may see. No token opens the chat routes: admin devices and `customize.yaml`'s groups (`FLEET-CHAT-API.md`) |
| `GET /v1/chat/sessions/{id}` | tailscale | your own client | one chat session |
| `POST /v1/chat/sessions` | tailscale | your own client | start Claude Code in a folder, with a first message |
| `GET /v1/chat/sessions/{id}/messages` | tailscale | your own client | its messages after a cursor; a long poll with `wait` |
| `GET /v1/chat/sessions/{id}/stream` | tailscale | your own client | it as it goes, `text/event-stream` |
| `POST /v1/chat/sessions/{id}/messages` | tailscale | your own client | write to it |
| `DELETE /v1/chat/sessions/{id}/messages/{message}` | tailscale | your own client | take back a message of yours that waits |
| `POST /v1/chat/sessions/{id}/messages/{message}/out` | tailscale | your own client | take a message that stands unsent in the input box out of it: its writer, or an admin |
| `POST /v1/chat/sessions/{id}/answer` | tailscale | your own client | answer the question it asks |
| `POST /v1/chat/sessions/{id}/settings` | tailscale | your own client | switch its model or effort, from its next turn on |
| `GET /v1/people/setup` | full, group | `fleetctl people` | a group with `people.setup`: who may chat and how far each is set up ([FLEET-ACCESS.md](FLEET-ACCESS.md#who-is-set-up)) |
| `POST /v1/setup/card` | full, group | your own client | say where you stand in a client's setup: `{card, reason}`, of fixed lists ([FLEET-ACCESS.md](FLEET-ACCESS.md#setup-cards)) |
| `GET /v1/setup/card` | full, group | `fleetctl people` (`SETUP`) | a group with `people.setup`: each person's last card and its time |
| `GET /v1/claude-tokens/me` | full, group | your own client | the state of your own Claude token, never its value ([CLAUDE-TOKENS.md](CLAUDE-TOKENS.md)) |
| `PUT /v1/claude-tokens/me` | full, group | your own client | give one, in place of the one before |
| `GET /v1/claude-tokens` | full | `fleetctl claude-tokens` | everybody's, without values: an admin's own machine only, not the token |
| `DELETE /v1/claude-tokens/{login}` | full | your own client | end the use of a person's token, and the devpod that has it; the same |
| `PUT /v1/claude-tokens/{login}/agent` | full | `fleetctl claude-tokens use` | make a person's token the login of one agent, from the next render and up on; the same |
| `DELETE /v1/claude-tokens/{login}/agent` | full | `fleetctl claude-tokens free` | take it back; the same |
| `GET /v1/chat/sessions/{id}/access` | tailscale | your own client | what its devpod may ask for and was given: names, never a value ([DEVPODS.md](DEVPODS.md)) |
| `PUT /v1/chat/sessions/{id}/access` | tailscale | your own client | say what its devpod may ask for |
| `DELETE /v1/chat/sessions/{id}/access` | tailscale | your own client | wipe what its devpod was given |
| `POST /v1/chat/sessions/{id}/access/{ask}` | tailscale | your own client | answer a request of its devpod |
| `GET /v1/chat/sessions/{id}/backup` | tailscale | your own client | its session and unpushed work, `.tar.gz` |
| `PUT /v1/chat/sessions/{id}/backup` | tailscale | your own client | a new devpod from a backup, when the last is gone |
| `GET /v1/devpods` | full | `fleetctl devpods ls` | every devpod, its owner, account and number of chats |
| `DELETE /v1/devpods/{owner}` | full | `fleetctl devpods end` | destroy a person's devpod; their chats stay |
| `POST /v1/chat/sessions/{id}/stop` | tailscale | your own client | end the answer that is being written, and not the session |
| `POST /v1/chat/sessions/{id}/read` | tailscale | your own client | how far the caller has read a chat with an agent |
| `GET /v1/chat/sessions/{id}/tools/{call}` | tailscale | your own client | one call of a tool, with what went in and out |
| `GET /v1/agents/{slot}/chat` | tailscale | your own client | what a slot is at, for `agents.watch` |
| `GET /v1/agents/{slot}/chat/messages` | tailscale | your own client | its session's messages, held open for new ones |
| `GET /v1/agents/{slot}/chat/stream` | tailscale | your own client | it as it goes, `text/event-stream`, from one task to the next |
| `POST /v1/agents/{slot}/chat/messages` | tailscale | your own client | a word to it about its open task, for `agents.steer` |
| `POST /v1/agents/{slot}/chat/answer` | tailscale | your own client | the answer to the question it waits on, for `agents.steer` |
| `PATCH /v1/chat/sessions/{id}` | tailscale | your own client | give a chat with an agent another subject |
| `DELETE /v1/chat/sessions/{id}` | tailscale | your own client | end it |
| `GET /v1/files` | full | `fleetctl tui` (Files) | the folder at `path` on fleetd's machine (a file's path: its folder, the file as `focus`), gzipped when big |
| `POST /v1/files/op` | full | `fleetctl tui` (Files) | `mkdir`, `rename`, `trash` (kept a week) or `delete` (for good) |
| `GET /v1/files/read` | full | `fleetctl tui` (Files) | the file at `path`, with `Range` (a broken download goes on) |
| `GET /v1/files/preview` | full | `fleetctl tui` (Files) | a picture of the image (or video, PDF) at `path`, fit to `w`×`h` pixels |
| `GET /v1/files/tar` | full | `fleetctl tui` (Files) | the file or folder at `path` as a tar (`gz=1`: gzipped) |
| `PUT /v1/files/put` | full | `fleetctl tui` (Files) | bytes `offset`.. of a `size`-byte upload `id`; the last put it in `dir` as `name` |
| `GET /v1/files/put` | full | `fleetctl tui` (Files) | how much of upload `id` fleetd holds, to go on from there |
| `PUT /v1/files/untar` | full | `fleetctl tui` (Files) | a folder's tar, unpacked into `dir` |
| `GET /v1/files/lan` | full | `fleetctl tui` (Files) | the files' local-network addresses, certificate hash and a 12-hour token |
| `GET /v1/aws` | full | `fleetctl tui` (AWS) | the operator's AWS account (`fleetapi.AWSReport`): who fleetd reads as, the month's cost (Cost Explorer, read every `cost_every`), every resource in the regions (read every `every`; `refresh=1` at once), and the parts that could not be read. Callers at once share one read; 404 without `aws:` in fleet.yaml |
| `GET /v1/repos` | full | `fleetctl repo ls` | each repo under the code root as fleetd's git gate (safegit) sees it: `clean`, `trusted`, `untrusted` (keys only trust lets pass), `changed` since trusted, or `refused`; why, a planted hook, and who trusted it when |
| `GET /v1/repos/config` | full | `fleetctl repo trust` | every key (`?repo=`) of a repo's git config as the trust prompt shows it, url and credential values hashed, and the `digest` of those lines and the files' bytes; (400) when the config has a key trust never covers |
| `POST /v1/repos/trust` | full | `fleetctl repo trust` | the operator trusts a repo's git config as they were shown it (`repo`, `from`, `digest`); refused (403) with an agent identity or a session other than the operator's, and (400) when the config changed since it was shown or has a key trust never covers |
| `GET /v1/projects` | full, console, group | `fleetctl project ls`, `fleetctl tui` (project view) | the projects with milestone progress (`all=1`: archived too); 501 until projects land |
| `POST /v1/projects` | full | `fleetctl project add` | register a project: fleetd starts its lead on the desk and reads its plan. `contacts` are the people its lead may ask, and `brief` ends the lead's first message, also of a lead started anew |
| `GET /v1/projects/{id}` | full, console, group | `fleetctl project show` | one project: milestones, plan tasks, task links |
| `POST /v1/projects/{id}/import` | full | `fleetctl project import` | read the plan file from the base branch now |
| `GET /v1/diff` | full, console | `fleetctl diff`, `fleetctl tui` (task detail) | a task's diff (a project lead's: its project's tasks only), parsed: its branch against its base, a snapshot (`snapshot=N`) or a commit (`commit=H`: one on the branch past its base, or a snapshot's; any other is 404), `path=` and `stat=1`, with its commits and snapshots. A guest gets 403, even for its own task: a diff is the shared repo's code. Snapshots leave out `snapshots.deny` (secrets: `.env*`, keys, `.ssh/`, ...) and files over `max_file_bytes` |
| `GET /v1/diff/timeline` | full, console | `fleetctl tui` (task detail) | a task's merge-base, commits and snapshots, oldest first |
| `POST /v1/projects/{id}/dispatch` | full | `fleetctl project dispatch` | run a ready or parked plan task now; its tries start over |
| `POST /v1/projects/{id}/task` | full | `fleetctl project task <id> <plan-task> --by <task>` | a ready plan task's work is another task (`by`) of the project, a lead's own project only: the plan task takes it as its own, with its branch, report and merges. An open one makes it `working`, a reported or done one `review`, a queued or merged one that. 409 when the plan task is not ready, the task belongs to another plan task, or it ended without its work done; 403 for a guest's or a review of fleetd's |
| `GET /v1/projects/{id}/time` | full, console, group | `fleetctl project time` | how long a project took and where the time went (`ProjectTime`): its parts overlap and are never to be added up. `nobody` is the time in which nothing known went on, `not_recorded` such time from before fleetd kept these (`recorded_from`). A wait for an answer lasts from an agent's question, or its report that all is done, to the next message; those come from the messages, so what was waited before `answers_from` is partial: older messages are deleted (`thresholds.relay_text`). `closed` is the time a reopened project was closed. `not_given` is the time plan tasks could not be handed out: from the third run in a row that did not get to an agent, or ended without a report, until one gets through or the lead drops the task from the plan; `ready` leaves it out, and a run that did not get to an agent is no rework. Times are UTC; `fleetctl project time` shows them in the time zone of the machine it runs on. A part with `unknown` was not recorded; without the lead's turns, `nobody` is unknown too. A member is not told the tasks' ids |
| `POST /v1/projects/{id}/close` | full | `fleetctl project close` | body `{"now":true}` closes a done project at once; an empty body arms its grace (`projects.close_grace`). 409 when it is not done or already closed. `{"outcome":"shipped"|"dropped","merged":[plan task ids],"reason":"…"}` closes a project that is over at once: the listed plan tasks become merged, the other unfinished ones cancelled (shipped without `merged`: those in review are merged, and other unfinished ones are a 409). 409 while tasks, merges, approvals or jobs are open, or its lead is in a turn (not with `now`). With an outcome it also takes a project that another tool left `done` or `cancelled`, and `"lead_session"`: the lead's Claude Code session, for a lead that ended before fleetd saw which one it ran (`lead_session` of the project is empty), so that its conversation is kept. 409 when fleetd knows another, when it is the session of another project's lead, or when another desk session runs it; 400 when the session has no transcript; nothing is closed then. `note` says when there was no conversation of the lead to keep, or the lead is not ended yet |
| `POST /v1/projects/{id}/lead` | full | `fleetctl project lead <id> --restart` | an active project's missing lead started again, in its conversation when it can be resumed; `note` says which. 409 while the lead, or another desk session on its conversation, runs |
| `POST /v1/projects/{id}/reopen` | full | `fleetctl project reopen` | a closed project active again, its lead resumed in its kept conversation when it can be, else a fresh lead; `note` says which |
| `GET /v1/projects/{id}/conversation` | full | the TUI's Archive tab | a closed project's kept lead conversation (`LeadConversation`): its turns, oldest first, then its last screen |
| `GET /v1/projects/{id}/skills` | full | `fleetctl skills lib <id> ls` | the project's skills library (`[]skills.Skill`) for the operator's side. Leads are desk sessions with the operator's key, so they count as the operator; the rule that keeps one project's lead out of another's library applies once leads have keys of their own (future work) |
| `POST /v1/projects/{id}/skills` | full | `fleetctl skills lib <id> add <dir>` | body: one skill as a gzipped tar under its name; swapped in whole for one of that name; the fleet's and the image's skill names are refused |
| `DELETE /v1/projects/{id}/skills/{name}` | full | `fleetctl skills lib <id> rm <name>` | take a skill out of the library |
| `GET /v1/threads` | full, relay, console | `fleetctl threads` | messages between agents with their metadata, by `project`, `task`, `agent`, `kind`, `thread`, `after`; an agent reads only the messages it sent or was sent |
| `POST /v1/threads` | full, relay | `fleetctl tell` | a message to another agent or plan task; an agent sends as itself |
| `POST /v1/block` | full, relay | `fleetctl block` | the agent's task waits on another; the other agent is told |
| `POST /v1/park` | full, relay | `fleetctl park` | the agent parks its blocked task with a handoff; its slot frees |
| `GET /v1/hosts` | full | `fleetctl host ls` | the build hosts (`[]fleetapi.BuildHost`): fleet.yaml's and the temporary ones |
| `POST /v1/hosts` | full | `fleetctl host add` | a temporary build host until its time, once it has answered (`fleetapi.HostRequest`) |
| `DELETE /v1/hosts/{name}` | full | `fleetctl host rm` | no new job there, wait up to `drain` for its jobs, then forget it; 0s stops them and queues them again; 409 while some still run |
| `GET /v1/jobs` | full, console, relay | `fleetctl jobs`, `fleetctl job ls` | compute jobs, why each queued one waits (`why`), and build host load (`fleetapi.JobBoard`) |
| `POST /v1/jobs` | full, relay | `fleetctl job run` | a compute job on a build host |
| `GET /v1/jobs/{id}` | full, console, relay | `fleetctl job` | one job |
| `POST /v1/jobs/{id}/cancel` | full, relay | `fleetctl job cancel` | stop a job and clean up after it |
| `GET /v1/jobs/{id}/log` | full, console, relay | `fleetctl job log`, `fleetctl job run` | a job's log from byte `after`; an agent reads only its own jobs' and, as a project's lead, its project's |
| `GET /v1/artifacts` | full, console | `fleetctl artifacts` | artifacts by `project` and `task` |
| `POST /v1/artifacts` | full, relay | `fleetctl artifacts add` | a file a verified agent uploads for its task (multipart `file`, `kind`) |
| `GET /v1/merges` | full, console | `fleetctl merge ls` | the merge queue and its gates (`open=1`: open only) |
| `POST /v1/merges` | full | `fleetctl merge` | queue a task's branch, or merge it once every gate passed; a lead says what it `learned` |
| `POST /v1/merges/cancel` | full | `fleetctl merge cancel` | end an open merge: its checks, its approval, its worktrees and its ref |
| `GET /v1/views` | full | `fleetctl tui` (project view) | a project's custom views |
| `GET /v1/views/{project}/{name}/data` | full | `fleetctl tui` (project view) | a view's sources as fleetd last ran or read them; commands run on fleetd's machine |
| `GET /v1/views/file` | full, console, guest | `fleetctl tui` (project view) | a view's `file:` source (`project=`, `path=`), read from the project's repo or, with an `@artifacts/` prefix, its artifacts dir; no `..`, no symlinks out, regular files only, 1 MiB at most. A guest only for a project its lent agents work on |
| `POST /v1/views/run` | full, console, guest | `fleetctl tui` (project view) | a view's command, run on fleetd's machine in the project's repo dir only once the operator approved its hash (argv plus the repo files it runs); a new or changed one files a `view` approval and waits. Scrubbed env, 10s timeout (60s max), 256 KiB of output. A guest reads approved output for a lent project and never asks |
<!-- routes:end -->

`guest` is a device on the tailnet tagged guest (`fleetctl access lend`; no token: Tailscale says which device calls). A guest uses only the sandbox agents lent to its device, runs tasks as its login, at most `tailnet.guest_open` open at once, and the task routes answer it only for its own tasks (403 otherwise); `wait` needs `task`, and `done` closes by task alone. A device tagged admin has `full`; an untagged device is refused, and its request is listed in `fleetctl access` as a knock.

The memory and KARMAX gateway routes, and every route that reaches the operator's personal data, also check who an agent is: all agents share the relay token, so each container has a key of its own (`FLEET_AGENT_KEY`, written by `fleetctl render`) that fleetctl sends as `X-Fleet-Agent`. A key that does not verify is a 403 on any route. An agent may use the operator's data only while its current task, in the ledger, is admin work: assigned with the full scope (the full token or an admin device), for the operator's side, to an agent that is not a sandbox. A guest's task never is. A guest and the console never may.

## Install, upgrade, undo on PC2

Everything is in `packaging/console/`; its README has the full detail. The short version:

**Install.** As the kiosk user — on PC2 the host's existing operator user, which must be in the `docker`,
`video` and `render` groups:

```
cd packaging/console
cp console.env.example console.env     # connector, mode, user, paths, RustDesk URL and sha256
./install.sh --dry-run                 # prints every command and file; changes nothing
./install.sh                           # sudo asks for the root steps
```

First put the rendered `console.yaml`, the `fleetd.token` (the console-scope token) and the `fleet-console`
binary where `console.env` says; `install.sh` stops before enabling anything if one is missing, naming it. The
steps, in order: `check` (connector, render node, groups), `edid` (a generated EDID for the virtual output and an
initramfs hook), `cmdline` (kernel parameters for the virtual output), `packages` (Xorg, Chrome from its apt
repo, RustDesk's pinned `.deb` with its sha256 checked), `token` (the client token, 0600, never printed),
`units` (the console as a user service, the kiosk as a system service) and `rustdesk` (attached to the kiosk's
display). `RUSTDESK_MODE=direct` sets `direct-server Y` and points RustDesk's rendezvous, relay and API servers at
127.0.0.1 (RustDesk has no off switch, so this is a workaround; `direct-server Y` alone keeps the public
registration). It exposes TCP `RUSTDESK_DIRECT_PORT`, password-protected, and cannot connect by ID. It is unverified
against a live RustDesk 1.4.9: check that `ss -tnp | grep rustdesk` shows no public connection while idle. Xorg's
`Xwrapper.config` allows only the kiosk user (`allowed_users=$KIOSK_USER`). It is safe to run again; `--only <step>` runs one step.

**The reboot.** The virtual output needs kernel parameters, so the display appears after one reboot. SSH is
unaffected either way.

**Upgrade.** Build the panel and the binary (`npm ci && npm run build` in `fleet/console`, then
`go build -ldflags "-X github.com/MelloB1989/karmax/fleet/internal/console.Version=$(git describe --tags --always --dirty)" ./cmd/fleet-console`
in `fleet/`; without the flag it reports `dev`), put the binary at its path on PC2, and restart the user service
(`systemctl --user restart fleet-console`). The panel
is embedded in the binary, so there is nothing else to deploy. The kiosk reloads itself: `/healthz` and every watch
snapshot carry a `build` id (the version plus a hash of the embedded panel), and a panel that sees it change calls
`location.reload()`, waiting if the keyboard is held until it is given back. `sudo systemctl restart fleet-kiosk`
is only needed for a console too old to send `build`.

**Undo.** From a shell (SSH is enough):

```
sudo cp -p /etc/default/grub.fleet-console.bak /etc/default/grub && sudo update-grub && sudo update-initramfs -u
```

The first backup is the original and is never overwritten. If the machine shows nothing after the reboot: at the
GRUB menu press `e`, delete the two added parameters (`video=…` and `…edid_firmware=…`) from the `linux` line,
boot with `Ctrl+x`, then run the line above.

**If the virtual output does not come up.** Some GPU and connector pairs ignore a forced EDID. The fallback is an
HDMI dummy plug in the connector named by `CONNECTOR`; the rest is unchanged.

**Docker after NFS.** PC2 mounts the code directory over NFS. After a reboot, Docker could start before the mount
was real: one container failed to create (Docker never retries that) and others bound the empty mount point and
saw no code. `host-bootstrap.sh pc2` now installs a `docker.service` drop-in
(`docker.service.d/fleet-code-mount.conf`) that waits for the mount unit, derived from the code path with
`systemd-escape`. `host-bootstrap.sh docker-dropin --code <path>` prints it. If a container is dead or sees an
empty code directory after a reboot, restart it once the mount is up.

## Troubleshooting

Start with `fleetctl console health`: it lists every source, whether it is ok, and how old it is.

**The boot log is stuck.** The log at start-up is the real connection log: one line per source, lit when that
source answers, and it leaves once every source has answered or after 6 s. A line stuck on "waiting…" or "no
answer" names the source:

| source | what to check |
|---|---|
| `terminals` | the console user can run `docker exec` (docker group); tmux is running in the agent |
| `events` | `~/.claude/fleet/events.jsonl` exists in the agent; the hooks are installed |
| `statusline` | `status.json` is being written (the status line's refresh) |
| `docker` | `docker stats` streams; newer Docker versions wrap its lines in ANSI codes, which the console strips |
| `host` | `/proc` readable (it nearly always is) |
| `git` | the repos in `console.yaml` exist on PC2 |
| `fleetd` | `fleetd_url` is reachable from PC2 and the console token (`fleetd.token`) is the right one |

**"no record" / ages instead of phases.** fleetd has never reported on that agent, or fleetd is unreachable or
stale. The live columns (tool, context, CPU) keep working because they come from the console's own sources;
the phase and tasks come back on their own when fleetd answers, with no restart.

**A frozen fleetd.** If `fleetctl status` hangs and the cards show ages, fleetd is stuck, not the console. It
once froze when a timed-out `docker` call's `ssh` child kept its pipes open and the call never returned (friction
#22; the fix, a wait delay and killing the process group, was not on main when this was written). If it happens,
restart fleetd. The console needs no restart.

**An agent shows STUCK on the Bypass Permissions dialog.** A restarted Claude Code can stop on that dialog. The
panel raises a red banner for it. The fix is in the image (the settings carry the accepted flag); until a host
has that image, take control (`Enter`), accept the dialog in the terminal, and give the keyboard back (`Ctrl+]`).

**Control is refused: "held by …".** Another viewer or `fleetctl attach` holds that agent's keyboard. There is one
controller per agent; it is released when that client closes or its socket drops.

**The office is slow or has no glow.** The corner shows the real frame rate. Below 40 fps over 2 s, bloom turns
off and stays off until reload. A software GL renderer (the header names it) will do this.

**The panel asks to log in / 401.** The cookie is gone. Open `/login?k=<token>` again (or send the bearer token).

## Working with the fleet as a lead

A lead need not look for word from its agents: a report, a question or a block of an agent on its project's work is
told to its session by fleetd, one line each with how to read the whole text, 20 seconds after the first so that
several come as one message. A progress note wakes nobody and comes with the next of the others. What a
`fleetctl wait` of the lead itself hands over is not told again. A message to a lead counts as delivered only once
its session has it, or its wait. While the session cannot be reached fleetd keeps the message and tries again, and
after 15 minutes tells the operator once.

A lead whose session stands idle for 10 minutes while something waits for it is told what, the oldest first and since
when: a task reported and neither closed, followed up nor queued to merge; a question not answered; a plan task that is
ready while an agent is free and fleetd does not give it by itself; a project that is done and that fleetd does not
close by itself. Each thing has rounds of its own: the lead is told of it again 30 minutes and then 2
hours later while nothing is done with it, and after another 30 minutes the operator is told once. Then nothing more is
said of it. Only an act on it begins its rounds anew (closed, followed up, answered, queued to merge, given), not a turn
or another word of its agent. A task outside the plan is dealt with too once the lead has read it back
with `fleetctl result`.

Nothing is said while the lead works, while a build of its own or a merge's checks run, or while the project is paused.
A command it left running keeps it from being told for 2 hours at most; then it is told once that the command still
runs. An unanswered question of the lead to a person holds back what waits for the answer (the task it names, the plan tasks
that its request `holds`, and what depends on these; one that names nothing holds back nothing) for 4 hours, not counting the quiet hours. What the lead was told in the last 10 minutes is
left out. The lead is told at any hour; the operator outside the quiet hours of `requests` (21:00 to 08:00 in its
`zone`), else in the morning. `tasks: {remind_leads: false}` switches it off, with the two that follow.

A lead at rest for a minute whose project has open work that no agent, no job and no person has is asked "what is the next
step?", with what is open, and once more 15 minutes later; about the same state again after 12 hours at the earliest. One
that waits for a person is told in the same way which parts do not wait. When everything hangs on people it hears nothing
of this, but once a day at most, by day, when its oldest request is 4 hours old: which of its requests are not answered,
since when, and how to end, change or re-address them.

From the friction log (`superpowers/fleet-friction.md`), the commands that make delegating cheap:

- **`fleetctl give <agent> --task <id> "<brief>"`** records the task and delivers the brief in one command. The
  agent reports to whoever assigned it: to you, `fleetctl tell operator "…"` lands in your inbox. A new task
  supersedes the agent's old open one.
- **`fleetctl wait <agent> [--task <id>] [--timeout 30m]`** blocks until the agent reports, its task closes, or
  it stops. Exit 0 for a message or a closed task; 3 if it went down, cooling or disabled; 4 on timeout. Use it
  instead of peeking at the screen.
- **`fleetctl inbox [--follow]`** is what agents reported to you; `--follow` retries across a fleetd restart.
- **`fleetctl prompt <agent> "<text>"`** types into a session as you: instant, no model run. Use `tell` only to
  reach a session on another host: it runs a short model session in the receiver (about 6 s), with the fleet's
  hooks turned off so it does not count as the agent's work.
- **`fleetctl rotate <agent> --dry-run`** says which task a rotation would close, before you do it.
- **`fleetctl up --dry-run`** (or `--plan`) lists which containers a rollout would recreate and why; **`up
  --when-idle`** recreates each agent alone, once fleetd says it is not working, so a rollout does not restart
  agents mid-task. A resumed session may need a nudge: `fleetctl prompt <agent> "carry on"`.
- **`fleetctl done <agent> --task <id> --keep-session`** closes a finished task without archiving or rotating
  the session, so the agent keeps its context for the next one.
- **Order of a rollout:** ship fleetd changes before the briefs that use them; a brief that names a command the
  running fleetd lacks makes agents fall back to files.
- **Branches:** an agent never rebases or force-pushes a branch it has reported; new work starts from
  `origin/main`.
- **UI work:** agents verify a panel change with `npm run e2e` in `fleet/console` (builds the panel, runs it
  against replayed fixtures in headless Chromium, saves screenshots) before they report it.
