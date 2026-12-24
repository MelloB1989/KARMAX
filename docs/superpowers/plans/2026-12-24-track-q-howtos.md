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
- GitLoom down: the outbox takes it, filed by name. What the file last said is known from the local history.

## Writers

- `memory.ingest`: `kind=howto` with `name`, `when`, `steps`, `examples`.
- `chatmemory.Capturer` and `workfold.Folder`: at most one a pause, or a finished item.
- Not the chat syncer: it reads what other people write, and a how-to steers what KARMAX does.

## Reading

`Manager.HowtoNote(ctx, task, asker)`: at most 2 results and 1,500 characters under a heading of its own, through
`Recall`. Used by task rounds, `claude_code.call` (delegations, harness loops, a loop's Harness step), and scheduled or
timer turns. Never for a message, a chat, or a loop's classification.

## Dry run (`internal/howto`, `karmax memory howtos --dry-run`)

Lists memories, asks the decision model which are procedures, has the extraction model write each one's form, prints
both. `--recorded FILE` replays answers. It opens no outbox and has no way to write.

## Tests

Three tellings, one file; similar names, two files; changed step; missing parts; switch off; store down (write and
read); password; audience; one a pause; dry run writes nothing. Then eight deliberate breaks, each caught.
