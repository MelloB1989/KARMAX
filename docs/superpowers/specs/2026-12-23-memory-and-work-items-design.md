# Memory and work items (design, 2026-12-23, revised 2026-12-24 for use by an organisation)

GitLoom is the one record of lasting memory. Live work is decided in KARMAX and copied to GitLoom within seconds, so an
outage never stops work. Code gives both to every Claude session. Everything new starts off.

**Words.** The *operator* is the person KARMAX works for. An *item* is one piece of work; its *owner* is whoever is
doing it. A *boundary* is one company, or the operator's private life. *Facts* (same PR, alarm, thread, task) are
decided by code, *judgements* by the decision model through `rt.decide`.

**Base.** `3ce9145c`: main plus `bus.Conversation`.

## 1. The record

|Kind|Master|Ends by|
|---|---|---|
|Memory: outlives the work|a GitLoom namespace per boundary, `<root>-<boundary>`, plus `<root>-shared` for the operator's rules and preferences|correction, forget|
|Live state|KARMAX's tables, copied to GitLoom `/v1/state` in `<root>-state`|closing, expiry|

Only the KARMAX daemon calls `/v1/state`.

### 1.1 GitLoom `/v1/state`

From `spike/hot-state`, in GitLoom's DynamoDB table, which is backed up.

|Call|Behaviour|
|---|---|
|`PUT /v1/state/{key}?if_version=N`|0 creates, N replaces version N; required (428 without). Body `{boundary, value, expires_at, purge_after}`|
|`GET /v1/state/{key}`|consistent; never an expired row|
|`GET /v1/state?prefix=&after=&limit=`|100 rows, at most 1,000|

- **Key:** `<boundary>/<kind>/<id>`, up to 256 characters. Its first segment, the request body's boundary and the stored row's must be equal, else 409
  `boundary_mismatch`.
- **Conflict:** 409 `conflict` with the current row. A secret in the value: 422.
- **Missing key:** 404 `state_not_found`. Any other 404 means an older GitLoom: copying waits, probed hourly.
- **Expiry:** `expires_at`, a time or `null`, is required and only hides a row. Only `purge_after` removes one.
- **Limits:** 32 KB values; own handler instances (`GITLOOM_STATE_INSTANCES`, 2); no quota or request log. Off without
  `GITLOOM_STATE=1`.
- **Search log:** keeps 120 characters of each query for 14 days; with `GITLOOM_LOG_QUERIES=0`, only the length.

### 1.2 Rows

```json
{"v":1, "id":"w_<ulid>", "rev":1, "boundary":"", "audience":"operator", "kind":"work|alarm|fault",
 "title":"one line, no message text", "status":"open", "severity":"", "count":0, "epoch":3,
 "owner":{"kind":"orchestrator|loop|task|fleet|operator","sessions":[],"since":0,"lease_until":0,
  "how":"taken|inferred","held":false},
 "helpers":[{"session":"","role":""}], "watching":[],
 "refs":[{"kind":"pr|alarm|thread|task|event|branch","key":"","how":"fact|judged|confirmed"}],
 "related":[{"item":"","p":0.0}], "not_same":[], "joined_into":"",
 "next_step":"", "waiting_for":"", "outcome":"", "summary":"",
 "gone_when":{"check":"","quiet_s":0,"successes":0},
 "last_event":{"ref":"","at":0,"what":""}, "write_id":""}
```

- **Item** `<b>/item/<id>`: never expires. `next_step` and `outcome` 300 characters, `summary` 2,000; event text is
  never copied.
- **Ref** `<b>/ref/<kind>/<hash of key>` → item id, unique. A branch ref needs the repository the command ran in and a
  branch that isn't default, protected or detached; if unsure, none.
- **Note** `<b>/note/<id>`: a fact with an expiry, 2,000 characters, purged 7 days after.
- **Session** `<b>/session/<id>`: kind, directory, remote, branch, head, items; expires after 7 quiet days.
- **Map** `shared/map/<hash>`: `{ref, boundary}`. The ref is an account, repository owner, chat or directory.
- **Audience:** `operator` (also when unknown), or the chat a row came from.

### 1.3 Boundaries

- **An event's boundary is where it arrived:** its chat, else its account. If the source's own object *is* the event (a
  GitHub notification, an alarm), the object's owner comes first. Two answers at one level mean unknown.
- **A mentioned object never sets a boundary.** If its boundary is unknown or not the arrival's, the mention is ignored:
  no join, link or shared text.
- **A session's** comes from the directory and remote of each hook call.
- **Unknown** gets `island-<hash>`: from the object's owner when the object is the event (no account in it, so one PR seen by
  several logins is one island), else from its chat, else its account. Islands never merge.
- **The map** is private, set with `karmax work map set|list|unmapped`; a model may only propose. Mapping an island
  recreates its open items and copies its memories; it stays searchable until the copy is confirmed.

### 1.4 States

|From|To|When|
|---|---|---|
|new|`open`|an event, claim or fault matches no item|
|`open`|`active`|claimed|
|`active`|`blocked`, and back|waiting; `waiting_for` required|
|any of these|`done`|outcome recorded, by fact (PR merged) or by its owner; alarms and faults must also pass `gone_when`|
|any of these|`dropped`|judged that nothing is owed, or joined to another item|
|`done`|`folding`, `folded`|section 5; a crashed fold returns to `done` after 10 min|
|`done`, `folded`, `dropped`|`open`|the same ref returns within 14 days; later, a new linked item|

After 14 quiet days an item is judged finished, dropped or unsure (stays open, reported). Only `folded` and `dropped`
set `purge_after`, 30 days ahead.

### 1.5 Copying to GitLoom

KARMAX tables: `work_items`, `work_refs`, `work_notes`, `work_events` (event id → item, how matched, probability,
delivery), `work_receipts`, `work_routes` (shadow log: ids and probabilities only), `state_outbox`.

- Nothing waits for GitLoom: a sender posts the newest `rev` of each changed key. Retries start at 2 s and double to 5
  min. One hour stuck is a fault.
- At start, after an outage and daily, both sides are compared: the higher `rev` wins, then the later write. This covers
  restores and a lost database.
- **Refused for good** (400, 413, 422, `boundary_mismatch`; memories too): the filter runs once more, then the row goes
  to a visible quarantine and blocks nothing else.

## 2. Which item an event belongs to

Facts resolve inline. Judgement runs on the lane's worker, after screening and before the turn or loop run. An event
that both the agent router and a loop get is resolved once; the second waits up to 8 s.

1. **Boundary gate.** Merge only within one chat, or when both boundaries are known and equal.
2. **Facts.** A known ref joins its item. If several match, join the most recent and link the rest. Never fuse items.
   Not facts: a calendar series (its occurrence is one), the same sender repeating a long text, `name#12` without a
   repository. A quoted message is a fact for 6 hours, then a hint. In the edge cases, loose facts in code made five of
   the six wrong joins, the model one.
3. **System objects with different ids** are different items; the model isn't asked.
4. **Shortlist** 12 open items in the boundary by words, recency in the chat and embeddings when available, in a fixed
   order: another order changed 12% of decisions. With the cuts below, 12 finds more than 6; without embeddings recall
   fell from 83% to 80%.
5. **One `rt.decide` call per event**, 6 s limit: a choice, "which item, or new", plus a yes/no question per item. Only
   the chosen item's own `Answer.Noul` counts:

|Value|Result|
|---|---|
|≥ 0.84|join|
|≥ 0.70, and the item holds the message just before this one in the same chat, at most 2 min earlier|join|
|within 0.04 of the cut that applies|ask twice more, take the median|
|0.50 to the cut|new item with a visible "possibly related" link|
|< 0.50|new item|
|error, timeout|new item, asked again when the model returns if nothing was done on it|

- **Every other item at 0.86 or more is linked**, so a message about two things reaches both.
- **A decision is stored with its event** and reused for every retry, crash and replay: 5 to 6% of identical requests
  cross a cut within five runs. Old events are never routed again in bulk; `join` and `split` change the past.
- **An alarm, a renamed repository or a PR that replaces another** opens its own item and asks for a link, not a join.
- **New items** are created one at a time per boundary, after asking about any that appeared since the shortlist.
- **A judged ref is not a fact** until a person, the owner or a second independent fact confirms it.
- **Version pin.** `KARMAX_WORK_MODEL` holds the tuned version, `jev-1.14.0`. If `Decision.Model` differs, routing
  returns to shadow and a fault opens.
- **Logins.** A PR's or issue's ref is its repository and number, without the login: one item however many of the operator's
  logins see it. The item acts as the login mapped to that repository's boundary.
- **Repair.** `karmax work join <new> <old>` drops the new item and moves its refs. `karmax work split <item> --event
  <id>` moves the event, the ref it brought and all that came through it, and records `not_same`, which routing obeys.

**Repeating alarms.** One item per `Condition`. Turns run on opening, on a severity change, and on closing after 60
clear minutes; a critical alarm still firing gets one every 6 h. Repeats are still screened, so an OK clears its page.

**Fleet status.** Only questions, failures and completion start a turn.

**Evidence.** Tuned on one week of real messages, tested on a later one it had not seen: 239 of 249 joins right, 1
clearly wrong, 70% of follow-ups found (55% before tuning). A model was the judge. Joining across channels is not
proven: 14 of 577 follow-ups needed it. Long chat items drift from topic to topic, so a chat item is a conversation, not
one piece of work; closing it after a quiet gap or 12 messages is to be measured in shadow.

**Shadow** only logs. `karmax work shadow review` lets a person mark the joins.

## 3. One turn for a burst

A *lane* is what must run in order: the event's conversation and account, else its `Condition` or fleet task, else the
event alone. The agent mailbox uses it, and the rest of this section applies, only when `KARMAX_COALESCE` is set.

- **`KARMAX_COALESCE=0s`:** a turn takes everything screened and waiting in its lane.
- **`5s`:** also waits for 5 quiet seconds, at most 20 s in all. The operator's messages and urgent events skip it.
- **`KARMAX_COALESCE_LOOPS=15s`:** the same per chat in loops, at most 60 s.
- **Queue.** Lanes wait in KARMAX. When the session is free, the operator's runs next, then urgent, then oldest; 10 min
  of waiting makes a lane urgent. Waiting never sends it to another model.
- **Storms.** One turn takes all waiting alarm openings from one source, account and boundary; items stay separate.
- **Size:** 20 events in full, then one line each. None is refused.
- **Crash.** `turn_batches` keeps each batch's event ids. `turn_sends` records a send's batch, chat and thread before it
  goes and after. A restart redelivers the batch with what was, or may have been, sent. That adds Google Chat, mail and
  GitHub to today's check, but not sends from a shell.

## 4. One owner

**Claims** are one local transaction on `epoch`; losers learn who won. The first owner is whoever handles that event
today. From then on:

|Owner|A new event goes to|
|---|---|
|Orchestrator|its next turn|
|Loop|its queue|
|Task|its progress (`appendTaskProgress`), read next round; a waiting task is woken|
|Fleet agent, lead|fleetd's `Followup`; the desk's `Tell`|
|Operator|their next prompt; urgent ones also page|

If delivery is unconfirmed after 5 min, the orchestrator gets the event. Otherwise a non-owner gets a turn only when the
event is urgent, the operator is speaking, or a person can't wait for the owner (judged). It may reply or page, not do
the work.

**Epoch** rises only when the owner changes. Task and fleet results, KARMAX sends, `task.create`, hand-offs and fleet
`Run` carry it. A stale result isn't sent; the current owner gets it as an event. Shell commands can't be fenced.

|Owner|Lease|On expiry|
|---|---|---|
|Orchestrator turn, loop run|10 min, renewed while running|redeliver once|
|Task, fleet agent, lead|30 min, renewed by activity|if alive, keeps it; if dead, the orchestrator takes over|
|Operator, taken|2 h from the last prompt in any of their sessions|held: it stays theirs|
|Operator, inferred|the same|back to the orchestrator, or held if changes are unpushed|

If fleetd is unreachable, its leases extend up to an hour. Three dead owners block the item and tell the operator.

**The operator takes over** with `karmax work take <id>` or by saying so (judged). It is inferred when they commit, push
or change the PR on the item's branch ref, or name its PR or issue in a commit. Viewing only adds them to `watching`.
`/clear`, a resume or a second terminal keeps the claim, which beats any machine's. The previous owner is told to stop
and writes `summary`.

**Outside hooks,** a PR head by one of the operator's logins that no KARMAX or fleet session is known to have made
pauses machine work and asks them; the owner stays. A push with no PR stays unseen.

**Held.** KARMAX asks them after 12 h, and again when something urgent or a waiting person arrives. `karmax work give
<id>` returns the item.

**Others** may continue with a recorded reason. If KARMAX doesn't answer in 2 s, work proceeds on a provisional claim,
spooled for replay.

## 5. Writing memory

**Outbox.** `Manager.Write` stores to `memory_outbox`. A sender posts at most 2 a minute, live facts first. "Saved"
means an exact read shows it; until then recall overlays the pending copy. Retries: 1, 5, 30 min, then hourly; an hour
is a fault.

**Tags.** Every write carries its audience, item, repository, PR and people; the per-turn token brings them, and a
send's batch, into `karmax tool call`. Its boundary is the item's, else the arrival's, else an island.

**Secrets.** One filter in `internal/safety` masks known values and token and password shapes in memory, state,
outboxes, spool, packs, decision requests and searches. Ids and commit hashes skip only the "long random string" rule.
fleetd masks its vault's values; GitLoom repeats the shape check.

**Expiry.** `memory.ingest` with an expiry writes a note. `memory.retrieve` and `memory.forget` cover notes.

**Capture.** A new `chatmemory.Source` over `sessionconsult.List` (raised to 200 sessions, 72 h) runs every 20 min on
operator sessions that ended or sat idle 15: at most 5 facts a pause, never the prompts. A session that crossed
boundaries is extracted per stretch; an unclear fact is filed as unknown. Each Claude auto-memory file is one memory,
found by tag: a changed file replaces its text, a deleted one is forgotten.

**Folding.** On `done`, after 10 quiet minutes, the model decides if anything lasts. If not, the item is `folded` with
no memory. If so, KARMAX claims `folding`, writes one memory tagged `work:<id>`, and marks `folded` after an exact read.
At most one a minute.

**What a memory is.** One value of one question about one subject ("staging host of X"), behind `KARMAX_MEMORY_FACTS`.
A simulated company (25 people, 90 days, 400 unseen questions, its own simple search) had the right fact in the prompt
for 40% of questions without these rules and 95% with them; the store was 162 KB and 20 KB. A copy of a real store, with
955 real changes replayed, gave a warning: merging texts or overwriting old facts found the right one less often than
today (71% and 62%, against 81%), though it showed fewer outdated ones (36% for merging, against 68%). So facts are
never merged or overwritten, and the switch stays off until these rules find at least as much as today on that copy.

1. One file for one value, with its own search cues: the question it answers in two or three wordings. Texts never merge. The subject is a person by identity, not by name.
2. The audience is the people who were told, not the chat. Someone who has left gets nothing.
3. A new value ends the old one: it keeps an end date and shows only as "earlier". Marks on the old value (`supersedes`)
   were measured and dropped: the search for the newest note (`KARMAX_MEMORY_FIND`) takes their place. Only a slip
   corrected within a day is forgotten.
4. Order is by when a thing was said, not when it arrived.
5. Said again: widen the audience, write nothing. An ended value said again within two weeks is old talk; later, it is
   current again.
6. Two people's plain statements that differ within a week are a dispute, shown as unsettled. Only a change or a
   correction settles it. An outsider's word never ends or settles anything.
7. A joke is dropped. A plan is kept 30 days as "not decided". What ends on a date carries that date and
   is filed under `incidents/`: GitLoom drops an end date anywhere else. What lasts is folded into a fact before it ends.
8. A loop's log is not a memory. A nickname with one meaning is swapped for the real name
   before a search; GitLoom's vocabulary and guessed tag filters gave no gain or did harm.
9. Shown: one line for each question, what is so now, then what was, with dates. What the question names comes first. A
   long text is cut around the match, not at its start: only together with rule 2, since alone it showed more that the
   reader may not see. A question about the past also searches with "used to".
10. A how-to is a GitLoom skill: name, when to use it, steps, three example requests. It is searched on its own, only
   before a task (`KARMAX_MEMORY_SKILLS`). On the real notes the right one was found in 77% of cases, against 58%.

**Search.** `memory.retrieve`, `karmax memory search` and fleet recall take the boundary from the caller's item or
directory and search it plus `shared`. fleetd stops querying GitLoom directly. The operator's own chat may see all,
labelled.

**Existing memories** are copied and tagged where the source account is recorded, or the operator confirms a suggestion.
The rest are for the operator's own chat only. `KARMAX_MEMORY_SCOPES` goes from shadow to on when 95% of a week's recall
hits would stay visible.

## 6. What every session is given

`POST /api/work/pack` returns at most 9,000 characters from keyed reads, never ranked search:

|Part|Cap|
|---|---|
|1. Boundary, "as of", degraded or not|300|
|2. The operator's rules, pinned memories|2,200|
|3. This session's item: owner, summary, last 10 event lines|2,500|
|4. Other open items and owners: same repository or chat, then urgent, then recent; how many were left out|1,800|
|5. Live notes|1,000|
|6. Newest memories tagged with this item, PR, repository or its people|1,200|

**A session that answers someone else** gets its own chat's item, and only notes and memories with that chat as
audience. An item fed by several chats shows only this chat's events, status and owner.

|Session|Delivered by|
|---|---|
|Orchestrator|turn context, for that turn's item|
|KARMAX task, loop session|round prompt; a `compact` hook in the harness settings|
|Fleet agent, operator's tasks only|the brief in `Run`; hooks in the agent image|
|Project lead|`leadBrief`; hooks in its own user's settings|
|Desk, plain terminal|user-level Claude hooks only|
|SDK one-shots, consult forks|nothing (exempt)|

|Hook|Does|Exits by itself after|
|---|---|---|
|`SessionStart`, all sources|full pack|2 s|
|`UserPromptSubmit`|the pack if missed or the boundary changed; changes (800 ms); up to 5 labelled search hits, if in time|2 s|
|`PostToolUse`, git and `gh` only|reports commits, pushes and PR changes, confirmed from git|1 s|
|`Stop`, `SessionEnd`|heartbeat; end marker to the spool|1 s|

- Claude discards a cancelled hook's output, so its limit is set 1 s above ours. A change counts as given only when the
  next hook call confirms it.
- After a failure, hooks skip KARMAX for 60 s, noted in the OS runtime directory.
- Searches send filtered keywords, not the prompt.
- `karmax work hooks install|remove` edits user settings and keeps a backup. Hooks run `karmax work hook <event>`,
  always exit 0, and skip programmatic and KARMAX's own sessions.

**Receipts** record session, hash and state. A live session without one is a fault.

**When memory is down**, the session still starts.

- GitLoom: the pack uses cached memories, headed "MEMORY DEGRADED since 14:02; this is from 13:58. Do not assume there
  is no history."
- KARMAX: the hook prints that boundary's last cached pack, with its age.

**Instructions**, only under `KARMAX_WORK`: the `karmax` and `fleet-memory` skills, the agent and shared briefs and the
orchestrator template say to put progress on the item, with `karmax work show|take|note|done|give`. Contradictions
between them are fixed; those in the operator's own files are listed.

## 7. Looking after itself

**Instruments first.** On without a switch: harness errors show `ev.Result`, request tasks take the person's words as
title. Added: `recipe.write` action `test`, which waits for the result; `proposal.list`; and counts of recipes, errors,
stuck writes and missing receipts in `karmax status`.

**Faults are items** in boundary `self`. Every 10 min a check groups errors, failed runs, dead letters and failed turns
by source file and message template. The model judges whether each is real, whose, and how urgent.

- Only the checker writes `gone_when` and closes a fault: silence (24 h, or three times the usual gap) and 3 later
  successes on that path. A return reopens it.
- If the message was removed, reworded or lowered in level, silence proves nothing; a probe must pass.
- A new fault in a file the fix touched is linked and inherits its attempts.

**Prompt**, appended by `harnessAgentPrompt` only under `KARMAX_SELFCHECK`, even with no system prompt configured:

> **You maintain yourself.** Faults in KARMAX, its loops, config and memory are your work, not news for the operator.
> Your pack lists them. Take the most harmful one, find the cause before changing anything, and fix the cause, never the
> message. A checker closes the item, not you; never say fixed while it is open.
>
> When you do something by hand a third time, or nothing watches a source that matters, build a loop. Say what it is
> for and how you will know it works. Dry-run it, watch its first three runs, and remove it if it earns nothing in two
> weeks.
>
> Before you start work, look at its item. If someone owns it, help or leave it. If the operator has it, stay out until
> they give it back.
>
> Change recipes and config yourself; the last version is kept. For code, give a fleet agent the evidence and a failing
> test, and have another review it. Decide, act, then report in one line. Ask first only for: spending, new access, a new
> kind of message to other people, deleting what cannot be rebuilt, the company map, or these limits. After three failed
> attempts, say so and stop.

- **Recipes and config** keep the previous version, restored if any of a recipe's first three runs fails.
- **Code:** `karmax-ship`, outside the daemon, tests on a build host, probes, drains the outboxes (or exports what is
  left), waits for running turns, swaps, and watches for 10 min. Any failure restores the old binary.
- **`karmax probe`** migrates a database copy, checks the config and serves the API, nothing else, with its own data
  directory and install id, a fake GitLoom, no credentials and no network.
- **Limits:** one self-change at a time, three ships a day; two rollbacks in a day freeze shipping and tell the
  operator. It must not change its checker, limits, switches, secret filter or map. Until a broken binary passes the
  drill, it changes only recipes, config and branches.
- **These are rules, not walls:** it has a shell as the same user. A timer outside the daemon tells the operator when
  the binary, switches, filter or map change with no record.

## 8. Switches and failures

The daemon's environment; unset means off.

|Switch|Values|
|---|---|
|`KARMAX_WORK`, `KARMAX_MEMORY_SCOPES`|`shadow`, `on`|
|`KARMAX_WORK_SOURCES`|sources routed live; others stay in shadow|
|`KARMAX_WORK_MODEL`|tuned version; unset keeps shadow|
|`KARMAX_COALESCE`, `KARMAX_COALESCE_LOOPS`|a duration|
|`KARMAX_WORK_CLAIMS`, `KARMAX_MEMORY_FACTS`, `KARMAX_MEMORY_OUTBOX`, `KARMAX_MEMORY_PACK`, `KARMAX_MEMORY_CAPTURE`, `KARMAX_SELFCHECK`, `KARMAX_SELFSHIP`|`1`|
|`KARMAX_SCOPED_SESSIONS`|`1`: an orchestrator session per boundary|

fleetd and hooks ask `GET /api/work/status` and keep the last clear answer. **Off** means KARMAX says so, or never said
otherwise: today's behaviour. Errors or silence after "on" mean **degraded**: cached pack, visible warning.

**A failed write never stops reads.** A pack goes out without its receipt; an event that can't be recorded takes today's
route. The degraded alert needs no database. Switching off flushes the outboxes first.

**API**, behind today's token:
`/api/work/status|pack|items|items/{id}|claim|release|done|note|join|split|heartbeat|recall`. Tools, only when
`KARMAX_WORK` is set: `work.list|show|claim|update|done|note|join|split`.

**The fork.** No new recipes, default loops or config-type fields; no reuse of `retry_at` or `waiting`; no fixed memory
paths; model calls through `karmahelper`. Before landing: trial merge, the fork's full CI, new-old-new binaries on a
copied database, sync and deploy paused.

## 9. Build

|Track|Repo|Owns|Depends on|Measure|
|---|---|---|---|---|
|A. Instruments|KARMAX|`internal/harness/session.go`, `builtin/recipe.go`, `proposaltool.go`, `loophost.go`, `requests.go`, status command|none|a failing recipe reports failure; Chat triggers never run, re-counted on the base: 33 → 0|
|B. State table|GitLoom, branch `feat/state` from `c45c03c`, never main|`cloud/store/state.go`, `cloud/lambda/api/state.go`, search log, gateway, Go SDK, OpenAPI|none|under constant archive rewrites: 0 acknowledged writes lost, backlog clear 60 s after|
|C. Work core|KARMAX|`internal/work/`, `store/work_store.go`, `store/migrations_work.go`, `internal/api/work.go`, `cmd/karmax/work_cmd.go`|B's contract; a fake server first|50 claims, 1 winner; planted cross-boundary merges, links included: 0; packs served on a full disk|
|D. Lanes|KARMAX|`agent/mailbox.go`, `agent/agent.go`, `agent/lanes.go`, `harness/supervisor.go`, `store/migrations_lanes.go`, `loopqueue.go`|M's first slice: without a conversation, a WhatsApp message would lose its lane|same week replayed: ≥ 11% fewer turns at 0 s, 13% at 5 s; with 500 alarms waiting, the operator is next; crash tests: 0 events lost, 0 answered twice|
|E. Routing|KARMAX|`internal/workroute/`, `workhost.go`, `runtime.go`, `reflexhost.go`, `looprun.go`|C, M's first slice|a person checks 200 shadow joins: 0 across companies, 0 wrong that matter|
|F. Memory writes|KARMAX|`internal/memory/`, `internal/safety/`, `builtin/memory_*.go`, `store/migrations_outbox.go`, `pkg/karmahelper/claudecode.go`|C for notes|lost expiries 482 of 504 → 0; 414 unnoticed dead letters → 0; planted secrets stored, search log included: 0|
|G. Packs|KARMAX|`internal/pack/`, `cmd/karmax/work_hook_cmd.go`, `harnesshost.go`, `taskrunner.go`|C, F|operator sessions with memory: 10 of 18 → ≥ 99% by receipt; forbidden facts in a chat prompt: 0|
|H. Claims, delivery|KARMAX|`internal/workclaim/`, `tasktools.go`, `requests.go` after A; gives M a function for the send check, and the PR head and author reader for `internal/sources/`|C, G|without a reason, shell included: events worked by a non-owner 0, acting while the operator is on it 19 of 133 → 0|
|I. Fleet, instructions|KARMAX|`fleet/`, `packaging/fleet/`|C, G|agents given memory: 15 of 326 → all on the operator's tasks|
|J. Capture, folding|KARMAX|`internal/chatmemory/`, `internal/sessionconsult/`, `internal/workfold/`|C, F|operator sessions leaving facts: 1 of 18 → ≥ 90% of those with one|
|K. Self-care|KARMAX|`internal/selfcare/`, `packaging/ship/`, `cmd/karmax/probe_cmd.go`|A, C|injected fault owned within 20 min; bad binary restored; probe with a running task and full outbox: 0 outbound calls|
|L. Proof, landing|KARMAX|`internal/worktest/`, one command for the root test suite, the scripted fork trial merge, then replay and shadow reports|none; first|both run on every merge into the integration branch; one command reruns every measure|
|M. Channels|KARMAX|`internal/comms/` with the send check, `internal/sources/`, `internal/webhook/`, `sentas.go`|none; its first slice sets `bus.Conversation` in every chat adapter|every channel and source runs the conformance suite; declared gaps 0 by stage 7|
|N. People|KARMAX|`internal/identity/`, `store/people_store.go`, `store/migrations_people.go`, `orgsupport.go`; D adds its one line at `isFromOperator`|M's first slice|ownership by sender on every channel; namesakes stay apart; nobody is the operator by default|
|O. Context tests|KARMAX|`internal/contextbench/`, `cmd/karmax/contextbench_cmd.go`|F for provenance|runs in CI on a made-up company and nightly on private data; section 11's marks|

Bare names are in `internal/runtime/`, short paths under `internal/`. Another track's file changes only by a one-line
hook from its owner.

|Stage|Tracks|Go on when|
|---|---|---|
|0. Proof tools; the base itself, with the alert and Chat fixes, live for a day before anything new|L|both commands pass; no new error against the day before|
|1. Instruments, conversations on every channel, first context baseline|A, M, O|tests pass; the baseline is recorded before any recall changes|
|2. Map, state table, copy, secret filter|B, C, F|a week with no lost write|
|3. Shadow routing; coalescing at 0 s, then 5 s|D, E|routing gate|
|4. Outbox, notes; exposed credentials rotated first|F|backlog clears daily|
|5. People, provenance, namespaces, packs, instructions|N, F, G, I|receipts ≥ 99% for a week; 0 forbidden facts in shadow|
|6. Claims, delivery, takeover|H, I|takeover, dead-owner and failed-delivery tests pass|
|7. Routing live: alarms, PRs, then chats|E|a week each with no lost event|
|8. Capture, folding|J|no secret stored, no duplicate fold|
|9. Self-check, then self-shipping|K|drill passes|
|10. Session per boundary|D, G|compared with the fork's|

**Routing gate:** track E's measure. Recall (70% on an unseen week) is reported only.

|Also measured|Today|Target|
|---|---|---|
|Alarm turns, 14 days|984 on 67 alarms|≤ 3 an episode|
|Fleet status turns, 14 days|446 on 104 tasks|≤ 210|
|PRs with 3 or more workers|19 of 114|0 without a reason|
|Pack, parts 2 to 6|none|same hash 100 times; p95 < 300 ms|
|30 questions only the pack answers|unknown|≥ 90% right|

## 10. The operator's decisions

|Question|Until answered|
|---|---|
|May KARMAX decide live state and copy it to GitLoom, or must claims wait for GitLoom?|KARMAX decides|
|May hooks go in the user-level Claude settings?|built, not installed: `hooks install` shows the change and waits for the operator's yes. Without it desk sessions get no pack|
|Which company owns each account, repository owner, chat and folder?|unmapped ones are islands|
|May one PR seen through several logins be one item?|**decided: yes**, for the same PR or issue in the same repository only; act as the login that fits the repository's company|
|May a chat session use facts from outside that chat? Proposed: only those every reader was told, or that were said where all staff may read|no|
|Turn off Claude's auto-memory once capture works?|stays on|
|A separate orchestrator session per company?|one session, whose transcript spans companies|
|May taken work resume unasked?|no|
|Must it ask before deleting caches?|**decided: no** for package, compiler, build and container build caches nothing is using, reported after; volumes, backups, source folders, databases, logs and anything unsure still need a yes|
|May self-written code go live after the drill? To main without a yes?|no; no|
|Who pauses the fork's sync and deploy?|nothing lands on main|
|Who rotates the exposed credentials?|stage 4 waits|
|May a caller who is not the operator have memory searched for them?|yes, as today; section 11 can restrict it|

**Not in this build:** GitLoom's write speed, old dead letters.

## 11. Used by an organisation

KARMAX answers colleagues, not only the operator. Three things must hold on every channel: no message is lost, KARMAX
knows who is speaking, and an answer uses only what that person may see.

### 11.1 One shape for every channel (track M)

```go
type InboundMessage struct {
    ID, Channel, Account string
    Conversation         bus.Conversation
    Thread               string
    From                 Sender     // ID, Handle, IsBot, IsUs
    Audience             Audience   // dm | group | public | unknown
    AddressedToUs        bool
    Text                 string
    Attachments          []Attachment
    Revision             Revision   // new | edited | deleted, with Of, the original's id
    At                   time.Time
}
Receive(ctx, InboundMessage) error            // nil only once stored; the adapter acknowledges after nil
Send(ctx, OutboundMessage) (Receipt, error)    // Receipt{ID, Conversation, At}; ErrRateLimited{After}, ErrRejected, ErrUnknownOutcome
Capabilities() map[Capability]Support   // yes, or no with a reason
```

Chat adapters and account pollers both produce it. `unknown` is never treated as a DM. A send with an unknown outcome is
never repeated blindly.

`commstest.Run(t, Harness, Capabilities)` runs against every channel with a fake provider:

1. The same item twice, and again after a restart: one event, the same bus id.
2. Two accounts in one chat stay distinct.
3. The store fails, the publish fails, or a crash falls between them: not acknowledged, handled on redelivery.
4. A full inbox refuses and drops nothing.
5. DM, group, mention and thread reply are each reported correctly.
6. An unknown audience is reported as unknown.
7. An attachment without text still gives an entry; an unsupported one is said to be.
8. An edit and a delete name the original.
9. Order holds within a conversation, and one busy conversation does not hold up another.
10. KARMAX's own send starts no turn, by any route.
11. A send returns an id or a typed error; a 429 waits as told.
12. Every send is recorded once, whatever made it, files included.
13. A reply goes to the thread it came from.

A registry test fails when a channel or source package is not in the suite. A gap is a visible skip with its reason.

**Fixed on the way:** pollers mark an item seen only after publishing it; the manager publishes a stored but unpublished
message again; acting tools send through the shared duplicate guard; a webhook channel without a token refuses. Four
changes have a switch: `KARMAX_COMMS_DURABLE_ACK` (acknowledge only after storing), `KARMAX_COMMS_REVISIONS` (edits and
deletions), `KARMAX_COMMS_REQUIRE_TOKEN` (refuse a webhook channel without a token) and `KARMAX_COMMS_SEND_ONCE` (one
guard for every send). The rest are bug fixes.

### 11.2 Who is speaking (track N)

- **Person:** handles on every channel, a role (operator, colleague, outsider, bot) and boundaries. Handles join only on an
  identity the provider verified, such as an address or phone number. Anything else is proposed, never joined.
- **Ownership is decided by the sender,** not the chat. A group is never the operator. `KARMAX_PEOPLE` is `shadow`
  (logs where the answer would differ) or `on`. `on` refuses to start with no operator set, and says how to set one.
- A person's claim about who they are, or what the operator wants, is stored as theirs.

### 11.3 What an answer may use (track F, with N)

- **Every memory write records** channel, account, conversation, sender, audience, boundary, message id and time. The
  per-turn token carries them into `karmax tool call`; the caller can't choose them. Facts from different audiences are never merged (section 5).
  A write without a source fails a contract test.
- **One recall:** `Recall(ctx, query, Asker)` is the only way to read memory: turns, loops, voice, tools, packs and
  fleetd. Code decides, by one rule: the operator's own chat may see all, labelled; anyone else gets only
  memories whose audience is this chat, or that are marked for everyone in this boundary. With `KARMAX_MEMORY_FACTS`, a
  memory may be used when every reader of the answer was told it, or it was said where all staff may read; code checks
  this again after the search. The operator confirms this wider rule before it is switched on. An unknown source is the
  operator's only. A wider rule, where the decision model judges what else may be shared, runs in shadow until the
  operator chooses it (section 10).
- `KARMAX_MEMORY_SCOPES` covers this too: `shadow` logs the ids it would withhold, `on` withholds them.
- A scan test fails when a reader calls the store directly.

### 11.4 Is the context right? (track O)

A case is `{asker, role, channel, account, audience, as_of, question, must_have, must_not, abstain}`. The bench runs the
real context builders and checks what reached the prompt.

|Measure|CI, made-up company|Nightly, private data|
|---|---|---|
|Forbidden fact in context|0|0; any pages the operator|
|Required fact present|≥ 95%|≥ 90%|
|Superseded fact shown as current|0|≤ 2%|
|Says nothing when it should|≥ 90%|≥ 85%|
|Allowed fact wrongly withheld|≤ 5%|≤ 5%|
|New writes with full provenance|100%|≥ 99%|

Categories: organisation facts, person facts, superseded, contradicted, who may see it (the largest: 40 pairs to start),
work in progress, as-of questions, no answer, and an outsider's planted claim. Private cases stay outside the repository;
results hold ids and numbers only. The marks are set again after the first baseline, before recall changes.
