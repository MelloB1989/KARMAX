# Memory and work items (design, 2026-12-23)

GitLoom becomes the one record of lasting memory and live work, and code gives it to every Claude session. Events about
one piece of work reach one owner. KARMAX fixes its own faults. Everything new is off until switched on.

**Words.** The *operator* is the person KARMAX works for. An *item* is one piece of work; its *owner* is whoever is
doing it. A *boundary* is one company, or the operator's private life. *Facts* (same PR, alarm, thread, task) are
decided by code, *judgements* by the decision model through `rt.decide`.

## 1. The record

|Kind|Where|Ends by|
|---|---|---|
|Memory: outlives the work|a GitLoom namespace per boundary, `<root>-<boundary>`, plus `<root>-shared` for the operator's rules and preferences|correction, forget|
|Live state|GitLoom `/v1/state`, in one namespace, `<root>-state`|closing, expiry|

Only the KARMAX daemon calls `/v1/state`; fleetd, hooks and tasks go through it.

### 1.1 GitLoom `/v1/state`

Built from the branch `spike/hot-state`, in GitLoom's DynamoDB table, so today's backup covers it.

|Call|Behaviour|
|---|---|
|`PUT /v1/state/{key}?if_version=N`|0 creates, N replaces version N; required (428 without). Body `{boundary, value, expires_at, purge_after}`|
|`GET /v1/state/{key}`|strongly consistent; never an expired row|
|`DELETE /v1/state/{key}?if_version=N&boundary=B`|leaves a tombstone|
|`GET /v1/state?prefix=&since=&after=&limit=`|100 rows, at most 1,000. `since` (ms) includes expired and deleted rows. Returns `as_of`, set 5 s in the past|
|`POST /v1/embed`|stateless vectors for up to 32 texts of 2 KB|

- **Key:** `<boundary>/<kind>/<id>`, up to 256 characters. Its first segment, `boundary` and the stored
  boundary must match, else 409 `boundary_mismatch`.
- **Conflict:** 409 `conflict` with the current row. A secret in the value: 422.
- **Missing key:** 404 `state_not_found`. Any other 404 means an older GitLoom: feature off, probed hourly.
- **Expiry:** `expires_at`, a time or `null`, is required and only hides a row. Only `purge_after` removes one.
- **Limits:** 32 KB values; 1.5 s server timeout; own handler instances (`GITLOOM_STATE_INSTANCES`, 2); no quota or
  request log. Without `GITLOOM_STATE=1` the routes don't exist.
- **Write lane:** jobs are already grouped by namespace, but one ingest instance runs. Add
  `GITLOOM_INGEST_INSTANCES`, default 1; try 2 once namespaces are split.

### 1.2 Rows

```json
{"v":1, "id":"w_<ulid>", "boundary":"", "kind":"work|alarm|fault", "title":"one line, no message text",
 "status":"open", "severity":"", "count":0, "epoch":3,
 "owner":{"kind":"orchestrator|loop|task|fleet|operator","session":"","since":0,"lease_until":0,"held":false},
 "helpers":[{"session":"","role":""}], "watching":[],
 "refs":[{"kind":"pr|alarm|thread|task|event|branch","key":""}],
 "related":[{"item":"","p":0.0}], "not_same":[], "joined_into":"",
 "next_step":"", "waiting_for":"", "outcome":"", "summary":"",
 "gone_when":{"check":"","quiet_s":0,"successes":0},
 "last_event":{"ref":"","at":0,"what":""}, "write_id":""}
```

- **Item** `<b>/item/<id>`: never expires. `next_step` and `outcome` 300 characters, `summary` 2,000. Refs point to
  event text; it is never copied.
- **Ref** `<b>/ref/<kind>/<hash of key>` → item id, created with `if_version=0`, so two events about one new thing
  cannot make two items.
- **Note** `<b>/note/<id>`: a fact with an expiry, 2,000 characters, purged 7 days after.
- **Session** `<b>/session/<id>`: kind, directory, remote, branch, head, items; expires after 7 quiet days.
- **Map** `shared/map/<hash>`: `{ref, boundary}`. The ref is an account, repository owner, chat or directory.

### 1.3 Boundaries

- The most specific mapped fact wins: object owner, chat, directory, account. Two answers at one level mean unknown.
- Unknown gets its own boundary, `island-<hash>`, from its chat, else its object owner and account. An island
  merges with nothing.
- The operator sets the map with `karmax work map set|list|unmapped`. A model may only propose an entry. Mapping an
  island recreates its open items under the new boundary.
- The map is private, never in the repository.

### 1.4 States

|From|To|When|
|---|---|---|
|new|`open`|an event, claim or fault matches no item|
|`open`|`active`|claimed|
|`active`|`blocked`, and back|waiting; `waiting_for` required|
|any of these|`done`|outcome recorded, by fact (PR merged, task delivered) or by its owner; alarms and faults must also pass `gone_when`|
|any of these|`dropped`|judged that nothing is owed, or joined to another item|
|`done`|`folding`, `folded`|section 5; a crashed fold returns to `done` after 10 min|
|`done`, `folded`, `dropped`|`open`|the same ref returns within 14 days; later, a new linked item|

An item quiet for 14 days is judged finished, dropped or unsure; unsure stays open, reported as "went quiet". Only
`folded` and `dropped` set `purge_after`, 30 days ahead.

### 1.5 The local copy

KARMAX tables: `work_items`, `work_refs`, `work_notes`, `work_events` (event id → item, how matched, probability),
`work_receipts`, `work_routes` (shadow log: ids and probabilities only), `state_outbox`.

- **Reads** use the copy only. It refreshes from `since` every 2 s, comparing versions, with a full walk at start and
  every 10 min.
- **Writes** go to the copy and `state_outbox` in one transaction, then to GitLoom with a 1 s deadline. Retries
  start at 2 s and double to 5 min. One hour stuck is a fault.
- **Conflicts:** if the current `write_id` is ours, it succeeded. Otherwise the operator's session wins ownership,
  then the higher epoch, then the earlier claim. Refs and links are united.
- **GitLoom restored from backup** shows lower versions: KARMAX writes its rows back and opens a fault.

## 2. Which item an event belongs to

Facts resolve inline. Judgement runs on the lane's worker, after screening and before the turn or loop run.

1. **Boundary gate.** Merge only within one chat, or when both boundaries are known and equal.
2. **Facts.** A known ref joins its item. If several match, join the most recent and link the rest. Never fuse items.
3. **System objects with different ids** are different items; the model isn't asked.
4. **Shortlist** 12 open items in the boundary by words, embeddings (1 s, optional), recency in the chat and same
   person.
5. **One `rt.decide` call per event**, 6 s limit: a choice, "which item, or new", plus a yes/no question per item.
   Only the chosen item's own `Answer.Noul` counts:

|Value|Result|
|---|---|
|≥ 0.86|join|
|0.50 to 0.86|new item with a visible "possibly related" link|
|< 0.50, error, timeout|new item|

- **Version pin.** `KARMAX_WORK_MODEL` holds the tuned version, `jev-1.14.0`. If `Decision.Model` differs, routing
  returns to shadow and a fault opens.
- **Logins.** A PR's ref includes the login until the operator decides otherwise.
- **Repair.** `karmax work join <new> <old>` confirms a link: the new item is `dropped` with `joined_into` and its
  refs move. `karmax work split <item> --event <id>` undoes a join and records `not_same`, which routing obeys.

**Repeating alarms.** One item per `Condition`; repeats raise `count`. Turns run on opening, on a severity change,
and on closing after 60 clear minutes; a critical alarm still firing gets a reminder every 6 h. Repeats are recorded
after screening, so an OK still clears its page.

**Fleet status.** Only questions, failures and completion start a turn, read from the event's `event` and `state`
fields. The rest updates the item.

**Shadow** decides and logs, and changes nothing. `karmax work shadow review` lets a person mark the joins.

## 3. One turn for a burst

A *lane* is what must run in order, not the item. Each source sets `sources.Event.Lane` (the chat, else the
object id), and `BusEvent` carries it as `lane`. `conversationOf` (`loopqueue.go`) reads it always, keeping its
"addressed to me" suffix: that fixes chats replacing each other. The agent mailbox (`mailbox.go`) reads it, and the
rest of this section applies, only when `KARMAX_COALESCE` is set.

- **`KARMAX_COALESCE=0s`:** a turn takes everything screened and waiting in its lane. The batch is sealed after the
  session lock is held.
- **`5s`:** also waits for 5 quiet seconds, at most 20 s in all. The operator's messages and urgent events skip it.
- **`KARMAX_COALESCE_LOOPS=15s`:** the same per chat in loops, at most 60 s.
- **Size:** 20 events in full, then one line each. A lane holds 512. Lanes beyond 64 queue. Past that, an event stays
  on its item, or is refused as today if it has none.
- **Crash:** every member's `agent_turns` row stays `running` until the turn ends. `turn_batches` (event id, batch id,
  start) lets a restart redeliver them as one batch and ask "already replied?" once.

## 4. One owner

**Claims** are one local transaction on `epoch`, then GitLoom's version check. The losers learn who won and add
their evidence. The first owner is whoever handles that event today.

**Epoch** rises on a change of owner, machine-lease expiry or reopening. Task and fleet results, KARMAX sends,
`task.create`, hand-offs and fleet `Run` carry it. A stale one is kept as evidence, not sent. Shell commands
can't be fenced; that session is told to stop.

|Owner|Lease|On expiry|
|---|---|---|
|Orchestrator turn, loop run|10 min, renewed while running|redeliver once|
|Task, fleet agent, lead|30 min, renewed by activity|liveness check; if dead, the orchestrator takes over|
|Operator's session|2 h from the last prompt|held: it stays theirs|

If fleetd is unreachable, its leases extend up to an hour. After three dead owners the item blocks and the operator is
told.

**The operator takes over** with `karmax work take <id>`, by saying so (judged), or by committing, pushing or changing
the PR on the item's branch. Viewing it or being on the branch only adds them to `watching`. Their claim beats any
machine's. The previous owner is told to stop and writes `summary` for their next pack. New events reach their next
prompt; urgent ones also notify them.

**Held.** KARMAX may say they are on it, and asks them once after 12 h. It never resumes unasked. `karmax work give <id>`
returns the item with a note.

**Others.** A non-owner is told who has the item and may continue with a recorded reason. Owners may add
helpers. If KARMAX doesn't answer in 2 s, work proceeds on a provisional claim, spooled for replay.

## 5. Writing memory

**Outbox.** `Manager.Write` stores to `memory_outbox`. A sender posts at most 2 a minute, live facts first.
"Saved" means an exact read at the returned path shows the content; until then recall overlays the pending copy.
Retries: 1, 5, 30 min, then hourly. One hour stuck is a fault. Nothing is dropped.

**Secrets.** One filter in `internal/safety` replaces known values and token and password shapes with `[secret]` in
memory, state, outboxes, spool, packs, and decision and embedding requests. Ids and commit hashes skip only the
"long random string" rule. fleetd masks its vault's values before calling KARMAX. GitLoom repeats the shape check.

**Expiry.** `memory.ingest` with an expiry writes a note. `memory.retrieve` and `memory.forget` cover notes.

**Capture.** A new `chatmemory.Source` over `sessionconsult.List` (limits raised to 200 sessions, 72 h) runs every
20 min on operator sessions that ended or sat idle 15: one extraction per pause, at most 5 facts, never the prompts.
Claude's auto-memory files are imported once per content hash and stay in place.

**Folding.** On `done`, after 10 quiet minutes, the model decides if anything lasts. If not, the item is `folded`
with no memory. If so, KARMAX claims `folding`, writes one memory tagged `work:<id>`, and marks `folded` after an
exact read shows the id and version. One at a time, at most one a minute. A reopened item finds its memory by tag.

**Search.** `memory.retrieve`, `karmax memory search` and fleet recall take the boundary from the caller's item or
directory and search it plus `shared`. fleetd stops querying GitLoom directly. The operator's own chat may see all,
labelled.

**Existing memories** are copied where the source account is recorded; the model may suggest others for the operator
to confirm. The rest stay in today's namespace, labelled "company unknown", for the operator's own chat only.

## 6. What every session is given

`POST /api/work/pack` returns at most 9,000 characters from keyed reads, never ranked search:

|Part|Cap|
|---|---|
|1. Boundary, "as of", degraded or not|300|
|2. The operator's rules, pinned memories|2,200|
|3. This session's item: owner, summary, last 10 event lines|2,500|
|4. Other open items in the boundary, with owners|1,800|
|5. Live notes|1,000|
|6. Newest lasting memories|1,200|

Parts 2 to 6 are byte-identical for the same state.

|Session|Delivered by|
|---|---|
|Orchestrator|turn context, for that turn's item|
|KARMAX task, loop session|round prompt; a `compact` hook in the harness settings|
|Fleet agent, operator's tasks only|the brief in `Run`; hooks in the agent image|
|Project lead|`leadBrief`; hooks in its own user's settings|
|Desk, plain terminal|user-level Claude hooks only; the desk's hook file is unchanged|
|SDK one-shots, consult forks|nothing; recorded as exempt|

|Hook|Does|Limit|
|---|---|---|
|`SessionStart`, all sources|full pack|2 s|
|`UserPromptSubmit`|changes since last time, up to 5 labelled search hits|2.5 s|
|`PreToolUse`|full pack, only without a receipt|1 s|
|`PostToolUse` (Bash)|reports commits, pushes and PR changes, confirmed from git|1 s|
|`Stop`, `SessionEnd`|heartbeat; end marker to the spool|1 s|

`karmax work hooks install|remove` edits user settings and keeps a backup. Hooks run `karmax work hook <event>`, always
exit 0, and do nothing in programmatic or KARMAX's own sessions. Each session gets a given state once, however often
hooks are installed.

**Receipts** record session, hash and degraded or not. Every minute a checker compares them with live sessions; a gap is
a fault. Receipts prove delivery, not use.

**When memory is down**, the session still starts.

- GitLoom: the pack comes from the copy, headed "MEMORY DEGRADED since 14:02. This copy is from 13:58. Do not assume
  there is no history. New facts are queued."
- KARMAX: the hook prints that boundary's last cached pack, with its age.
- The old local tables are never read.

## 7. Looking after itself

**Instruments first.** On without a switch, because today's output is wrong: harness errors show `ev.Result`, request
tasks take the person's words as title, chats get lanes. Added: `recipe.write` action `test`, which waits for the result
(`RunRecipe` is unchanged); `proposal.list`; and counts of recipes, errors, stuck writes and missing receipts in
`karmax status`. `doctor` output stays the same.

**Faults are items** in boundary `self`. Every 10 min a check groups errors, failed runs, dead letters and failed turns
by code location. The model judges whether each is real, whose, and how urgent. `gone_when` needs silence (24 h, or
three times the usual gap) and 3 later successes on that path. Only the checker closes a fault; a return reopens it.

**Prompt**, embedded in `internal/selfcare`, appended by `harnessAgentPrompt` only under `KARMAX_SELFCHECK`, even with
no system prompt configured:

> **You maintain yourself.** Faults in KARMAX, its loops, config and memory are your work, not news for the operator.
> Your pack lists them. Take the most harmful one, find the cause before changing anything, and write down the check
> that will prove it gone. Fix the cause. The check closes the item, not you; never say fixed while it is open.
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

- **Recipes and config** keep the previous version. A recipe is restored if any of its first three runs fails.
- **Code:** `karmax-ship`, outside the daemon, tests on a build host, tries the new binary on a database copy with
  sources and sends off, waits for running turns, swaps, and probes for 10 min. Any failure restores the old binary.
- **Limits:** one self-change at a time, three ships a day; two rollbacks in a day freeze shipping and tell the
  operator. It can't change its checker, limits, switches, secret filter or map. Until a deliberately broken binary
  passes the drill, it changes only recipes, config and branches.

## 8. Switches and failures

Environment variables of the daemon; unset means off. fleetd and hooks ask `GET /api/work/status`: off, 404 or silence
means today's behaviour.

|Switch|Values|
|---|---|
|`KARMAX_WORK`|`shadow`, `on`|
|`KARMAX_WORK_SOURCES`|sources routed live; others stay in shadow|
|`KARMAX_WORK_MODEL`|tuned version; unset keeps shadow|
|`KARMAX_COALESCE`, `KARMAX_COALESCE_LOOPS`|a duration|
|`KARMAX_WORK_CLAIMS`, `KARMAX_MEMORY_OUTBOX`, `KARMAX_MEMORY_SCOPES`, `KARMAX_MEMORY_PACK`, `KARMAX_MEMORY_CAPTURE`, `KARMAX_SELFCHECK`, `KARMAX_SELFSHIP`|`1`|
|`KARMAX_SCOPED_SESSIONS`|`1`: an orchestrator session per boundary|

A work table error stops work features with a fault, and events take today's route. Switching off flushes the outboxes
first. The previous binary ignores the new tables.

**API**, behind today's token: `/api/work/status|pack|items|items/{id}|claim|release|done|note|join|split|heartbeat|recall`.
Tools, only when `KARMAX_WORK` is set: `work.list|show|claim|update|done|note|join|split`.

**The open gap.** Until `KARMAX_SCOPED_SESSIONS` is on, the orchestrator's one transcript still spans companies.

**The fork.** No new recipes, default loops or config-type fields; no reuse of `retry_at` or `waiting`; no fixed memory
paths; model calls through `karmahelper`. An existing lane is kept. Before landing: trial merge, the fork's full CI,
new-old-new binaries on a copied database, its sync and deploy paused.

## 9. Build

|Track|Repo|Owns|Depends on|Measure|
|---|---|---|---|---|
|A. Instruments, lane field|KARMAX|`internal/sources/`, `internal/harness/session.go`, `builtin/recipe.go`, `proposaltool.go`, `loophost.go`, `loopqueue.go`, `requests.go`, status command|none|Chat triggers never run: 33 → 0|
|B. State table|GitLoom, branch `feat/state` from `c45c03c`, never main|`cloud/store/state.go`, `cloud/lambda/api/state.go`, embed route, gateway, Go SDK, OpenAPI|none|0 acknowledged writes lost; p95 < 100 ms at 10 writes/s|
|C. Work core|KARMAX|`internal/work/`, `store/work_store.go`, `store/migrations_work.go`, `internal/api/work.go`, `cmd/karmax/work_cmd.go`|B's contract; a fake server first|50 claims, 1 winner; planted cross-boundary merges: 0|
|D. Lanes|KARMAX|`agent/mailbox.go`, `agent/agent.go`, `agent/lanes.go`, `harness/supervisor.go`, `store/migrations_lanes.go`; `loopqueue.go` after A|A|turns ≥ 16% fewer; 0 events lost in crash tests|
|E. Routing|KARMAX|`internal/workroute/`, `workhost.go`, `runtime.go`, `reflexhost.go`, `looprun.go`|C|a person checks 200 shadow joins: 0 across companies, 0 wrong that matter|
|F. Memory writes|KARMAX|`internal/memory/`, `internal/safety/`, `builtin/memory_*.go`, `store/migrations_outbox.go`|C for notes|lost expiries 482 of 504 → 0; 414 unnoticed dead letters → 0|
|G. Packs|KARMAX|`internal/pack/`, `cmd/karmax/work_hook_cmd.go`, `harnesshost.go`, `taskrunner.go`|C, F|operator sessions with memory: 10 of 18 → ≥ 99% by receipt|
|H. Claims|KARMAX|`internal/workclaim/`, `tasktools.go`, `requests.go` after A, the send check in `internal/comms/`|C, G|acting while the operator is on it: 19 of 133 → 0 without a reason|
|I. Fleet side|KARMAX, `fleet/`|`fleet/`, `packaging/fleet/`|C, G|agents given memory: 15 of 326 → all on the operator's tasks|
|J. Capture, folding|KARMAX|`internal/chatmemory/`, `internal/sessionconsult/`, `internal/workfold/`|C, F|operator sessions leaving facts: 1 of 18 → ≥ 90% of those with one|
|K. Self-care|KARMAX|`internal/selfcare/`, `packaging/ship/`|A, C|injected fault owned within 20 min; bad binary restored|
|L. Proof, landing|KARMAX|`internal/worktest/`, replay and shadow reports, fork trial merge|none|one command reruns every measure|

Bare names are in `internal/runtime/`, short paths under `internal/`. Changes to another track's file go to its owner as a
one-line hook.

|Stage, each useful alone|Tracks|Go on when|
|---|---|---|
|1. Instruments, lane fix|A|tests pass|
|2. Map, state table, copy, secret filter|B, C, F|a week with no lost write|
|3. Shadow routing; coalescing at 0 s, then 5 s|D, E|routing gate|
|4. Outbox, notes; exposed credentials rotated first|F|backlog clears daily|
|5. Namespaces, packs, receipts|F, G, I|receipts ≥ 99% for a week|
|6. Claims, takeover|H, I|takeover, stale-owner and dead-owner tests pass|
|7. Routing live: alarms, PRs, then chats|E|a week each with no lost event|
|8. Capture, folding|J|no secret stored, no duplicate fold|
|9. Self-check, then self-shipping|K|drill passes|
|10. Session per boundary|D, G|compared with the fork's|

**Routing gate:** track E's measure. Recall (43% in replay, 0 of 37 wrong) is reported, not a gate.

|Also measured|Today|Target|
|---|---|---|
|Orchestrator event turns, 7 days|1,760|≤ 1,480; ≤ 1,280 if logins may merge|
|Queue wait, median and p90|13 s, 324 s|≤ 13 s, ≤ 190 s|
|Alarm turns, 14 days|984 on 67 alarms|≤ 3 an episode|
|Fleet status turns, 14 days|446 on 104 tasks|≤ 210|
|PRs with 3 or more workers|19 of 114|0 without a reason|
|Pack|none|same hash 100 times; p95 < 300 ms|
|30 questions only the pack answers|unknown|≥ 90% right|

## 10. The operator's decisions

|Question|Until answered|
|---|---|
|May one PR seen through several logins of one company be one item?|no|
|Which company does each account, repository owner, chat and folder belong to?|unmapped ones are islands|
|May hooks go in the user-level Claude settings?|not installed|
|Turn off Claude's auto-memory once capture is proven?|stays on|
|A separate orchestrator session per company?|one session; the gap stays|
|How long is quiet work held? May it resume unasked?|asks after 12 h; never resumes|
|Must it ask before deleting rebuildable caches?|yes|
|May self-written code go live after the drill? Does main still need a yes?|no; yes|
|Who pauses the fork's sync and deploy? Does its conversation code land first?|nothing lands on main|
|Who rotates the credentials found in the live database?|stage 4 waits|

**Not in this build:** GitLoom's archive write speed, vocabulary, matching people across channels, old dead letters.
