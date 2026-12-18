# Durability: what survives a daemon restart

The daemon restarts often: every deploy that changes daemon code, a crash with
launchd's KeepAlive respawn, `launchctl kickstart -k`, a reboot. This page says
what each kind of work does across a restart, what guarantees it, and what
still does not hold.

Short version: **work is journalled before it starts and resumed after a
restart; nothing is acked before it is durable; a deploy waits for a meeting
to end and for running turns to finish; a stop drains running turns.** The
remaining gaps are listed at the end.

## Stopping: the drain

| Step | What happens |
|---|---|
| SIGTERM (launchd stop, kickstart -k, deploy) | `cmd/karmax` cancels the root context. Turns do **not** run under it. |
| Drain (`KARMAX_SHUTDOWN_DRAIN`, default 40s) | Agents stop starting new turns and wait for the running ones (`agent.Registry.DrainAll`). An event delivered meanwhile keeps its journal row open and is redelivered on the next start. |
| After the drain | The work context ends; a turn still running is cut off, **not** marked failed: its row stays `running`, the next start marks it `interrupted` and redelivers it (`Agent.shuttingDown`). |
| Then | agents stop, harness sessions close (after the agents, so no turn loses its session first), scheduler, comms, MCP, memory, webhooks, API, WASM loops, `wg.Wait()`, and only then the store closes. |
| launchd | `ExitTimeOut` 90s in the LaunchAgent `packaging/macos/install.sh` writes, longer than the drain (launchd's default 20s would SIGKILL mid-drain). A systemd unit wants `TimeoutStopSec` longer than the drain too. |

## Deploying: wait for a safe point

A deployer should not restart the daemon while doing so would cut something
off. The daemon tells it when that is:

`GET /api/busy` (loopback only, counts only): `turns`, `harness_busy`,
`meeting`, `delegations`, `stopping`, `busy`. Wait while `busy` is true (a
meeting can run for hours; running turns usually finish in minutes, and after
a bounded wait the drain and the turn journal take over). Restarts that heal a
daemon that is down or broken need not wait.

`deploy-watch` (`internal/runtime/deploywatch.go`, on when
`KARMAX_DEPLOY_WATCH` names a deploy script) is a compiled-in loop for
continuous deployment: every minute it runs `<script> check`, and when that
answers `action=deploy` it runs `<script> launch <sha>`, which must start the
deploy as a job of its own (it restarts this daemon). The script decides what
"safe" means; `/api/busy` is what it asks.

## Each kind of work

| Work | Persisted where | After a restart |
|---|---|---|
| **Bus events** | `event_log` (SQLite) before any subscriber sees them; per-subscriber offsets | Redelivered from the saved offset; an offset moves only after the handler returns. Dedup by event id. |
| **Agent turns** | `agent_turns`, opened before the event is acked | `running` rows from before this process (`rt.startedAt`, not "now": a turn opened during boot is not run twice) become `interrupted` and are redelivered, up to 3 attempts; asks and chats continue as tasks; a comms turn that already replied is not re-run (`docs/HARNESS-ORCHESTRATOR.md`, "Crash points"). |
| **Parked turns** (Claude Code could not take them) | `agent_turns` `waiting` + `retry_at` | Re-sent every 30s by the exclusive-mode worker. |
| **Tasks** (work longer than a turn) | `tasks`, `deliveries` | Claimed tasks are due at once; results owed are delivered once. |
| **Background delegations** (`claude_code.call background=true`) | `tasks` row `delegated`; the run's output, pid and exit status in `<DataDir>/delegations/<job>.{out,pid,exit}` | The `claude` process **keeps running** through the restart (own process group, output to a file, exit status written by a `/bin/sh` wrapper). The new daemon **adopts** a running one (waits, then announces), **announces** a finished one from its files, and **resumes** (same session) only one that died without recording its end. Never two processes for one job. `delegation.completed` has an id derived from the job, so it is announced once. |
| **Loop runs** (loopkit, WASM) | `loop_runs`, `loop_triggers`, `Step`/`Once` results | Interrupted runs retry (1, 2, 4 min) under the same execution, skipping finished steps; event-triggered runs are replayed from their trigger row unless they already sent something. |
| **Scheduled runs missed while down** | `jobs.last_run` (kept across restarts) | One catch-up run per job whose schedule fired while the daemon was down, 45s after start, 5s apart. Default on for loops, recipes and agent jobs (`catch_up: false` opts out); off for one-off scheduler-tool jobs. So a daily loop runs even if the daemon restarts more often than daily. |
| **Durable timers** (`Kit.After`, `self.remind`) | `timers` | Swept at start and every 10s; derived event id, so a republish is absorbed. |
| **Event sources** (Gmail, Chat, Calendar, Slack, GitHub, signed-out alert) | per-source seen set + cursor | **Publish, then mark seen**, with a deterministic event id (`bus.StableID` of source, account, item, version). A failed publish leaves the item unseen and the cursor unmoved, so it is told next tick; a crash between publish and mark republishes under the same id, which the bus absorbs. |
| **Webhooks / tracker** | bus | The event is recorded before the 200; a failure answers 5xx so the sender retries. A delivery id header (`X-GitHub-Delivery`, GitLab, Atlassian) gives the event a stable id, so retries are one event. |
| **Memory loops** (`gchat-memory`, `gmail-memory`, ...) | `<loop>-cursor` KV | Cursor moves only after a batch is applied, so an interrupted batch is read again. |
| **Proposals** | `proposals` | Pending ones survive and can be decided after a restart. |
| **Harness sessions** | `harness_sessions` | Orphans are reaped at start; the next message resumes the session from its transcript. |
| **Conversation sessions** (`agent:<id>:conv:…`, [CONVERSATIONS.md](CONVERSATIONS.md)) | `harness_sessions` (the conversation → Claude session id mapping), a recap of the last exchanges in KV `harness-conversation-recap` | Each conversation's next message resumes its own transcript. A journalled, parked or interrupted turn is redelivered with its event, which still carries its conversation, so it resumes into the same session. A transcript that cannot be resumed is started over once with the recap. A background delegation's result returns to the conversation that started it (`origin_session`, journalled with the delegation). |

## Meetings

The meet server (the gmeet integration's external helper) is a separate
process. When the daemon starts it (auto-join, `meet.command`), it runs in its
own process group (`detachProcess`), so a daemon restart does not take the
assistant out of the meeting. During the restart
the meeting goes on: the server keeps writing `transcript.md` and reconnects
its voice socket every 3s; what is said in those seconds is transcribed but not
answered.

Notes are written once per meeting, when the meeting is over:

- A conversation that ends while the meet server still reports that meeting
  active (a restart, a dropped socket), or while the daemon is stopping,
  writes **no** notes: half-meeting notes would block the full set.
- `meetNotesSweep` (2 min after start, then every 5 min) finds meetings from
  the last 12h whose notes were never sent (`notes-sent.json` missing; never
  begun, or begun more than 30 min ago and cut off: `notes-started.json`) and
  that are over (not the live meeting; or, with the meet server unreachable,
  a transcript quiet for 5 min), and writes and emails their notes. At most 3
  attempts per meeting. Meetings from before these markers existed are left
  alone.
- A deployer that asks `/api/busy` does not restart during a meeting (above).

## Tests

- Delegations: `internal/tools/builtin/durablerun_test.go` (adopted while
  running, announced from disk when finished while down, resumed when killed,
  files cleaned up), plus the existing `delegation_test.go`.
- Drain and shutdown: `internal/agent/drain_test.go`.
- Conversation sessions: `internal/runtime/conversations_test.go` (resumed
  after a restart, after the cap closed one, recap when the transcript is
  gone), `internal/harness/conversations_test.go`, and
  `internal/tools/builtin/delegation_conversation_test.go`.
- Boot double run: `TestBootResumesOnlyTurnsFromBeforeThisProcess`.
- Meeting notes: `internal/runtime/meetrecover_test.go`.
- Catch-up: `internal/scheduler/catchup_test.go`.
- Sources, tracker, webhooks: `durable_test.go` in `internal/sources/{gmail,gchat,gcal,slack}`,
  `internal/tracker`, `internal/webhook`; `googlesource_durable_test.go`.
- Deploy watch: `internal/runtime/deploywatch_test.go`.

## Known gaps

- **A turn cut off after the drain is replayed whole.** Comms turns that
  already replied are not re-run, but other side effects of a half-done turn
  (an email, a comment, a job) can happen twice. Long harness turns (minutes)
  outlast the 40s drain; a deployer that waits on `/api/busy` is what
  normally avoids cutting them.
- **Recipes** are outside the loop retry and resume machinery: a recipe run
  cut off mid-way is not retried, an event-triggered recipe run has no trigger
  row to replay, and an `await` in a recipe does not resume.
- **A scheduled tick** is acked when its run is handed to a goroutine, before
  the run is recorded: a crash in that instant drops the tick (the next one,
  or a catch-up, runs).
- **An approved proposal** whose action was running when the daemon died stays
  `approved` and is not re-run (re-running could repeat its effect).
- **Push notifications** are sent once with no retry; the WhatsApp mirror is
  in memory.
- **Harness late output** (a turn's result after its caller gave up) is held in
  memory; `ReapOrphans` kills the recorded pid, not its group.
- **Delegation resumes** have no attempt limit, and a resumed delegation uses
  the default 10-minute CLI timeout, not the original call's.
- **Parked turns** are only re-sent while exclusive mode is on.
- **A conversation's recap** holds only exchanges completed since this
  change, shortened to 600 characters a side. A conversation that loses its
  transcript before any exchange was kept starts over with no history.
- **Freshness windows**: after downtime, chat events older than 15 min and
  other events older than 24h are dropped by the router on purpose.
- **Webhooks without a delivery id** get random ids, so a sender's retry is a
  second event.
- **Catch-up on the first start after upgrading**: existing jobs have no saved
  `last_run`, so every loop older than its interval runs once, staggered.
