# KARMAX switches

This page covers the 46 environment switches added since the first round.
Each one changes how a running KARMAX behaves. The plan is to start with all
of them off and turn them on one at a time.

- **How every switch is read.** One reader in the daemon reads every switch
  on this page the same way, except the five named at the end of this list.
  - Spaces around the value are cut, and case does not matter (`ON` is `on`).
  - Unset or empty is the switch's default. That is off, or the old
    behaviour, except for `KARMAX_WORK_NO_ASK_SYSTEM` (on when unset) and the
    `KARMAX_WORK_*` waits and sizes, whose defaults are given below.
  - `0`, `false`, `off` and `no` are off; `1`, `true`, `on` and `yes` are on.
  - A switch with levels also takes its level names: `shadow` for
    `KARMAX_WORK`, `KARMAX_PEOPLE`, `KARMAX_MEMORY_SCOPES` and
    `KARMAX_MEMORY_FACTCHECK`, which also takes `fields`; `told` and
    `mark` for `KARMAX_MEMORY_FACTS`; `merge` for `KARMAX_MEMORY_RECONCILE`.
    `on` (or `1`, `true`, `yes`) is the full `on` level.
  - A switch that holds a time takes a positive Go duration such as `30s` or
    `5m`. If it can be off, `0`, `0s` and the off words turn it off, and the on
    words give its usual time. A wait that cannot be off takes the on words as
    its default.
  - A switch that holds a number takes a whole number from its least value.
  - Any other value is the switch's default (off for most). At start the
    daemon logs one warning for each such switch: `<NAME> is set to a value
    it does not know, so it is <off or its default>. It knows: <values>`. It
    never prints the value you set, since that may be a secret pasted in the
    wrong place.
  - `KARMAX_SESSION`, `KARMAX_WORK_ACTOR`, `KARMAX_WORK_MODEL`,
    `KARMAX_CONTEXTBENCH_GITLOOM` and `KARMAX_CONTEXTBENCH_GITLOOM_TOKEN` are
    not read this way: they hold a name, an address, a token or a marker, not
    on or off. Their sections say what they take.
- **Where to set one.** Set it in the daemon's environment: the service's
  environment, or a `.env` file. The daemon reads `.env` in its working
  directory, then the one beside its config file, then `~/.karmax/.env`. A
  variable that is already set in the real environment wins over every file.
- **Restart.** The daemon reads its own environment, and that cannot change
  while it runs. So every daemon switch needs a daemon restart to take effect.
  Some are read once at start and some on every use, but either way the
  restart is what applies them. Switches read by the `karmax` command line
  (`KARMAX_WORK_ACTOR`, `KARMAX_SESSION`, `KARMAX_CONTEXTBENCH_GITLOOM`,
  `KARMAX_CONTEXTBENCH_GITLOOM_TOKEN`) take effect on the next command, with
  no restart. Each switch says which kind it is.
- **Checking with `karmax doctor`.** Some doctor lines look at the shell where
  you run `karmax doctor`, not at the daemon. Set the same switches in that
  shell, or the doctor may say nothing about them.

## Order of switching on

Safest first. Watch each one for a while before you turn on the next.

1. `KARMAX_COALESCE_SHADOW` — it only writes down what coalescing would do, and changes no handling.
2. `KARMAX_MEMORY_SCOPES=shadow` — it only logs which memories would be held back.
3. `KARMAX_JEV_DAILY` (set a generous limit) — it caps paid model calls, which protects everything turned on after it.
4. `KARMAX_COMMS_REQUIRE_TOKEN` — set every webhook channel's token first; then it only closes unauthenticated doors.
5. `KARMAX_COMMS_DURABLE_ACK` — inbound messages are acknowledged only once stored, so later features lose fewer of them.
6. `KARMAX_COMMS_SEND_ONCE` — outgoing messages are not sent twice, which every feature that sends relies on.
7. `KARMAX_COMMS_REVISIONS` — edits and deletions are followed; it comes after the inbound and outbound fixes.
8. `KARMAX_COALESCE_LOOPS` — loops wait for a quiet chat for at most a minute; it is easy to undo.
9. `KARMAX_COALESCE` — turn it on once the shadow numbers look right; it switches the shadow off.
10. `KARMAX_MEMORY_FIND` — a memory read path that adds missed notes; it writes only a local index.
11. `KARMAX_MEMORY_SCOPES=on` — after the shadow logs show nothing wrongly held back.
12. `KARMAX_MEMORY_OUTBOX` — memory writes become safe against GitLoom being down, before more writes start.
13. `KARMAX_MEMORY_RECONCILE=1` — new facts are compared with old ones; the first switch that changes stored memory.
14. `KARMAX_MEMORY_FACTS` (start with `mark`) — larger change to how facts are kept; `mark` is the mildest mode.
15. `KARMAX_MEMORY_CAPTURE` — reads your Claude sessions into memory; needs a model, and writes facts.
16. `KARMAX_MEMORY_AUTOFILES` — copies Claude's memory files; needs `KARMAX_MEMORY_OUTBOX`.
17. `KARMAX_MEMORY_AUTOFILES_MAX` — only if the log says a sync waits for a person.
18. `KARMAX_MEMORY_SKILLS` — keeps how-tos; it writes memory and changes several tools.
19. `KARMAX_PEOPLE=shadow`, then `KARMAX_PEOPLE=on` — shadow learns your ids and logs differences; `on` changes who is answered as the operator.
20. `KARMAX_WORK=shadow` — writes the record of work and routes events, but turns do not wait on it.
21. `KARMAX_WORK_MODEL` — only a label that adds a warning; set it while still in shadow.
22. `KARMAX_WORK=on` — turns wait for their item and memory folds finished work.
23. `KARMAX_WORK_CHAT_TEXT` — routing reads chat text better; it changes only new routing questions.
24. `KARMAX_WORK_QUOTE_FACT` — a reply that quotes an item's message joins that item.
25. `KARMAX_WORK_CONTEXT` — the model sees a few earlier chat messages; longer questions.
26. `KARMAX_WORK_OLD` — keeps one shortlist place for an old item the message names.
27. `KARMAX_WORK_CANDIDATES` — leave at 12 unless the routing numbers say otherwise.
28. `KARMAX_WORK_STICKY` — follow-up messages stay on the item recent in that chat.
29. `KARMAX_WORK_CLAIMS` — only one of owner and route acts on each event; this is the large behaviour change of work.
30. `KARMAX_WORK_TAKE_UP`, `KARMAX_WORK_ANSWER_WAIT`, `KARMAX_WORK_URGENT_WAIT`, `KARMAX_WORK_BEGIN_WAIT`, `KARMAX_WORK_SESSIONS` — tune only if the defaults are wrong; they need `KARMAX_WORK_CLAIMS`.
31. `KARMAX_WORK_UNSURE` — needs `KARMAX_WORK_CLAIMS` to tell anyone, and `KARMAX_WORK_STICKY` for half of it.
32. `KARMAX_WORK_NO_ASK_SYSTEM` — already on when unset; turn it off only if you want system events asked about, at a token cost.
33. `KARMAX_MEMORY_LIVE` — adds the current state of work items to memories; it needs the record of work.
34. `KARMAX_MEMORY_PACK` — gives task sessions a pack; it needs `KARMAX_WORK=on`.
35. `KARMAX_SELFCHECK` — finds faults as work items, so it needs `KARMAX_WORK`.
36. `KARMAX_SELFSHIP` — last: KARMAX may replace its own binary.

Not part of this order: `KARMAX_SESSION` and `KARMAX_WORK_ACTOR` are set by
KARMAX itself for the sessions it starts; do not set them. The two
`KARMAX_CONTEXTBENCH_*` switches only affect the `karmax contextbench run`
command and never the daemon.

## Switches by group

Each switch below has the same lines: what it does when on, what must be true first, how it works with other switches, how to check it, what happens to existing state, and how to go back.

## Coalescing

### KARMAX_COALESCE

- **On:** An agent's events wait in lanes until the agent has been quiet for the given time, and one turn then answers them all. The value is a positive duration such as `2s`; `on`, `1`, `true` or `yes` is `2s`; unset, empty, `0`, `0s`, `off`, `false` or `no` is off. The longest wait is 20 seconds or the value, whichever is longer. Read when an agent starts: restart.
- **First:** The lane tables come from ordinary migrations. Watch `KARMAX_COALESCE_SHADOW` first.
- **With:** Turns `KARMAX_COALESCE_SHADOW` off. Separate from `KARMAX_COALESCE_LOOPS`. With lanes on, a turn cut short by a restart that is too old is not taken up again; you get a notice instead.
- **Check:** Log `lane turn` with `turn`, `events` and `lanes`. A value it does not know is off, with the start warning. Tables `lane_events` and `turn_batches`, rows with `status = 'open'`.
- **Open rows:** When on, events and turns are kept in `lane_events`, `turn_batches` and `turn_sends`, and rows older than 14 days are pruned. When turned off, the next start hands open lane events back to the turn journal as interrupted turns and logs `lanes are off; the turn journal resumes what they had waiting`.
- **Back:** Unset and restart. Open work goes back to the turn journal. Closed lane rows stay; the 14-day prune runs only while lanes are on. If the hand-back keeps failing, the log says `could not hand back events left in lanes` and those events stay open.

### KARMAX_COALESCE_MAX

- **On:** How much news may wait in lanes for an agent (default 2000). Past the bound the oldest news becomes one line with a count, and the operator is told once; with a screener, news over it is parked on disk and taken back as room frees. A whole number of 2 or more; anything else is the default, named once at start. Read when an agent starts: restart.
- **First:** `KARMAX_COALESCE`, without which it does nothing.
- **With:** `KARMAX_COALESCE_MAX_LANE`. The operator's own messages, direct messages and anything urgent are never news and wait however many they are.
- **Check:** Log `too much waits; the oldest news is counted, not read`. Table `lane_state`, keys `full` and `folded:`.
- **Open rows:** Parked news stays in `lane_events` and is taken back after a restart.
- **Back:** Unset and restart.

### KARMAX_COALESCE_MAX_LANE

- **On:** As `KARMAX_COALESCE_MAX`, for one chat (default 500).
- **First:** `KARMAX_COALESCE`.
- **With:** `KARMAX_COALESCE_MAX`.
- **Check:** As `KARMAX_COALESCE_MAX`.
- **Open rows:** As `KARMAX_COALESCE_MAX`.
- **Back:** Unset and restart.

### KARMAX_COALESCE_SCREEN_DOWN

- **On:** How long nothing may be screened, while news waits for the screener, before the operator is told it is down (default 10 minutes). A duration such as `15m`; anything else is the default, named once at start. Read each time it is checked.
- **First:** `KARMAX_COALESCE`, and a screener.
- **With:** The operator is told once that it is down and once that it is back, across restarts.
- **Check:** A notice of kind `outage`. Table `lane_state`, key `screen-down`.
- **Open rows:** none of its own.
- **Back:** Unset; no restart needed.

### KARMAX_COALESCE_LOOPS

- **On:** A loop's event triggers from one chat wait until that chat has been quiet for the given time, and one loop run answers them all. The value is a positive duration such as `30s`; `on`, `1`, `true` or `yes` is `30s`; unset, empty, `0`, `0s`, `off`, `false` or `no` is off. Any other value is off, with the start warning. A chat that never goes quiet waits at most one minute. Restart to apply.
- **First:** Nothing. It uses the existing `loop_triggers` table.
- **With:** none. Urgent events and your own messages in your own chat never wait, and they take the waiting triggers of that chat with them.
- **Check:** No log line is specific to it. In `loop_triggers`, a waiting trigger stays `pending` a little longer. Replies in a busy chat come as one answer.
- **Open rows:** Waiting is kept in memory only; the trigger row stays `pending`, and the next start replays it. When turned off, new triggers run at once.
- **Back:** Unset and restart. Nothing is left behind.

### KARMAX_COALESCE_SHADOW

- **On:** Lanes are simulated beside the normal handling: KARMAX only writes down what lanes would have done. No model is asked and nothing is sent. Same values as `KARMAX_COALESCE`: a positive duration, the on words for `2s`, and unset, `0`, `0s` or the off words for off. Read when an agent starts: restart.
- **First:** The `lane_shadow` table comes from migrations.
- **With:** Does nothing while `KARMAX_COALESCE` is set; it then logs `KARMAX_COALESCE is set, so its shadow is not`.
- **Check:** Rows in the `lane_shadow` table. Notes are written in batches (up to 2000 events or after an hour), so rows can take an hour to appear. A value it does not know is off, with the start warning; write errors log `could not write down what lanes would have done`.
- **Open rows:** Each write prunes rows older than 14 days. Turning it off stops the writes and the prune. Notes not yet written when the daemon stops are lost.
- **Back:** Unset and restart. The `lane_shadow` rows stay. Safe: it never changes real handling.

## Comms

### KARMAX_COMMS_DURABLE_ACK

- **On:** WhatsApp, the webhook chat channel and Slack acknowledge an inbound message only after it is stored and published. If that takes over 8 seconds, they answer 503 (Slack: no acknowledgement) so the sender delivers it again. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** The sender must retry on 503 (check your webhook chat senders).
- **With:** none.
- **Check:** A slow store gives HTTP 503 with body `not stored yet, try again`. Rows in the `kv_memory` table, group `comms.inbound.pending`, while messages are in flight. Logs `could not mark an inbound message pending; the provider must deliver it again` and `slack inbox is full; left unacknowledged so Slack delivers it again`.
- **Open rows:** When on, each inbound message is marked pending before it is stored, and the mark is cleared once published. A message delivered again that was stored but never published is published again; duplicates are dropped. When turned off, marks left from the on period still work the same way. Marks expire after 7 days.
- **Back:** Unset and restart. Leftover `comms.inbound.pending` rows expire by themselves.

### KARMAX_COMMS_REQUIRE_TOKEN

- **On:** A WhatsApp webhook with no webhook secret, and a webhook chat channel with no `inbound_token`, refuse every inbound post instead of taking it unchecked. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** Set the WhatsApp webhook secret (it must match the sender's secret) and an `inbound_token` on every webhook chat channel. Without them, inbound messages on those channels stop.
- **With:** none.
- **Check:** At start, a channel with no token logs `webhook channel has no inbound_token, so it refuses every post; set one`. A refused post gets HTTP 401 `no inbound_token is configured for this channel`. The health report lists channel warnings.
- **Open rows:** It writes no state. Refused posts are not stored; they are lost unless the sender retries.
- **Back:** Unset and restart. Nothing is left behind, but channels without a token accept unchecked posts again.

### KARMAX_COMMS_REVISIONS

- **On:** Edits and deletions of chat messages are passed on and acted on: a deleted message's text is blanked, memory taken from it is revised, and summaries keep track of what they summed up so a later deletion can be removed from them. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** The `message_fates` and `revision_outbox` tables come from migrations and stay empty until this is on. Edits come from Slack, WhatsApp, and Google Chat (by reading again). Turn on `KARMAX_COMMS_DURABLE_ACK` and `KARMAX_COMMS_SEND_ONCE` first.
- **With:** Revising learned memory also needs `KARMAX_MEMORY_FACTS` set to `on` (or `1`, `true`, `yes`) or `told`. It changes the summary prompt.
- **Check:** Rows in `message_fates`, `revision_outbox` and `chat_summarized`. An edit or deletion of a message KARMAX never stored logs `dropped an edit or deletion nothing vouches for`.
- **Open rows:** When on, the three tables fill; `chat_summarized` keeps rows for 30 days, and the outbox is retried every minute. When turned off, a deletion just blanks the stored message as before, and rows already in the outbox are no longer retried.
- **Back:** Unset and restart. The table rows stay. Summaries made while it was off cannot later drop a deleted message.

### KARMAX_COMMS_SEND_ONCE

- **On:** Every outgoing send is claimed in one ledger before it goes and its outcome is written down. A send already made is refused. A send whose outcome is unknown is not retried by itself: you are told, and can answer `send again` with its number. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** Nothing beyond the store.
- **With:** none. It also changes how Slack and webhook chat treat a 4xx answer, and makes WhatsApp file sends match by content rather than path.
- **Check:** `karmax sends` lists messages that may or may not have been sent. Rows in `kv_memory`, group `comms.sends`. Logs `a send's claim was taken over before it was settled` and `could not ask the provider whether a send went out`. Files whose names start with `unsettled-sends-` hold outcomes the ledger could not take.
- **Open rows:** When on, one ledger row per send. A send still pending after 15 minutes counts as unknown, and a regular sweep tells you about it. When turned off, the ledger is not read or written; old rows stay, and `karmax sends` still lists them.
- **Back:** Unset and restart. Ledger rows and spool files stay. A crash in the middle of a send may repeat that send again.

## Approvals

### KARMAX_FLEET_APPROVALS_TOKEN

- **On:** A fleetd that has the same token may list the approvals that wait and those of the last 7 days, and pass on what a person of its own decided. The token opens nothing else. On when set; unset is off. Restart.
- **First:** Make one of its own (`openssl rand -hex 32`): shorter than 24 characters, or the same as another token of KARMAX, leaves it off. Put it in fleetd's env file too, with `karmax.approvals: {}` in fleet.yaml.
- **With:** `KARMAX_API_PORT`, where fleetd reaches it.
- **Check:** With it wrong, the start logs `a fleetd can neither read nor decide the approvals`. fleetd logs `the assistant's approvals are read`. Each decision logs `an approval was decided through a fleetd`.
- **Limits:** The 200 newest that wait are given out, with the number of the rest. An approval's title, reason and action have at most 20,000 characters together, on every list; the rest is cut with a note when it is raised. An hour has 3 messages to the operator's chat for one person who asks for a code, and 6 for all; the chat's own 10 are apart. Four wrong codes of one person for one approval end their yes to it here, and ten of all together everybody's, kept over a restart (`kv_memory`, groups `approval-fleet-sends` and `approval-fleet-guesses`, the latter also with `:` and a login); the operator's own code stays good. A yes to words that are masked or look like others is given only where the operator sees them.
- **Open rows:** `decided_by` of such a decision begins with `fleet: `. What was agreed to is carried out, on or off.
- **Back:** Unset and restart. The decisions stay.

## Memory

### KARMAX_MEMORY_AUTOFILES

- **On:** Every 20 minutes KARMAX copies Claude Code's own memory files (`~/.claude/projects/*/memory/*.md`, but not `MEMORY.md`) into KARMAX memory, one memory per file, and forgets the memory when the file is deleted. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_MEMORY_OUTBOX=1`, and so GitLoom. It needs no model.
- **With:** Needs `KARMAX_MEMORY_OUTBOX`. Capped by `KARMAX_MEMORY_AUTOFILES_MAX`. Runs in the same 20-minute pass as `KARMAX_MEMORY_CAPTURE`. Directories in the sessions `Exclude` list are skipped.
- **Check:** Log `Claude's memory files` with a `files` result. Without the outbox: `KARMAX_MEMORY_AUTOFILES needs KARMAX_MEMORY_OUTBOX=1, which says where each file's memory is: the files are not read`. `karmax doctor` shows a `memory capture` line. Rows in `kv_memory`, group `memory-autofiles`, one per file.
- **Open rows:** When on, memories are written through the outbox and tagged `claude-memory`. A file that looks like a secret is refused. When turned off, no more syncs; memories and rows stay, and files deleted meanwhile are forgotten only when it is on again.
- **Back:** Unset and restart. The memories it made stay in memory.

### KARMAX_MEMORY_AUTOFILES_MAX

- **On:** Sets how many new or changed files one sync may add; if a sync would add more, it writes nothing at all. A whole number from 1; unset gives 50. `0`, a negative number or any other value also gives 50, with the start warning. Read at start: restart.
- **First:** `KARMAX_MEMORY_AUTOFILES=1`.
- **With:** Works only with `KARMAX_MEMORY_AUTOFILES`.
- **Check:** Over the cap, the log says `Claude's memory files wait for a person: ` followed by a message that names the value to set.
- **Open rows:** No state of its own. Over the cap, nothing is written and the sync is tried again every 20 minutes.
- **Back:** Unset and restart for 50. Nothing is left behind.

### KARMAX_MEMORY_CAPTURE

- **On:** Every 20 minutes (first pass 2 minutes after start) KARMAX reads your ended and idle Claude sessions and has a model propose facts to keep. At most 30 facts and 8,000 characters a day. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** A model to judge with. If the only model is the harness, `CLAUDE_CODE_OAUTH_TOKEN` must be set (from `claude setup-token`), or capture stays off for that start.
- **With:** Also makes every memory write treat its end exactly, like `KARMAX_MEMORY_RECONCILE` and `KARMAX_MEMORY_FACTS`. With `KARMAX_WORK` not off, each session's boundary comes from the record of work. With `KARMAX_MEMORY_SKILLS=1`, procedures become how-tos.
- **Check:** Log `capture: a pass` with `sessions` and `facts`. No model: `KARMAX_MEMORY_CAPTURE is on, but there is no model to judge with: sessions are not read`. `karmax doctor` shows a `memory capture` line. `karmax capture --dry-run <dir>` shows what would be kept and writes nothing. At the day's limit an alert titled `Memory capture stopped for today`.
- **Open rows:** When on, memories are written, and cursors and day counts are kept in `kv_memory` (groups `memory-capture`, `memory-capture-left` and a cursor group). When turned off, no more passes; cursors and facts still waiting stay.
- **Back:** Unset and restart. Memories it wrote stay.

### KARMAX_MEMORY_FACTS

- **On:** KARMAX keeps who said what as separate claims and works out what is true from them. Values: `on` (or `1`, `true`, `yes`); `told` (also uses a fact wherever every reader was told it); `mark` (notes stay as written, but notes they make out of date are marked and ended, and near repeats are not kept). Unset or the off words are off; any other value is off, with the start warning. Restart.
- **First:** A model to read notes, and GitLoom (facts go through the outbox). The `memory_tellings`, `memory_values`, `memory_names`, `memory_rooms`, `memory_said` and `memory_marks` tables come from migrations and stay empty until this is on.
- **With:** Turns on the same fact comparing as `KARMAX_MEMORY_RECONCILE`, exact ends, and the outbox sender even when `KARMAX_MEMORY_OUTBOX` is off. In `on` and `told`, chat memory learns claims instead of notes, and the memory rule is strict whatever `KARMAX_MEMORY_SCOPES` says; `mark` leaves that as it is set. Needed by `KARMAX_COMMS_REVISIONS` to revise memory.
- **Check:** `karmax memory marks` (and `karmax memory marks undo`). Logs `memory: a claim is not kept` and `memory: could not settle open facts`.
- **Open rows:** When on, the six tables, `memory_outbox` and `memory_history` fill. When turned off, the tables stay, notes already ended stay ended, and rows left in the outbox are still sent.
- **Back:** Unset and restart. Tables and ends already written stay.

### KARMAX_MEMORY_FACTCHECK

- **On:** `shadow`: beside every save that is compared with what is held, GitLoom's fact check (`POST /v1/facts/check`) is asked what the fact is (same, update, contradicts, undecided, new), and its verdict is counted against what the save did. No memory is written or changed by it, and no answer changes. The subject of each fact is looked up in the register of people, companies, projects, groups and topics (the `subject_*` tables); at start and once an hour companies (from the directory of people and the organisation profiles) and projects (from the pull requests in the record of work and the repositories named in full in `KARMAX_GITHUB_SCOPE` and `KARMAX_GITHUB_OWN_ONLY`) are added to it. Prompts and tools are as with the switch off. `fields`: as `shadow`, and the prompts of chat extraction and session capture, and `memory.ingest`, also ask for the subject's type, the kind and the field of each fact. `on` is `fields` for now: the check does not decide yet (docs/STRUCTURED-FACTS.md). Unset or any other value is off. Read when GitLoom is attached: restart.
- **First:** GitLoom with `GITLOOM_FACTS=1`. A GitLoom without the check, or whose index keeps no facts yet, is not asked again for 10 minutes. Saves are compared only with `KARMAX_MEMORY_RECONCILE`, `KARMAX_MEMORY_FACTS` or `KARMAX_MEMORY_CAPTURE`; without one of them there is nothing to count.
- **With:** At most 4 checks wait at once; a save beyond that is not checked (counted as `skipped=busy`). Each check costs one request to GitLoom (at most 2 s) and no model call in KARMAX. In `fields` and `on` the prompts get a few lines longer, so a model may word or choose facts differently; in `shadow` nothing that is saved changes. Names are read from memory: a change by `karmax memory subjects` or another process is seen within a minute.
- **Check:** Once a day, log `memory: factcheck (shadow) day` with counts only: `pair=<today>/<check>`, `kind=`, `subject=known|topic`, `known=person|company|project|group|topic` (the known ones by type), `unresolved` (a name the register does not know, or knows more than one of), `field` (records that have one; only with `fields` or `on`), `check=absent|timeout|error`, `lost_if_on` (the check would have dropped as said already a fact the save kept) and `topics` (subjects of the day not in any register). Debug log `memory: factcheck (shadow)` per save. Log `memory: subjects seeded` when something was added, with `companies`, `projects` and `boundaries_not_companies` (boundaries of the work map that no company has the name of). No texts, no names in the logs. `karmax memory subjects list` and `unresolved` show the register; `add` and `alias` change it with `--apply`.
- **Open rows:** The day's counts are in memory and lost on restart. Rows are kept in `subject_slugs` and `subject_aliases` (a person's folder is only worked out here, never given) and, for each unresolved name with where its note went, in `subject_unresolved`. When turned off, the rows stay and are not read or written by the fact check.
- **Back:** Unset and restart. The rows stay; they are the same tables `KARMAX_MEMORY_PEOPLE_DIRS` uses.

### KARMAX_MEMORY_FIND

- **On:** KARMAX keeps a local index of GitLoom memory, and a memory read adds single notes (numbers, work items) that the ranked search missed. On for `1`, `true`, `on` or `yes`; unset is off. Read when GitLoom is attached: restart.
- **First:** GitLoom. Without it the switch does nothing and says nothing. The `memory_find_docs` and `memory_find_notes` tables come from migrations. Run `KARMAX_MEMORY_SCOPES=shadow` first so you see what the added notes would show to whom.
- **With:** `KARMAX_MEMORY_SCOPES` filters what it adds.
- **Check:** Debug log `memory: find: added` with `notes` and `took`. Rows in `memory_find_docs` and `memory_find_notes`. The separate `memfind` tool reads each question with find off and on.
- **Open rows:** When on, the index is synced every 10 minutes. When turned off, the tables go stale but are not read.
- **Back:** Unset and restart. The tables stay; their rows can be deleted safely, because the index is only a copy.

### KARMAX_MEMORY_LIVE

- **On:** Memories that are read back get the current state of the work items they mention added beside them. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** The record of work (`KARMAX_WORK` on or shadow), so there are work items to read.
- **With:** Also adds state to tracker event payloads, which work routing then records.
- **Check:** Recalled memory text carries the added "now" and "as of" lines. No log line. It reads the `work_refs` table.
- **Open rows:** No tables of its own. The added lines are stripped before text is written back.
- **Back:** Unset and restart. Reads return to how they were.

### KARMAX_MEMORY_OUTBOX

- **On:** Every write to GitLoom memory is first queued in the local `memory_outbox` table, and counts as saved only once a read of the document shows it. Writes then survive GitLoom being down. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** GitLoom. The `memory_outbox`, `memory_sources` and `memory_history` tables come from migrations.
- **With:** Needed by `KARMAX_MEMORY_AUTOFILES`. `KARMAX_MEMORY_FACTS` uses the outbox without it. With `KARMAX_WORK=on` it also turns on notes for finished work.
- **Check:** `karmax doctor` shows a `memory writes` line. Logs `memory: writes go out again`, `memory: GitLoom refused a write for good; it is kept in quarantine` and `memory: writes have not reached GitLoom for over an hour`. Rows in `memory_outbox`.
- **Open rows:** When on, new writes queue as rows; saved rows are pruned hourly. When turned off, new writes go straight to GitLoom, but rows already queued are still sent. Rows in quarantine stay and are never sent.
- **Back:** Unset and restart. Pending rows drain by themselves. Quarantined rows stay until removed by hand.

### KARMAX_MEMORY_OUTBOX_PACE

- **On:** The least time between two write requests to one GitLoom namespace. GitLoom stores its whole index and archive again for every request, so the outbox puts what is due in one request (up to 500 memories and 200 KiB) and then waits this long. The first request after a quiet time goes at once. A time such as `30s` or `5m`; unset, and `1`, `true`, `on` or `yes`, are `60s`. `0` and the off words are no wait, and only the older limit of two requests a minute is left. Restart.
- **First:** `KARMAX_MEMORY_OUTBOX=1`, or `KARMAX_MEMORY_FACTS`.
- **With:** Does nothing for writes that do not go through the outbox. A flush (`memingest`) does not wait.
- **Check:** `karmax doctor` shows a `memory writes` line with how many are on their way. When GitLoom answers with a fault or a full disk, the outbox tries again after 1, 2, 4, 8 and then every 10 minutes, and tells you once: `Memories are waiting to be saved`.
- **Open rows:** None of its own; rows wait in `memory_outbox` and are read as memory meanwhile.
- **Back:** Unset and restart.

### KARMAX_MEMORY_PACK

- **On:** A Claude session started for a KARMAX task gets a pack in front of its prompt: whose work it is, the rules, the item, what else is open, notes and the newest memories, up to 9,000 characters. Later rounds get only what changed. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK=on`.
- **With:** Needs `KARMAX_WORK=on` for packs. Even without it, it adds pack tags to every memory write. It does not change who may read what: that is `KARMAX_MEMORY_SCOPES`. Only what a pack itself carries to somebody other than you is always strict.
- **Check:** Rows in `work_receipts`, one per pack. Log `a task's round starts without its pack` when one fails.
- **Open rows:** When on, receipts and tags are written. Which pack each session got is kept in memory only, so after a restart the whole pack is sent again. When turned off, receipts and tags stay.
- **Back:** Unset and restart. Tags already on memories stay; they are harmless.

### KARMAX_MEMORY_MERGE_SWEEP

- **On:** `on`: the three-hourly memory merge compares all notes by calculation, asks the model only about groups that look alike, and merges those it calls duplicates. A merged text that lacks a word of an original (small words, plurals and -ing aside), has them in another order, or adds one that no original has, is refused by code. Notes of two days, or of a day not known, are merged only when both name the same full date in their text. The merged note goes to the file of one of its originals, with the links of all. `shadow`: it only logs how many groups there are; no model is asked, nothing is changed, and the old pass does not run. `1`, `true` and `yes` are `on` too. Unset or the off words: the old pass, unchanged. Restart.
- **First:** Run `shadow`, then `karmax memory merge plan`, which reads the candidates in full, lists the largest groups and changes nothing.
- **With:** With GitLoom it needs `KARMAX_MEMORY_OUTBOX=1`; without that it logs so and merges nothing. `KARMAX_MEMORY_MERGE_CALLS` caps the calls to the model.
- **Check:** Log `memory-merge: looked at every note` with `entries` and `groups`, and `memory-merge: the run is over` with `run`, `merged` and `notes_gone`. `karmax doctor` lists merges set aside after 3 failures.
- **Open rows:** `memory_merge_pairs` holds what was judged, `memory_merge_undo` the replaced notes in full, for 60 days (with the switch off too), or until a message one of them came from is deleted, which ends the undo of that merge.
- **Back:** Unset and restart. `karmax memory merge undo <run>` puts back what one run replaced; the run's name is in the log. Going back to an older build after `on`, or after an undo: first unset the switch and restart this build. Then run `karmax memory merge undo <run>` for every run you want undone, as older builds do not have that command. Then wait until the outbox has no unsaved rows: `SELECT count(*) FROM memory_outbox WHERE status IN ('pending','posted')` must give 0, and stop the daemon right after it does, before anything new is queued. An older build does not know the field `whole` on the rows of a merge or an undo, and can drop a fact when it sends one that still waits.

### KARMAX_MEMORY_MERGE_CALLS

- **On:** How many times one run of `KARMAX_MEMORY_MERGE_SWEEP=on` may ask the model; unset is 3, the least is 1. A run without candidates asks none. Restart.
- **First:** `KARMAX_MEMORY_MERGE_SWEEP=on`; without it this does nothing.
- **With:** The loop's time limit of 14 minutes stands whatever this says.
- **Check:** `model_calls` in the log line `memory-merge: the run is over`.
- **Open rows:** None.
- **Back:** Unset and restart.

### KARMAX_MEMORY_RECONCILE

- **On:** Each new fact is compared by a model with the facts already held: repeats are skipped, facts now out of date are marked, and the rest is kept. On for `1`, `true`, `on` or `yes`. `merge` also overwrites the old fact, and the code says it is for measuring, not for use. Unset or the off words are off; any other value is off, with the start warning. Restart.
- **First:** A decision model.
- **With:** Turns on exact ends for memory writes. With `KARMAX_WORK=on` it turns on notes. `KARMAX_MEMORY_FACTS` turns on the same comparing even when this is off.
- **Check:** Rows in `memory_history` (was, became, why). Log `memory: could not compare a fact with what is held; keeping it as new`.
- **Open rows:** When on, facts in GitLoom are changed and ended. When turned off, writes are plain adds again unless `KARMAX_MEMORY_CAPTURE` or `KARMAX_MEMORY_FACTS` is on. Facts already ended or overwritten stay that way.
- **Back:** Unset and restart. Merges are not undone; `memory_history` keeps what was there before.

### KARMAX_MEMORY_PEOPLE_DIRS

- **On:** `on`: a note about a person goes to their folder, `facts/people/<person>/` (`profile.md`, `personality.md`, `rules.md`, `facts.md`, `history.md`), and what ends to `incidents/yyyy/mm/<person>.md`; `rules.md` is only written with `KARMAX_MEMORY_SCOPES=on`, and only with what you said or wrote yourself: any other rule about a person goes to `facts.md` with its tags, where a search finds it as before; a project, decision or reference note stays where it is and is linked to the person. The person is found by full name, by an alias only one person has, or by the chat it came from, never by a similar name or by a first name that somebody else known has too; a name nobody has is filed as before and counted (`karmax memory people unresolved`). `shadow`: notes are filed as before, and the log shows where each would have gone. `1`, `true` and `yes` are `on` too. Unset or the off words are off; any other value is off, with the start warning. Restart.
- **First:** The directory of people (`karmax people`), with handles or full names. Run `shadow` first.
- **With:** Chat extraction also asks the model for the kind of each fact, which picks the file. With it not off, public posts are also checked against every name and alias in the directory of people, except your own. `karmax memory people move --apply` refuses unless it is `on`, or every move of the plan leads out of a person's folder (the way back). A rule comes out of a `rules.md` only with `KARMAX_MEMORY_SCOPES=on` and if nobody but you may read it afterwards, also by an undo; else the line is refused with the reason.
- **Check:** Log `memory: people dir (shadow)` with the path and where it would have gone. While it is `on`, only you read a `rules.md`, and the store's own agent (`Ask`) answers only you.
- **Open rows:** `subject_slugs`, `subject_aliases` and `subject_unresolved` (type `person`), `memory_path_aliases`, `memory_moved_facts` and `memory_moves`. Notes already in a folder stay there when it is turned off.
- **Back:** Unset and restart. New notes are filed as before; folders stay readable.

### KARMAX_MEMORY_SCOPES

- **On:** `on`: anyone but you sees only memories said in their own chat or marked for everyone in their boundary. A session's `recall_memory`, `save_memory` and `find_skill`, and its `karmax memory search`, answer for the turn it is on at that moment; an answer whose turn is over is not given. What a turn started and left running is told nothing in the turn of somebody with other rights: before such a turn the session's process is started over and the conversation resumed, which ends background commands of the earlier turn. The log says so, and the turn is told. Turns of people with different rights share no session: your turns keep the sessions they have, each other chat goes on in one of its own, told once the last messages of that chat, and events of nobody known share one. That is up to one Claude process for each chat that writes, within `harness.max_live` (6): beyond it a new one closes the one idle longest, which is resumed when it is written to. When more chats than that write at the same moment, all their processes run, the log says once that `max_live` is passed, and within a minute after their turns the idle ones are closed until the limit holds: other chats' first, your chat with an agent last. A loop's warm sessions and the sessions behind `claude-code` models are kept apart in the same way. When an agent's turn runs on its API model instead, a turn that is not yours starts without the shared conversation, is told the last messages of its own chat, and leaves nothing in the shared one. `shadow`: nothing is held back, but the log shows what would be. `count`: nothing is held back, and only numbers are logged, for each kind of turn. `1`, `true` and `yes` are `on` too. Unset or the off words are off; any other value is off, with the start warning. Restart.
- **First:** For `on`, every reader in the code must say who asks; otherwise `on` stays shadow and logs `memory: scopes stay in shadow: some code still reads memory without saying who asks`. An operator: with no chat known as yours, or none whose messages are proven (`WHATSAPP_WEBHOOK_SECRET` for WhatsApp, `inbound_token` for a webhook channel), and `KARMAX_PEOPLE` not on, `on` is not in force, memory is read as before, and the log and the app say why. Name a server of `harness.mcp_servers` that reads the same store by itself in `harness.memory_server`, or take it out: this rule does not reach it. With `on` and `count` KARMAX's own stands in its place, under its name; with `count` it still answers reads when KARMAX does not within about half a minute, and saves only when KARMAX surely did not take them; the log says once that it answered. Run `count` or `shadow` first.
- **With:** Filters what `KARMAX_MEMORY_FIND` adds. `KARMAX_PEOPLE=on` makes the rule strict whatever this says; `KARMAX_MEMORY_PACK` does not. With `KARMAX_WORK=on`, any value but off and `count` turns on notes.
- **Check:** Log `memory: scopes: would withhold` with the memory ids; with `count`, `memory: scopes: counted, nothing held back`, at most every 10 minutes.
- **Open rows:** No state; it only filters reads.
- **Back:** Unset and restart. Nothing is left behind.

### KARMAX_MEMORY_SKILLS

- **On:** KARMAX keeps how-tos (procedures) as memory documents under `skills/howto/` and offers the best match to work about to start. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** GitLoom, a decision model (to join duplicates), and your approval for how-tos it holds back.
- **With:** Changes capture, the folding of finished work, the memory ingest tool, delegation and Claude Code sessions. While on, people other than you never see how-tos.
- **Check:** `karmax memory howtos --dry-run` lists them and writes nothing. Log `how-tos compared`. With it off, saving says `how-tos are off (KARMAX_MEMORY_SKILLS)`.
- **Open rows:** When on, how-to documents and rows for held how-tos (in `kv_memory`) are written. When turned off, held how-tos wait, and existing how-to documents come back in ordinary reads, also to people other than you unless scopes hold them back.
- **Back:** Unset and restart. Documents and held rows stay.

## Work

### KARMAX_WORK

- **On:** KARMAX keeps a record of live work (items, their events, notes and owners) and places incoming events on items. `shadow` writes the record and routes events; `on` (or `1`, `true`, `yes`) also makes each turn wait up to 8 seconds to learn its item and lets memory fold in finished work. Unset or the off words are off; any other value is off, with the start warning. Read once at start: restart.
- **First:** The work tables come from migrations. A decision model is optional; without one, the log says `no decision model; only facts put two events on one item`. Changes that need your approval need WhatsApp set up with a private operator chat.
- **With:** Base of every `KARMAX_WORK_*` switch. `KARMAX_WORK_CLAIMS` and `KARMAX_MEMORY_PACK` need `on`; `KARMAX_SELFCHECK` needs `on` or `shadow`.
- **Check:** Log `placing events on work items` with `mode`. `karmax work status` prints the mode and whether claims are enforced. Tables `work_items` and `work_events`.
- **Open rows:** When on, if another install already keeps the record, it writes nothing and `karmax work status` says so. When turned off, writes are refused, rows stay, and the next start sends rows still queued for GitLoom once.
- **Back:** Unset and restart. All work tables and rows stay.

### KARMAX_WORK_ACTOR

- **On:** Tells the `karmax work` command which session runs it (`kind:session`, kind one of `operator`, `orchestrator`, `loop`, `task`, `fleet`). The `--as` flag overrides it. Set but empty means "not the operator". Read by the command: no restart.
- **First:** Nothing. KARMAX sets it itself for sessions it starts, and for the daemon (`orchestrator:daemon`). Do not set it by hand.
- **With:** Useful only with `KARMAX_WORK` on or shadow.
- **Check:** A session that tries to act as the operator gets `KARMAX started this session, so it does not act for the operator; name yourself with --as kind:session`.
- **Open rows:** None; it only labels who asks.
- **Back:** Unset it in the shell. Nothing is left behind.

### KARMAX_WORK_ANSWER_WAIT

- **On:** How long a person who asked something waits for the item's owner to answer before today's route answers. A positive duration; unset, `on`, `1`, `true` or `yes` gives 2m. It cannot be off: `0`, `0s`, the off words, a negative or any other value give 2m, with the start warning, and it is named in `work: settings that cannot be read are left as they were`. Restart.
- **First:** `KARMAX_WORK=on` and `KARMAX_WORK_CLAIMS=1`.
- **With:** Needs `KARMAX_WORK_CLAIMS`. The only wait left when `KARMAX_WORK_BEGIN_WAIT=off`.
- **Check:** The `answer_wait` field of `work: one actor per event`.
- **Open rows:** At start, promises older than the longer of take-up and this wait lapse, so a smaller value lapses more.
- **Back:** Unset and restart for 2m.

### KARMAX_WORK_BEGIN_WAIT

- **On:** How long an owner has to begin work on a question before today's route takes it. A positive duration; unset, `on`, `1`, `true` or `yes` gives 1m; `off`, `0`, `0s`, `false` or `no`, in any case, turns this wait off. Any other value gives 1m, with the start warning. Not used for items you own. Restart.
- **First:** `KARMAX_WORK=on` and `KARMAX_WORK_CLAIMS=1`.
- **With:** Needs `KARMAX_WORK_CLAIMS`. With `off`, only `KARMAX_WORK_ANSWER_WAIT` applies.
- **Check:** Not logged, except the start warning for a value it does not know.
- **Open rows:** Applies to the questions the regular sweep looks at.
- **Back:** Unset and restart for 1m.

### KARMAX_WORK_CANDIDATES

- **On:** The most open items offered to the model in one routing question. A whole number from 1; unset gives 12. `0`, a negative number or any other value keeps 12, with the start warning, and is named in `work: settings that cannot be read are left as tuned`. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** `KARMAX_WORK_OLD` takes one of these places. Not used for system events while `KARMAX_WORK_NO_ASK_SYSTEM` is on.
- **Check:** The items the model saw are stored in the `doc` column of `work_decisions`.
- **Open rows:** Only new decisions, and decisions still waiting for the model, use it.
- **Back:** Unset and restart for 12.

### KARMAX_WORK_CHAT_TEXT

- **On:** For a chat message whose text field is empty, routing reads its words from another source, and if there are none it tells the model there is no text. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** none.
- **Check:** No log line. `karmax work routes` shows the decisions.
- **Open rows:** Only new decisions, and decisions still waiting for the model.
- **Back:** Unset and restart. Nothing is left behind.

### KARMAX_WORK_CLAIMS

- **On:** Exactly one of an item's owner and today's route acts on each event: the owner gets time to take it up or answer, then the route acts. Items owned by the orchestrator get a session of their own. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK=on` (shadow is not enough, and nothing warns). The harness, for separate sessions per item. fleetctl, for items owned by a fleet agent.
- **With:** Needs `KARMAX_WORK=on`. Enables `KARMAX_WORK_TAKE_UP`, `KARMAX_WORK_ANSWER_WAIT`, `KARMAX_WORK_URGENT_WAIT`, `KARMAX_WORK_BEGIN_WAIT` and `KARMAX_WORK_SESSIONS`. Needed for `KARMAX_WORK_UNSURE` to tell anyone.
- **Check:** Log `work: one actor per event` with `take_up`, `answer_wait` and `sessions`. `karmax work status` shows `claims enforced: true`.
- **Open rows:** At start, promises older than the longer of the take-up and answer waits lapse and nobody acts on them: `work: promises older than the longest wait lapsed at start; nobody acts on them`. When turned off, the rows stay in `kv_memory` (kept 30 days) and are not read.
- **Back:** Unset and restart. Owner and route may both act again, as before.

### KARMAX_WORK_CONTEXT

- **On:** The routing question also shows the model up to 3 earlier messages of the same chat, and for each item whether it holds a message of this chat and how long ago. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** none.
- **Check:** No log line. Compare routing in `karmax work routes --count` before and after.
- **Open rows:** Only new decisions, and decisions still waiting for the model.
- **Back:** Unset and restart. Nothing is left behind.

### KARMAX_WORK_MODEL

- **On:** Names the model version the routing cut-offs were tuned for. When the decision model reports another version, the daemon warns once per version. It does not choose a model. Any text; unset skips the check. Restart.
- **First:** `KARMAX_WORK` on or shadow, and a decision model.
- **With:** none.
- **Check:** Log `work: routing was tuned for another model version; its cuts may not hold` with `tuned` and `answered`.
- **Open rows:** None.
- **Back:** Unset and restart.

### KARMAX_WORK_NO_ASK_SYSTEM

- **On:** On when unset. A system's event with no person's comment is never sent to the model, and starts its own item unless a fact placed it. `0`, `false`, `off` or `no`, in any case, turns it off; unset, empty or the on words leave it on. Any other value leaves it on, with the start warning. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** While on, `KARMAX_WORK_STICKY`, `KARMAX_WORK_UNSURE`, `KARMAX_WORK_OLD`, `KARMAX_WORK_CONTEXT`, `KARMAX_WORK_CANDIDATES` and `KARMAX_WORK_QUOTE_FACT` do nothing for system events.
- **Check:** `karmax work routes --count` shows the reason `a system's event is not asked about`.
- **Open rows:** Events already placed keep their items either way.
- **Back:** Unset and restart: that turns it on. Turning it off costs model calls.

### KARMAX_WORK_OLD

- **On:** If no item in the shortlist is one the message names (by number, a rare word of its title, or a person only it has) and has been quiet for over 12 hours, the last place goes to such an item. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** Takes a place out of `KARMAX_WORK_CANDIDATES`; it does not add one.
- **Check:** The `old_place` field in the `doc` column of `work_decisions`.
- **Open rows:** Only new decisions, and decisions still waiting for the model.
- **Back:** Unset and restart. `old_place` stays in decisions already stored; harmless.

### KARMAX_WORK_QUOTE_FACT

- **On:** A reply that quotes, by id, a message already on a live item joins that item, however old the quote; without it, only quotes within 6 hours join. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow. The sender must be verified.
- **With:** none.
- **Check:** `karmax work routes --count` shows the reason `quotes a message of the item`.
- **Open rows:** Finished items are never joined this way.
- **Back:** Unset and restart. Joins already made stay.

### KARMAX_WORK_SESSIONS

- **On:** How many separate sessions for items owned by the orchestrator may run at once; `0` means none, so every turn runs in the main session. A whole number from 0; unset gives 4. A negative number or any other value gives 4, with the start warning. Restart.
- **First:** `KARMAX_WORK=on`, `KARMAX_WORK_CLAIMS=1` and the harness.
- **With:** Needs `KARMAX_WORK_CLAIMS`.
- **Check:** The `sessions` field of `work: one actor per event`.
- **Open rows:** At the cap, the least recently used idle item session is closed; if none is idle, the new item runs in the main session, without a log line.
- **Back:** Unset and restart for 4.

### KARMAX_WORK_STICKY

- **On:** In one chat, a message goes to the one item whose last message in that chat is at most this old, unless the model joins another item or clearly chooses new. A positive duration such as `30m`; `on`, `1`, `true` or `yes` is `30m`; unset, `0`, `0s` or the off words are off. Any other value is off, with the start warning. Restart.
- **First:** `KARMAX_WORK` on or shadow.
- **With:** Needed for the second half of `KARMAX_WORK_UNSURE`.
- **Check:** `karmax work routes --count` shows the reason `the last message of the item in this chat is recent`.
- **Open rows:** Joins made stay when it is turned off.
- **Back:** Unset and restart. Move a wrong join with `karmax work split <item> <event>`.

### KARMAX_WORK_TAKE_UP

- **On:** How long an item's owner has to take up news that asks nothing before today's route acts on it. A positive duration; unset, `on`, `1`, `true` or `yes` gives 30m. It cannot be off: `0`, `0s`, the off words, a negative or any other value give 30m, with the start warning, and it is named in `work: settings that cannot be read are left as they were`. Restart.
- **First:** `KARMAX_WORK=on` and `KARMAX_WORK_CLAIMS=1`.
- **With:** Needs `KARMAX_WORK_CLAIMS`.
- **Check:** The `take_up` field of `work: one actor per event`.
- **Open rows:** At start, promises older than the longer of this and the answer wait lapse, so a smaller value lapses more.
- **Back:** Unset and restart for 30m.

### KARMAX_WORK_UNSURE

- **On:** Two rules. When the model is sure a message is not new work but no item is clear enough, the message is kept on the likeliest live item of its chat (one with a message in the last 30 minutes) and marked `unsure` for the owner to settle. A long sticky join that shares no rare word with the item is also marked `unsure`. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow, `KARMAX_WORK_CLAIMS=1` so the owner is told, and `KARMAX_WORK_STICKY` for the second rule.
- **With:** Without `KARMAX_WORK_CLAIMS` the log says `KARMAX_WORK_UNSURE: without KARMAX_WORK_CLAIMS no owner is told of an unsure message, so it is only recorded`. Without `KARMAX_WORK_STICKY` it says `KARMAX_WORK_UNSURE: its sticky part needs KARMAX_WORK_STICKY`.
- **Check:** `karmax work routes --count` shows the reason `not new, not sure which: the likeliest item of this chat`. Rows in `work_events` with `how = 'unsure'`.
- **Open rows:** An unsure message gives its item nothing (no refs, summary or reopen) until it is settled. When turned off, unsure rows stay unsure until someone settles them.
- **Back:** Unset and restart. Settle leftovers with `karmax work settle <item> <event> <into|new>`.

### KARMAX_WORK_URGENT_WAIT

- **On:** How long an owner has for something urgent before today's route acts. A positive duration; unset, `on`, `1`, `true` or `yes` gives 2m. It cannot be off: `0`, `0s`, the off words, a negative or any other value give 2m, with the start warning. Restart.
- **First:** `KARMAX_WORK=on` and `KARMAX_WORK_CLAIMS=1`.
- **With:** Needs `KARMAX_WORK_CLAIMS`.
- **Check:** Not logged, except the start warning for a value it does not know, and no command shows it.
- **Open rows:** Applies to new urgent events.
- **Back:** Unset and restart for 2m.

## People and sessions

### KARMAX_PEOPLE

- **On:** KARMAX decides by the sender, not by the chat, who is the operator. Other people and groups get closed sessions of their own (circles), and a model call or session that names no circle is refused. `shadow` keeps the chat deciding and logs differences; `on` (or `1`, `true`, `yes`) lets the sender decide. Unset or the off words are off. Any other value is off, with the start warning; it does not stop the daemon. `on` with no operator set still stops the daemon from starting. Restart.
- **First:** An operator, set with `karmax people set-operator <channel> <id>` or a private chat in `WHATSAPP_OPERATOR_CHATS`. With WhatsApp, your WhatsApp id must be known: start once with `shadow` and send a direct message. A login for separate sessions: `CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`, unless the harness may fall back to the API.
- **With:** `on` makes the memory and tool rules strict, whatever `KARMAX_MEMORY_SCOPES` says. Not tied to `KARMAX_WORK`.
- **Check:** `karmax people preview` shows what `on` would change and changes nothing (it reads its own shell's environment). In shadow, log `people: the sender decides otherwise than the chat`. With `on`, log `a model call or a session was refused`. `karmax doctor` shows an `Other circles` line.
- **Open rows:** When turned on, timers, jobs, tasks and waits that do not say whose they are are parked: left as they are and skipped. You get one list of them to answer, sent again after 72 hours. When turned off, the parked rows run again.
- **Back:** Unset (or `off`) and restart. People tables and learned ids stay. Anything parked starts running again, even after a long time.

### KARMAX_SESSION

- **On:** Marks a Claude session as started by KARMAX: the `karmax` Claude Code hook then does nothing for it. Any non-empty value is on. It is a marker KARMAX sets for its own children, not a switch, so the switch reader leaves it alone. Read by the hook each time: no restart.
- **First:** Nothing. KARMAX sets `KARMAX_SESSION=1` for the sessions it starts.
- **With:** none.
- **Check:** The hook does nothing for that session. There is no log line.
- **Open rows:** None.
- **Back:** Unset it in that session's environment. Never set it in your own shell: the hook would stop working for your own sessions.

## Self-check and tools

### KARMAX_SELFCHECK

- **On:** KARMAX watches itself: it reads its own error logs and failed model calls, records faults as work items, and wakes the agent. It also keeps versions of configs and recipes, and adds standing self-care orders to agent prompts. On for `1`, `true`, `on` or `yes`; unset is off. Restart.
- **First:** `KARMAX_WORK` on or shadow. Without it the log says `KARMAX_SELFCHECK is on, but faults are not looked for`, while the prompt orders and version keeping still run.
- **With:** Needs `KARMAX_WORK`. While it runs, `KARMAX_JEV_DAILY` leaves telling of a "no credits" outage to it. Reads the record `KARMAX_SELFSHIP` writes.
- **Check:** Rows in `selfcare_rows`. Copies in the `versions` folder under `selfcare` in the state directory.
- **Open rows:** When turned off, nothing new is written; rows, files and work items stay.
- **Back:** Unset and restart. The prompt orders go away.

### KARMAX_SELFSHIP

- **On:** KARMAX may replace its own binary through the `packaging/ship/karmax-ship` script. While a ship asks, new event turns are held back, for at most an hour. The browser token is refused on the operator's routes, so a session cannot approve its own ship. The daemon takes `1`, `true`, `on` or `yes` as on, and unset as off, but the `karmax-ship` script reads it itself and is on only for exactly `1`, so set `1`. Restart.
- **First:** Set it in the daemon's environment and in `ship.env`, and set the script's `KARMAX_SHIP_*` settings (see `packaging/ship/INSTALL.md`). Each ship needs your approval (`karmax selfcare approved <revision>`).
- **With:** Feeds `KARMAX_SELFCHECK`.
- **Check:** `karmax-ship status` prints `on` or `off`. With it off, `karmax-ship ship` fails with `off; KARMAX_SELFSHIP is not 1`. A browser token on the operator's routes gets 403 `not available with the browser token`.
- **Open rows:** No table. The script keeps exports, database copies and `ships.jsonl` on disk.
- **Back:** `systemctl --user disable karmax-ship-recover.service`, set `KARMAX_SELFSHIP=` in both files, and restart. If `karmax-ship status` says `a ship did not end; run recover`, run `karmax-ship recover` first. A restored binary keeps the database the newer one migrated.

### KARMAX_JEV_DAILY

- **On:** Paid calls to the decision model are counted per day (UTC) and refused once a use reaches its share of the limit. `5000` is calls a day, `5000,20000000` is calls and tokens, `,20000000` is tokens only; `_` may separate digits. `0` allows no call. Unset, `off`, `false` or `no` is no limit. Any other value is no limit too, with the start warning, and you are told. Read at start: restart.
- **First:** Look at the spend so far with `karmax jev` and pick a limit well above it.
- **With:** While `KARMAX_SELFCHECK` runs, it tells of a "no credits" outage instead.
- **Check:** `karmax jev` prints the limit (or `no daily limit (KARMAX_JEV_DAILY is not set)`) and spend per day. A value it does not know logs an error that starts `KARMAX_JEV_DAILY cannot be read` and carries the start warning; the limit is then none. Table `jev_spend`.
- **Open rows:** Spend is recorded in `jev_spend` with or without a limit; with a limit, every call is counted in the database at once.
- **Back:** Unset and restart. The `jev_spend` rows stay and `karmax jev` still shows them.

### KARMAX_CONTEXTBENCH_GITLOOM

- **On:** `karmax contextbench run` seeds and searches a throwaway GitLoom memory server at this URL instead of KARMAX's own store. The `--gitloom-url` flag overrides it. Unset uses the local store. Read by the command: no restart.
- **First:** The URL must be on this machine (`127.0.0.0/8`, `::1` or `localhost`). `KARMAX_CONTEXTBENCH_GITLOOM_TOKEN` must be set.
- **With:** Needs `KARMAX_CONTEXTBENCH_GITLOOM_TOKEN`.
- **Check:** The run's report names the GitLoom backend.
- **Open rows:** Each run makes fresh namespaces whose names start with `contextbench-` on that server. The daemon's database is not touched.
- **Back:** Unset it. The namespaces stay on the GitLoom server; nothing deletes them.

### KARMAX_CONTEXTBENCH_GITLOOM_TOKEN

- **On:** The API key for the GitLoom server named by `KARMAX_CONTEXTBENCH_GITLOOM` or `--gitloom-url`. There is no flag for it. Read by the command: no restart.
- **First:** A URL must be set; without one the token is ignored. Pass it as a secret in the command's environment, never in a file.
- **With:** Used only with `KARMAX_CONTEXTBENCH_GITLOOM` or `--gitloom-url`.
- **Check:** With a URL and no token the run fails with an error that starts `no GitLoom token: set` and names this switch.
- **Open rows:** None.
- **Back:** Unset it. Nothing is left behind.

## Not what the name says

Values are no longer one of these: every switch reads on, off and its levels the same way (see the top).

- `KARMAX_COMMS_REQUIRE_TOKEN`: it does not add token checks; tokens are checked whenever set. It only makes a channel with no token refuse everything.
- `KARMAX_COMMS_SEND_ONCE`: more than removing duplicates; a send of unknown outcome is held for you, not retried.
- `KARMAX_COMMS_REVISIONS`: an edit or deletion of a message KARMAX never stored is dropped.
- `KARMAX_MEMORY_AUTOFILES`: does nothing at all without `KARMAX_MEMORY_OUTBOX=1`; only a log line says so. A deleted file makes KARMAX forget its memory.
- `KARMAX_MEMORY_AUTOFILES_MAX`: all or nothing; one file over the cap blocks the whole sync. It counts changed files too.
- `KARMAX_MEMORY_CAPTURE`: also changes how every memory write ends; and its "sessions" are your Claude sessions on disk, not chats. Silently off without `CLAUDE_CODE_OAUTH_TOKEN` when the harness is the only model.
- `KARMAX_MEMORY_FACTS`: three different modes in one switch; it also runs the comparing of `KARMAX_MEMORY_RECONCILE` and the outbox without their switches.
- `KARMAX_MEMORY_FIND`: does nothing without GitLoom, and says nothing.
- `KARMAX_MEMORY_LIVE`: also changes tracker events and work routing, not only memory reads.
- `KARMAX_MEMORY_FACTCHECK`: `on` is still only `fields`: the check decides nothing. `fields` is no dry run: its longer prompts can change what is saved.
- `KARMAX_MEMORY_OUTBOX`: turning it off does not stop sending what is already queued.
- `KARMAX_MEMORY_OUTBOX_PACE`: off is not "do not send"; it only takes the wait away.
- `KARMAX_MEMORY_PACK`: even without `KARMAX_WORK=on` it tags every memory write.
- `KARMAX_MEMORY_RECONCILE`: `merge` gives worse answers; the code says it is for measuring, not for use.
- `KARMAX_MEMORY_SCOPES`: `on` can silently stay shadow.
- `KARMAX_MEMORY_SKILLS`: the code calls them how-tos. Turning it off removes a protection: how-tos become visible to others.
- `KARMAX_WORK`: `shadow` is not a dry run: it writes the record and routes events.
- `KARMAX_WORK_ACTOR`: proves nothing; set but empty means "not the operator".
- `KARMAX_WORK_CLAIMS`: not about claims as such; it makes one actor answer each event and opens sessions per item. No effect under `KARMAX_WORK=shadow`, with no warning.
- `KARMAX_WORK_MODEL`: does not choose a model in the daemon; it only drives a warning.
- `KARMAX_WORK_NO_ASK_SYSTEM`: on when unset; unsetting it turns it on.
- `KARMAX_WORK_OLD`: does not reopen old items or route old messages; it keeps one shortlist place for an old item the message names.
- `KARMAX_WORK_CHAT_TEXT`: changes no stored text; only what routing reads.
- `KARMAX_WORK_CANDIDATES`: `0` does not mean off or unlimited; it keeps 12, with the start warning.
- `KARMAX_WORK_UNSURE`: two rules in one; without `KARMAX_WORK_CLAIMS` messages become unsure and nobody is told.
- `KARMAX_PEOPLE`: `shadow` is not inert: it learns ids and writes proposals. Turning it off runs everything it parked.
- `KARMAX_SESSION`: a marker KARMAX sets, not a feature; set in your own shell it switches the hook off for you.
- `KARMAX_SELFCHECK`: without `KARMAX_WORK` it still changes prompts and keeps versions, but finds no faults.
- `KARMAX_SELFSHIP`: also locks the browser token out of the operator's routes.
- `KARMAX_JEV_DAILY`: `0` blocks every call, approvals too; it also takes a token budget.
- `KARMAX_CONTEXTBENCH_GITLOOM`: not a daemon switch; only a default for one command.
