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
- What a document said before stays in the local history. `karmax memory howtos versions <id>` lists it and
  `restore <id> <version>` brings it back. `show <id>` prints a how-to in full.
- What reads like an attack is not lost either: it waits (`howtos waiting`, `yes <id>`, `no <id>`). The scan's rule
  against naming a command to run is not asked of a how-to. The commands leave an answer in the database, on which the
  running KARMAX acts within a minute; it tells the operator once, in the app, of each that waits.
- One writer at a time on a database, across processes (`KVClaim`), and each write knows what the last one said.
- Who may replace: the operator, or a writer with the same audience and boundary (the reconciler's rule). Anyone else's
  gets a path of its own, so a chat can neither rewrite nor learn of a how-to it may not see.
- What an outage leaves apart (`howtosweep.go`): when the judge or GitLoom does not answer, the how-to gets a file of its
  own, marked "Not compared yet", and a row in a local list. `Manager.JoinHowtos` compares at most five a pass and stops
  at the first failure; the runtime runs it every 10 minutes. One that is held already is joined to that file (the later
  telling wins) and its own file is forgotten; any other loses its mark. Only the judge says that how-tos of different
  names are one, even when their steps are the same words.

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

## For the host of capture and folding (`fleet/session/memory-wiring`)

- Decision model: `rt.startHowtos(ctx)` sets it (`ManagerFactory.UseHowtos`); the host does nothing.
- Capture: `chatmemory.HowtoMemory`. `*memory.Manager` is one, so `NewCapturer(..., h.manager(), ...)` is enough.
- Folding: `workfold.HowtoMemory`; `workfold.ManagerMemory` is one. `Verdict.Howto` is what the judge returns. The live
  judge fills it with `howto.From(ctx, howto.New(decide, ask), text)`: nil for no procedure, an error to try again.
- Its day limit counts facts; a how-to is to count as one. Both branches change `capture.go`, `capturemodel.go` and
  `workfold.go`, so the second to merge resolves those by hand.

## Tests

Three tellings, one file; similar names, two files; changed step; missing parts; switch off; store down (write and
read); password; audience; one a pause; dry run writes nothing. Then eight deliberate breaks, each caught.
