# Claude Code as the only brain

Status: building, 2026-09-07. Supersedes the "API path as fallback" arrangement
in HARNESS-ORCHESTRATOR.md. That document's supervisor, protocol and session
model still hold; this one changes what sits on top of them.

## Why

Three days of the local daemon on Azure gpt-5, measured:

| what | count |
|---|---|
| turns killed by a 429 with the "fallback" being the same deployment | 8 |
| turns that ran out of tool passes and answered nothing | 101 |
| operator messages dropped as stale after a 15-minute outage | every one older than 15m |
| harness declined a turn and had no fallback wired | every trip |

The operator's instruction: Claude Code for everything, tiered by model so the
subscription window is not burned on classification; the CLI able to open
sessions with a chosen model, context and prompt; events and loops that survive
a crash and a quota pause; and a task, once given, owned to completion with the
operator kept informed.

## The tiers

Every model call in the daemon goes through a harness *kind*. A kind names a
model, an effort level and a priority class:

| kind | model | effort | priority | used by |
|---|---|---|---|---|
| `classify` | haiku | low | background | loop gateway, wa-monitor triage, review judge |
| `summarize` | haiku | low | background | compaction, chat summaries, memory merge, cleanup |
| `retrieve` | haiku | low | background | memory retrieval sub-agent |
| `chat` | sonnet | medium | operator | `karmax ask`, voice |
| `agent` | sonnet | medium | operator | the orchestrator's own session |
| `task` | opus | high | background | delegated coding / research, ephemeral |
| `deep` | fable | high | background | explicitly requested hard work |

`--model` on the CLI overrides the kind's model for that session.

## Quota

The breaker reads the account's own windows from every turn. Two shares:

- `operator_share` (default 0.85): operator-priority kinds run until the window
  is nearly gone. A message from the operator *is* the operator using their
  quota.
- `window_share` (default 0.4): background kinds stop here, leaving the rest for
  the operator's interactive sessions and for answering them.

Where the quota goes, and what stops it going:

- The agent's persona goes in `--append-system-prompt` at spawn — once per
  process, not once per turn.
- The per-turn context (clock, profile, open reviews, sessions, channels,
  recent actions) is sent as a delta: a section goes only when its content
  changed since this session last saw it.
- No pre-turn memory retrieval sub-agent on the harness path. The session runs
  `karmax memory search` itself when it needs to, and is told so.
- The task keeper backs off: 10m, 20m, 40m … 4h between nudges.
- `brain-monitor` reads the breaker and the last successful turn instead of
  spending a turn to ask "are you there".

## When the window is gone (`harness.exclusive: true`)

Nothing falls back to a metered API. Instead:

- An agent turn the breaker declines is **parked**: the turn row goes to
  `waiting` with `retry_at` set to the window's reset. The retry worker
  redelivers it when the time comes. The operator is told once per pause —
  "out of Claude quota until HH:MM, N messages queued" — and once on resume.
- A loop that needs the model returns `loopkit.ErrQuotaPaused{ResetsAt}`. The
  run is rescheduled for that time without burning a retry attempt.
- Operator messages stay fresh for 24 hours, not 15 minutes. A message sent
  while the daemon was down is answered when it comes back, not discarded.

## Tasks

A task is a unit of work the operator handed over that may take more than one
turn. The agent opens one (`task.open`) before starting anything non-trivial,
notes progress (`task.update`), and closes it (`task.done`). A `task-keeper` loop
nudges the agent's session on every open task whose check time has come, and
posts a status line to the channel the task came from whenever its state
changes or an hour has passed. Blocked tasks say what they are blocked on;
failed tasks are reported, not retried forever.

Rows in `tasks`; survives restarts by construction.

## Amendment (2026-12-12): what is implemented, and a delayed fallback

`harness.exclusive: true` is implemented. Where it differs from the design
above, this section wins.

**Every session on Claude Code.** `karmahelper.SetExclusive` is the single
choke point every model session is built through. A session whose kind is not
an *API kind* is moved to the `claude-code` provider whatever it was
configured with, and its non-Claude-Code fallback models are dropped. Its kind
still picks the harness kind (`sessionHarnessKinds` in
`internal/runtime/claudecode.go`), and so the model:

| session kind | harness kind | tier in the table above |
|---|---|---|
| `loop-gateway`, `gateway`, `review` | `gateway` | classify |
| `summary`, `loop-summarize`, `memory-merge`, `cleanup` | `summary` | summarize |
| `memory` | `memory` | retrieve |
| `main`, `agent-aux`, `subagent` | `chat` | chat |
| the agent's own turns | `agent` (or the agent's `harness_kind`) | agent |
| chat-memory extraction | `extract` | (sonnet, ephemeral) |

A harness kind that is not configured runs on `harness.cheap_model` (haiku).
The runtime also rewrites the agents' `provider`, `memory_model` and
`summary_model` to `claude-code` at startup, so nothing is even built for an
API. The *API kinds* are `voice` (calls, always allowed: a call cannot wait on
a harness), `api-fallback` and `extract` (both only during a declared fallback
period, below). Every API call asks the policy first, `AskDirect` included.

**Parking.** An agent turn the harness declines or fails without having acted
is returned as `agent.ParkedError{RetryAt}`. The agent writes the turn row as
`waiting` with `retry_at` (column added by migration 045), and does not report
it as a failure or count it toward a restart. A runtime worker redelivers due
turns every 30 seconds, including ones parked before a restart, and abandons a
turn more than 24 hours old (the operator is notified). `retry_at` is the
quota window's reset when the account named one, else two minutes, and never
later than the moment the fallback would engage. A turn that acted before the
harness failed is reported, as before, and never parked or rerun. A
synchronous request (`karmax ask`, `/api/chat`) cannot be parked, because its
caller is waiting: it fails with the same "Claude Code unavailable until
HH:MM" text.

**Delayed API fallback** (replaces "nothing falls back to a metered API"). With
`harness.api_fallback_after` set (for example `30m`; empty or `0` means never), once
the harness has been **continuously** unavailable that long, queued and new
agent turns may run on the Anthropic API until a harness turn succeeds again.
`internal/harnessgate` keeps the outage clock. A refusal, or a harness that
cannot start or keep a session, starts it; a busy or slow turn does not; any
successful harness call, from an agent or any other session, ends it. A quota
refusal whose window resets sooner than `api_fallback_after` is waited out,
not bridged. Agent turns still try the harness first, so recovery is noticed
on the next turn.

- The fallback key is read only from `KARMAX_FALLBACK_ANTHROPIC_API_KEY`. It is
  never `ANTHROPIC_API_KEY`, and `ai.providers.anthropic.api_key` must be empty
  in exclusive mode (validated). The fallback brain is an API session built with
  the agent's own tools and prompt and a key of its own
  (`SessionConfig.AnthropicAPIKey`); the key never enters the process
  environment.
- `harnessEnviron` strips every `*ANTHROPIC*_KEY/_TOKEN` and
  `*BEDROCK*_KEY/_TOKEN` variable from Claude Code sessions, including the
  fallback, call and memory keys.
- Chat-memory extraction never borrows the call key
  (`KARMAX_VOICE_ANTHROPIC_API_KEY`), in any mode. In exclusive mode it runs on
  the harness, and on the API with the fallback key only during a declared
  fallback period.

**Telling the operators.** One message per change of state: (a) the outage
has lasted `alert_after` (default 10m): "Claude Code unavailable since HH:MM
(reason); N turn(s) waiting"; (b) the API fallback engaged; (c) recovery, with
the duration and the number of turns the API served. Each goes to the app
notification feed and, when `harness.alert_space` is set, to that Google Chat
space through `gchat.send`, signed with `harness.alert_signature`. An outage
that ends before it was announced is not announced at all.

**Not done yet.** Loops do not return `loopkit.ErrQuotaPaused`: a loop whose
model call fails during an outage fails, and the loop retry worker retries it
as before. Operator messages from comms channels still pass the 15-minute
freshness check on first delivery; once parked, they are redelivered for up to
24 hours.

The startup log and `karmax doctor` state the mode in one line,
`brain: Claude Code only (exclusive); API: voice only`, followed by the
fallback policy.

## Amendment (2026-12-18): one session per conversation

The orchestrator's own session (`agent` in the tier table) is now one
session per conversation. A turn for an event that belongs to a conversation
(a chat, a mail thread, an issue, a call) runs in
`agent:<id>:conv:<channel>:<id>`, with the same kind, prompt, tools and
directory as `agent:<id>`. Events that belong to no conversation (jobs,
loops, alarms) still use `agent:<id>`. The details, limits and keys are in
[CONVERSATIONS.md](CONVERSATIONS.md).

How this interacts with the rest of this document:

- **Exclusive mode and the fallback** are unchanged. The gate is per agent,
  not per session, and a conversation's turn the harness declines is parked
  exactly as before. When it is redelivered, it comes back to the same
  conversation's session, because the parked event still carries its
  conversation.
- **Quota.** Each conversation session pays its own cold start, so the cap
  matters: `harness.conversations.max_live` (default 4) bounds conversation
  sessions running and conversation turns in flight. A closed conversation
  is resumed rather than started over, so idling one out costs a respawn, not
  its context.
- **Persona once per process** still holds: `--append-system-prompt` is sent
  at spawn and on each resume of a conversation's session.
