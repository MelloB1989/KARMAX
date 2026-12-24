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
- Which file: an exact read of the path its name gives, then a search of `tiers=skills`. `HowtoJudge` (the decision
  model) says for each one found: the same, the same with changed steps, or another procedure.
- A change replaces the document in one write. A step that differs carries the date; the old text goes to the history.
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

`Manager.HowtoNote(ctx, task, asker)`: at most 2 results and 1,500 characters under a heading of its own. Used by task
rounds, `claude_code.call` (delegations, harness loops, a loop's Harness step), and scheduled or timer turns. Never for a
message, a chat, or a loop's classification.

- With the switch on, audience and source are enforced for how-tos in every read, whatever `KARMAX_MEMORY_SCOPES` says.
  Reads that cannot be told apart (the store's agent, the graph, a how-to's history) are then the operator's only.
- A how-to the operator did not tell is shown as a claim to check, in the note and in a plain search. The note leaves it
  out of work that sends, pays, deletes or gives access (`HowtoJudge.Acts`), and when the judge cannot say.

## Dry run (`internal/howto`, `karmax memory howtos --dry-run`)

Lists memories, asks the decision model which are procedures, has the extraction model write each one's form, prints
both. `--recorded FILE` replays answers. It opens no outbox and has no way to write:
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
