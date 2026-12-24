# Track Q: how-tos as skills (plan, 2026-12-24)

Goal: every procedure ("how we deploy X", "how to renew Y") is one GitLoom skill, and work that needs it finds it
first. All of it is behind `KARMAX_MEMORY_SKILLS=1`; unset, nothing changes.

## The document

`skills/howto/<slug of the name>.md`: `# name`, a "When to use" line, numbered steps, and the name and the example
requests as `cues`. It holds no `## ` heading, so to the rest of the memory package it is one fact: its audience, its
queued write and its history work as they do for any fact. SDK v0.6.1 has `NewMemory.Cues` and `RecallOptions.Tiers`, so
no raw HTTP is needed. `StoreSkills` is not used: it carries no `occurred_at` and would go round the outbox.

## Writing (`internal/memory/howto.go`)

- `Manager.SaveHowto(ctx, Howto, MemoryEntry) (Saved, error)`. A how-to without a name, a when, steps or three
  different examples is refused, and the message names what is missing. Every field is masked before the path is made.
- Which file: an exact read of the path its name gives (with a hash of the name when the path loses part of it: "C++"),
  then a search of `tiers=skills`. `HowtoJudge` says for each one found, with both texts in view, whether the goal and
  the named system are the same, each at 0.8 or more; else it is another procedure and gets a second file.
- An update replaces only when it shares at least half of the old steps, whatever the judge says. A telling that drops a
  step waits for the operator and names the step; one told earlier than the document never replaces it.
- What a document said before stays in the local history. `karmax memory howtos versions <id>` lists it, and
  `restore <id> <version>` asks the operator to bring it back. `show <id>` prints a how-to in full.
- What waits: one that reads like an attack, drops steps, would change a document that is the operator's or whose teller
  is not known (which counts as the operator's), or was asked for with `restore`. At most five wait from one source.
  Each is an approval (`howto.keep`) with the whole text and its example requests. Only the operator's own message in
  their direct chat, proven as for a change of the work record, or a paired phone approves it; the API tokens, which
  sessions hold, do not. No turn carries it out: the runtime files it within a minute. One notice a day says how many
  wait. `howtos waiting` and `no <id>` show and drop them; no command says yes, and no text to a model names a way to.
- A telling dated in the future counts as told now. What a step gives a command as a password is masked
  (`safety.MaskCommands`).
- One writer at a time on a database, across processes (`KVClaim`), and each write knows what the last one said.
- Who may replace: the operator, or a writer with the same audience and boundary (the reconciler's rule). Anyone else's
  gets a path of its own, so a chat can neither rewrite nor learn of a how-to it may not see.
- What an outage leaves apart (`howtosweep.go`): when the judge or GitLoom does not answer, the how-to gets a file of its
  own, marked "Not compared yet", and a row in a local list. `Manager.JoinHowtos` compares at most five a pass and stops
  at the first failure; the runtime runs it every 10 minutes. One that is held already is joined to that file (the later
  telling wins) and its own file is forgotten; any other loses its mark. Only the judge says that how-tos of different
  names are one, even when their steps are the same words.

## New phones

`POST /api/devices/pair` needs the full token, and a paired phone speaks as the operator. So once a phone is paired the
operator's own chat gets a notice with its name and `karmax device revoke <id>` (the app has it too), and for 24 hours
(`api.NewPhoneWait`) that phone cannot approve anything. It may still say no.

## Sessions and memory

A session's token opens `/api/memory/entries`. Behind the shared token it carries a signed name (`internal/sessiontoken`):
one run of a supervisor's session, which reads as whoever its running turn answers, or the source of the work a
one-off process was started for. Between turns, without a name or with one that is not signed it reads as nobody known.
With `KARMAX_PEOPLE=on` or `KARMAX_MEMORY_PACK=1` the rule of `KARMAX_MEMORY_SCOPES=on` holds for these reads even when
scopes are off.

### Tools

The same holds for every tool a session calls over the API. What reads memory
reads as whoever the session's running turn answers (`memory.WithAsker`). What
cannot be cut to one chat (the profile, the chat summaries, other sessions,
all WhatsApp chats) is refused unless the session answers the operator, and a
tool that shows one chat shows a chat its own. Between turns nobody is known,
and nobody sees any of it. `TestEveryToolSaysWhatItReads` fails for a new tool
without a class.

Every tool has one class in `internal/toolscope`, and the walk fails for one that
has none. The check runs for a session's token, for a tool granted to a turn
(`--turn`) and for the engines inside KARMAX. With `KARMAX_PEOPLE=on` a turn that
answers somebody else than the operator, in a chat or a group, is also refused the
operator's own data, reads and writes: mail, calendar, tasks, approvals, files, the
shell, their place. Loops, sweeps, KARMAX's own work, and mail, GitHub and
calendar events that reached the operator's account, are as before. The operator
lifts single tools, or marks accounts as the company's, under `for_others:` in
karmax.yaml.

### The record of live work

A session with a signed name uses `/api/work/*` under that name
(`internal/api/worksession.go`). Without one, or once its process is gone,
everything is refused, reads too.

- `by`, the session, the audience and the operator flag come from the name and
  the running turn. A body that says otherwise is refused, not corrected.
- Between turns a session sees the items it owns and nothing else.
- Only the owner updates, finishes or releases an item. One that nobody has, or
  that was only handed to the orchestrator, is claimed first. A live owner is
  not displaced.
- `check_passed` and `successes` are the check's to say.
- A join and a split write who did it. Splitting the join's line undoes the
  join, and joining again undoes a session's split.
- `map` and `dismiss` ask the operator. `install/take`, `routes` and
  `routes/mark` are refused.

## Writers

- `memory.ingest`: `kind=howto` with `name`, `when`, `steps`, `examples`.
- `chatmemory.Capturer` and `workfold.Folder`: at most one a pause, or a finished item.
- Not the chat syncer: it reads what other people write, and a how-to steers what KARMAX does.

## Reading

`Manager.HowtoNote(ctx, task, asker)`: the best match only, under a heading of its own, in at most 1,500 characters: the
whole how-to, or, when it is longer, its name and the command that prints it, never a part. It is shown when the judge
says that it is for this task (0.7 or more). With no judge: when GitLoom's score is 0.5 or more and the task names more
than half of what its name, or one of its examples, is about; else nothing. Used by task rounds, `claude_code.call`
(delegations, harness loops, a loop's Harness step), and scheduled or timer turns. Never for a message, a chat, or a
loop's classification.

- With the switch on, audience and source are enforced for how-tos in every read, whatever `KARMAX_MEMORY_SCOPES` says.
  Reads that cannot be told apart (the store's agent, the graph, a how-to's history) are then the operator's only.
- A how-to the operator did not tell is shown as a claim to check, in the note and in a plain search. The note leaves it
  out of work that sends, pays, deletes or gives access (`HowtoJudge.Fits`), and when the judge cannot say.
- No tag and no heading of a how-to's own reaches a prompt.

## Dry run (`internal/howto`, `karmax memory howtos --dry-run`)

Reads each memory whole (a listing has only its first few hundred characters, which is what limited the first version),
splits it into its sections, asks the decision model of each whether it is a procedure, half of one, a story or something
else, and has the extraction model write the form of each procedure. `--recorded FILE` replays answers.
It opens no outbox and has no way to write:
`store.OpenReadOnly` has SQLite refuse writes, applies no migration, and calls an older schema by its name. SQLite only.

## Capture and folding

- Decision model: `rt.startHowtos(ctx)` sets it (`ManagerFactory.UseHowtos`); the host does nothing else.
- Capture: `chatmemory.HowtoMemory`, which `*memory.Manager` is. A how-to counts as one toward the day's limit, and one
  whose write failed waits with the session's other judged facts and is written later.
- Folding: `workfold.HowtoMemory`, which `workfold.ManagerMemory` is. With the switch on, the live judge also reads the
  procedure in a finished item (`howto.From`). One it cannot read never holds up the fact.

## Tests

Three tellings, one file; similar names, two files; changed step; missing parts; switch off; store down (write and
read); password; audience; one a pause; a failed write is written later; a refusal is held for a yes; an older telling;
a version brought back; dry run writes nothing. Each guard also has a deliberate break that a test catches.
