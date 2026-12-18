<h1 align="center">KARMAX</h1>

A personal AI "Jarvis" — an always-on **orchestration daemon** you can delegate anything to, KARMAX senses (WhatsApp, news, your profile), **proposes** actions for your approval, **acts** through real tools, and **remembers** everything.

> This is the **thin build** of KARMAX: the daemon, its CLI and HTTP API, with the phone app, the agent fleet, prebuilt releases and several connectors (X, LinkedIn, Lyzn, PostHog, AWS alarms) removed. See [What the thin build changes](#what-the-thin-build-changes).

> Personal project. KARMAX runs with broad access to your machine and accounts, gated by a human-in-the-loop approval flow. Review it before pointing it at real accounts.

## What it is

KARMAX is **orchestration-only**: a Go daemon that coordinates, remembers, and communicates, delegating the actual heavy work (coding, web research, building) to coding harnesses (**Claude Code** / **Codex**). It runs autonomous loops, maintains long-term memory, and talks to you over WhatsApp, Slack and Google Chat.

The core loop: **Sense → Propose → Approve → Act → Remember.**

## Repository layout

- `/` — the KARMAX daemon (Go): `cmd/`, `internal/`, `pkg/`.
- `/packaging/macos` — a launchd installer for running the daemon from source.
- `/docs` — design docs.

## Architecture

KARMAX is a Go daemon built around a **durable event log**. Everything that happens — a
WhatsApp message, a timer firing, a delegation finishing — becomes an event on disk
*before* any subscriber sees it, and each subscriber records how far it has read. A crash
resumes where it left off rather than starting blind. Delivery is at-least-once, so every
handler is written to tolerate seeing an event twice.

```mermaid
flowchart LR
    subgraph Senses
        WA[WhatsApp · wacli]
        CH[Slack · Google Chat]
        TR[Issue trackers · code hosts]
        CL[Clock · scheduler]
        API[HTTP API · CLI]
    end

    BUS[("Durable event log<br/><i>internal/bus</i><br/>at-least-once · per-subscriber offsets")]

    WA --> BUS
    CH --> BUS
    TR --> BUS
    CL --> BUS
    API --> BUS

    BUS --> RT["Runtime router<br/><i>internal/runtime</i>"]

    RT --> AG["Orchestrator agent<br/><i>internal/agent</i>"]
    RT --> LOOPS["Automation tiers"]

    AG --> TOOLS["Tools · memory · comms"]
    AG -.delegates heavy work.-> HARNESS["Claude Code / Codex"]

    LOOPS --> TOOLS
    HARNESS --> TOOLS

    TOOLS --> OUT["Actions:<br/>send · remember · schedule · propose"]
```

The core cycle is **Sense → Propose → Approve → Act → Remember**, though most actions skip
the approval step by design: outbound messages go straight out and the operator is shown
what was sent, while only genuinely irreversible things (spending money, posting publicly,
deleting data) become proposals that wait for a human (`POST /api/proposals/{id}/decision`).

### The orchestrator is deliberately thin

KARMAX coordinates, remembers and communicates. It does **not** do the heavy work itself —
coding, research and building are delegated to coding harnesses (**Claude Code** / **Codex**)
running under their own accounts. This keeps the router's per-turn context small enough to
be cheap and fast, which matters because the router runs on metered inference.

Models run on **AWS Bedrock** (SigV4, `ap-south-1`) via the Anthropic-compatible path, so
the whole tool-calling loop is preserved:

| Role | Model | Why |
| --- | --- | --- |
| Main / routing | Claude Sonnet 4.6 | judgement, tool use |
| Memory retrieval | Claude Haiku 4.5 | mostly searching and reading, not judgement |
| Summary / compaction | Claude Haiku 4.5 | text-only, cheap, reliable |
| Fallback | Claude Haiku 4.5 | a fallback fires when something is *already* wrong — the worst moment to switch to the most expensive model available |

Every model call is metered (`internal/cost`), so `karmax cost` reports real spend against a
budget rather than an estimate.

### Three tiers of automation

Anything that runs on your behalf sits in one of three tiers, in order of how much it can do:

```mermaid
flowchart TD
    R["<b>Recipes</b><br/>one YAML file<br/>no install, no rebuild"]
    L["<b>Signed loops</b><br/>WASM in a sandbox<br/>capability-gated"]
    C["<b>Compiled-in</b><br/>first-party Go<br/>full authority"]

    R -->|"karmax recipe"| BROKER
    L -->|"karmax wloop"| BROKER
    C --> BROKER

    BROKER{{"Broker<br/><i>internal/broker</i><br/>decides what each may do,<br/>and meters what it did"}}
    BROKER --> HOST["Host functions:<br/>log · memory · send · harness · notify"]
```

A signed loop is a WASM module plus a manifest of what it needs. Installing verifies both
signatures and the module's digest before any byte is loaded, then grants **exactly** what
the manifest declared — nothing more. The sandbox has no filesystem, no environment and no
arguments; a loop reaches the outside world only through host functions the broker has
granted it. That boundary is real: a loop whose manifest forgets a capability fails at the
call, which is how a drafted reply once ended up queued nowhere.

### Memory

Long-term memory is a **page-index tree** over subject documents, held remotely in GitLoom
with the local SQL store (SQLite by default; see [Configure](#configure)) used when no
remote is configured.

```mermaid
flowchart LR
    EV["An event<br/>happens"] --> ING["Workflow ingests<br/>what it did"]
    ING --> MEM[("Long-term memory<br/>subject documents<br/>dated sections")]

    MEM --> RECALL["Recall<br/>before deciding"]
    RECALL --> DEC["The next decision<br/>knows what was<br/>already done"]

    MEM --> MERGE["memmerge<br/>consolidates duplicates"]
    MEM --> REVIEW["review<br/>asks about stale facts<br/>— once, not repeatedly"]
    MERGE --> MEM
    REVIEW --> MEM
```

Chats reach memory through one loop per service over the same syncer (`internal/chatmemory`):
`wa-memory` for WhatsApp and `gchat-memory` for Google Chat (every space and direct message
of every Workspace account signed in on the host). Every conversation's new messages — the
operator's own included, told apart by their account and never by a name — set beside what
memory already holds about them, become facts added under their person or project,
corrected, or retired. Each chat keeps a cursor, so a message is read once; a chat never read
before starts at the loop's `_SINCE` date, or a week before KARMAX first looked at its
account, which is how the same loop backfills history. Secrets are never stored, and a fact
can only be corrected or retired by a handle the model was shown. Each loop's settings are
named after it: `KARMAX_WA_MEMORY=off` / `KARMAX_GCHAT_MEMORY=off` turn one off,
`_SINCE`, `_BATCHES` and `_DENY_FILE` tune it, and `~/.karmax/<loop>-deny.txt` names chats
to skip. While a loop reads a source's conversations, that source's event turns act on a
message but leave filing it to the loop, so memory holds each conversation once.

Reading a batch is one model call. By default it is a harness session of the `extract`
kind; with `extract_model: {provider: anthropic, model: <id>}` on the agent it is one call
to the Anthropic API instead, on a key of its own (`KARMAX_MEMORY_ANTHROPIC_API_KEY` and
`_WORKSPACE`, or the call key when memory has none), never the process-wide one. A reply
cut off at the output cap is a failed batch, not a short one, and a batch the API fails is
read by the harness.

Reading memory back is a direct search by default: `memory.retrieve` (and
`karmax memory search`) return the matching memories with their dates in about a second,
with no model. `agentic: true` (`karmax memory search --agentic`) is the caller's choice
per call, for a question one search cannot answer: the store's own agent searches in
several steps and answers, with the memories the answer rests on. It takes seconds and a
model call per step, which is why it is never the default. A question with a time range, or
asked while helping somebody, goes to KARMAX's own retriever instead, which honours both.

The operator may have WhatsApp accounts KARMAX should hear and never speak through.
Each is linked to a wacli daemon of its own (its own `WACLI_HOME` and port, started with
`WACLI_LISTEN_ONLY=1` so the daemon itself refuses to send) and named in
`KARMAX_WA_LISTEN=name=url[,name=url]`, for example `personal=http://127.0.0.1:8766`.
Such an account gets a memory loop of its own, `wa-memory-<name>`, with the same settings
under its own name (`KARMAX_WA_MEMORY_PERSONAL_SINCE`, `~/.karmax/wa-memory-personal-deny.txt`),
and nothing else: no channel or tool points at it, so a message there never starts a
turn and nothing can be sent from it. KARMAX asks the daemon for one webhook, `/listen/<name>`,
which says that a message arrived and not what it says; a signed post there makes the loop
read once the account has been quiet for two minutes (ten at most) instead of waiting for its
next tick, and does nothing else. A group both accounts receive, and the chat between the
two, are left to the main account's loop. A caller's number is looked up in these accounts'
contacts as well as the main one's. An account whose daemon is not running is skipped
quietly, and a newly linked one is read only once its history has stopped arriving for a
quarter of an hour, since a chat's cursor never goes back for older messages. A tick stops starting batches four minutes before its deadline, so a long backfill
ends each run with work left over rather than failing inside a model call.

A write folds into the document that already holds its subject rather than replacing it, so
the fortieth fact about a project does not delete the previous thirty-nine. Two properties
of that store shape everything built on it: a write is a **whole-file overwrite**, and reads
are **eventually consistent** by several seconds. Bulk writers must read each fact back
before writing the next, or they silently overwrite themselves.

### Sending

Every outbound message — from the agent, a loop, a recipe, the CLI or an alert — crosses one
function, which is what makes it possible to say a thing only once regardless of who
produced it:

```mermaid
flowchart LR
    A["Orchestrator<br/>comms.send"] --> S
    B["wa-monitor loop"] --> S
    C["chat-sweep outbox"] --> S
    D["karmax send · recipes"] --> S
    E["Alerts"] --> S

    S{{"Manager.send<br/><i>internal/comms</i>"}}
    S --> DUP{"Said this<br/>already?"}
    DUP -->|"identical &lt; 6h<br/>reworded &lt; 10m"| REF["Refused<br/>ErrDuplicateSend"]
    DUP -->|no| CHAN["WhatsApp · Slack<br/>Google Chat"]
    CHAN --> REC["Recorded + operator notified"]
```

### The rest

- **Human-in-the-loop** (`propose` tool + `/api/proposals`) — irreversible actions become
  proposals a human approves (`POST /api/proposals/{id}/decision`).
- **Safety** (`internal/safety`) — checks applied to text and requests KARMAX did not write
  itself, including a privacy guard every social post must pass.
- **Connectors** (`internal/connectors`, `pkg/connectorkit`) — integrations that mount their
  own tools, auth and event sources: GitHub and Google.
- **Voice** (`internal/voice`) — the interface a voice integration plugs into; WhatsApp calls
  are answered and spoken through it.
- **Call archive** (`internal/callarchive`) — a permanent record of every call, below.
- **API** (`internal/api`) — bearer-auth HTTP API (proposals, notifications, loops, memory).

### Call archive

The voice integrations record each call into a folder of their own (both sides' audio, an
event log and a summary) and prune those folders after a couple of weeks. With
`call_archive.dir` set, KARMAX copies every finished call into an archive that is kept: it
sweeps shortly after start, every 15 minutes, and twice after each conversation ends. The
recorders' folders are only read, never changed.

```yaml
call_archive:
  dir: ~/call-archive              # off while empty
  sources: [~/.wacli/calls]        # the recorders' folders (this is the default)
  ffmpeg: /opt/ffmpeg/bin/ffmpeg   # default "ffmpeg" on the service's PATH
  logs:                            # sliced into each call; karmax for every call, the rest by route
    karmax: [~/.karmax/karmax.log]
    phone: [/var/log/example/phone-line.log]
    whatsapp: [~/.karmax/wacli.log]
```

Each call becomes `<dir>/<YYYY-MM-DD>/<HHMMSS>_<route>_<direction>_<call id>/` with
`audio.ogg` (Opus, caller left, assistant right), `transcript.md`, the recorder's
`events.jsonl` and `meta.json`, a merged `call.json`, and `logs/` holding each service log
from 10 s before the call to 30 s after it. An incoming landline call that rang and was never
answered gets a `call.json` and its log slice. Every archived call is one line of
`<dir>/index.jsonl`.

```bash
karmax calls --limit 10          # newest first
karmax calls show <id-prefix>    # the transcript and the folder
karmax calls archive --dry-run   # count what a sweep would do; without --dry-run, do it
```

## Install

The thin build ships no prebuilt releases. Build from source (below); on macOS,
`packaging/macos/install.sh` registers a launchd agent that starts KARMAX on login and
restarts it if it stops.

## Setup (from source)

### Prerequisites
- Go 1.22+ (CGO enabled — SQLite).
- AWS credentials with `bedrock:InvokeModel` on the configured models, or any other
  Anthropic-compatible endpoint, configured in `.env`.
- `claude` and/or `codex` CLIs, authenticated with their own accounts (KARMAX runs them with its gateway env stripped so they use that auth).
- `wacli` (a separate WhatsApp CLI/daemon) for the WhatsApp channel — optional.

### Configure
```bash
cp .env.example .env                  # Bedrock/AWS or ANTHROPIC_BASE_URL auth, KARMAX_API_TOKEN, etc.
cp karmax.yaml.example karmax.yaml    # models, loops, comms channels, target chat
```

By default the store is a SQLite file under `data_dir/db` — nothing to configure. Point it
at Postgres or MySQL instead with `database.url` in `karmax.yaml` or the `KARMAX_DB_URL` env
var (env wins), e.g. `postgres://user:pass@host:5432/karmax?sslmode=require`.

### Run the daemon
```bash
go build -o karmax ./cmd/karmax
./karmax config validate
./karmax start
```

## CLI = full harness parity
Everything the orchestrator agent can do is also reachable from the `karmax` CLI (it talks to the running daemon's API), so delegated harnesses (Claude Code) and scripts have the same powers as the agent:

```bash
karmax tool list                        # every live tool (built-in + memory/profile + MCP)
karmax tool call <name> [k=v ...]       # invoke ANY tool (or --json '{...}')
karmax memory search "<query>"          # recall long-term memory
karmax memory add "<fact>"              # save a durable fact
karmax notify "<title>" "<body>"        # record a notification (GET /api/notifications; ntfy if set)
karmax send "<target>" "<message>"      # WhatsApp/Slack via the default channel
karmax ask "<prompt>"                   # ask the orchestrator agent itself
karmax loops list|run <name>            # inspect / trigger loops
karmax wloop sign|install|list          # package, verify and install signed WASM loops
karmax cost                             # what the models have consumed, against the budget
karmax status                           # what every loop has actually been doing
```

Every `claude_code.call` delegation is told about this surface automatically, so executors can pull more context or report back to you mid-task.

## Models
Set in `karmax.yaml` (`agents:`) — main Sonnet 4.6, memory/retrieval and summary Haiku 4.5,
with a Haiku fallback. Inference runs on AWS Bedrock via SigV4 (`KARMA_ANTHROPIC_BEDROCK=1`,
`AWS_REGION`), using the *Anthropic* client path rather than a native Bedrock provider — the
native one carries no tool definitions and would silently break every tool call. Model ids are
global inference profiles; the bare id is not invokable on demand. See the table under
[Architecture](#the-orchestrator-is-deliberately-thin) for why each role gets the model it does.

## What the thin build changes

Compared with full KARMAX, this build is smaller and leans harder on Claude Code:

- **Removed:** the companion app (`app/`), the agent fleet and its console (`fleet/`),
  prebuilt releases and their installers (`release.yml`, `packaging/{linux,windows,fleet,console,multi-tenant,bootstrap,desktop}`),
  the X, LinkedIn, Lyzn and Slack connectors (Slack messaging stays), social posting, and the AWS and PostHog
  sources. Proposals are decided through the API (`POST /api/proposals/{id}/decision`).
- **Claude Code as the only brain** (`harness.exclusive`): every turn runs in a Claude Code
  session; a turn it cannot take is parked and retried, and only after
  `harness.api_fallback_after` of unbroken outage do agent turns use
  `KARMAX_FALLBACK_ANTHROPIC_API_KEY`. Outages are announced once per change of state
  (`harness.alert_space`). See [docs/CLAUDE-ONLY-ORCHESTRATOR.md](docs/CLAUDE-ONLY-ORCHESTRATOR.md).
- **Restarts lose nothing:** work is journalled before it starts and resumed after a restart,
  sources publish before marking seen, a stop drains running turns, background delegations
  outlive the daemon, and missed schedules catch up. See [docs/DURABILITY.md](docs/DURABILITY.md).
- **Guidance per turn:** an agent's `system_prompt_file` (a persona file) goes ahead of its
  prompt, and Jev picks which GitLoom `rules/` and which `harness.skills` each turn needs.
- **Memory:** a fixed GitLoom taxonomy, memory loops for Gmail, Calendar, GitHub and meeting
  notes beside Google Chat, and an opt-in daily organiser. See
  [docs/GITLOOM-MEMORY.md](docs/GITLOOM-MEMORY.md#the-taxonomy).
- **Google Meet:** the assistant can join internal meetings from its calendar, answer when
  addressed, and email notes afterwards (`org`, `meet`, and a `gmeet` voice provider; the
  browser-side meet helper is not part of KARMAX). See [docs/VOICE.md](docs/VOICE.md).
- **Google Chat:** replies to a direct message are posted unthreaded.

## Security
- Secrets live in `.env` (gitignored); `karmax.yaml` is gitignored too — commit only the `.example` templates.
- Set `KARMAX_API_TOKEN` to require auth on the API.
- Outward/irreversible actions are gated by the approval inbox.
