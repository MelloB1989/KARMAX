# Memory writes (track F): plan

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md`, sections 5 (without Capture and Folding), 8, 9
and 11.3. Built in the order below, so that what ships first is what the other tracks need first.

|#|Files|Names others call|Tests|
|---|---|---|---|
|1. One secret filter|`internal/safety/secrets.go`|`Mask(s) string`, `Secrets(s) []string` (the classes found), `NewFilter(known...) *Filter`|planted shapes masked; commit hashes, ids, URLs, plain sentences left alone; masking twice changes nothing|
|2. Provenance|`internal/memory/source.go`, `provenance.go`, `pkg/karmahelper/claudecode.go`|`Source` (channel, account, conversation, person, audience, boundary, message id, time, item), `SourceOf(bus.Event)`, `Narrowest(...Source)`, `Manager.SourceOfFacts(ids)`, `karmahelper.OpenTurn(ctx, tools)`|the token's source wins over the caller's; two chats in one document stay apart; a repository scan fails on a write without a source|
|3. Outbox|`internal/store/migrations_outbox.go`, `memory_outbox_store.go`, `internal/memory/outbox.go`|`Manager.Save(ctx, entry) (Saved, error)`, `ManagerFactory.OutboxStatus()`, `FlushOutbox(ctx)`|backlog, crash at each step, full disk, lost and refused writes, forget and correct of a pending fact, off is today's path|
|4. Expiry|`internal/memory/notes.go`, `builtin/memory_*.go`|`ManagerFactory.UseNotes(Notes)`|an expiry becomes a note; with notes off the reply says the expiry was not kept, except where it is; retrieve and forget cover notes|
|5. One door for reads|`internal/memory/recall.go`, `degraded.go`, `scan_test.go`|`Manager.Recall(ctx, Query, Asker) (Recalled, error)`, `AskerFrom(ctx)`, `ScopesFromEnv()`|off is today's answer; shadow logs ids only; on applies the rule to each fact; no new direct reader|
|6. One fact, one memory|`internal/memory/reconcile.go`|`Reconciler`, `Decision`, `ManagerFactory.UseReconciler(r, cfg)`, `Manager.History(id)`|new, same, updates, contradicts with a fake decider; one live copy after a crash|

`Manager.Write(entry) error` keeps its signature and, with the switches unset, its behaviour.

## How it works

- **A row holds the fact, never the folded document.** The sender folds every unsaved fact of a document onto the newest
  copy when it posts, so a stale copy cannot overwrite newer facts and one post can carry many.
- **Saved** is decided by an exact read of the store, never by its 202. A fact the store never shows is posted again;
  folding a fact that is already there changes nothing, so a crash between the post and its record gives one copy.
- **One sender for the process**, at most two posts a minute, because GitLoom has one write lane. Live facts first, then
  backfill, then loop logs.
- **Every change KARMAX makes to a document sees what is pending**, through the same function that already hides GitLoom's
  read lag. A forget, correction or rewrite settles the pending rows it covers, so nothing comes back.
- **Off** means writes go straight to GitLoom. Rows left from when it was on are still sent, then the sender stops.
- **Who may see a fact is kept per fact**, in `memory_sources`, by document and hash of its text, because one document
  holds facts from many chats. The document also carries one audience tag; when sources differ it is the operator's. A
  fact with no row is the operator's only, which is also what a lost database gives.

- **When GitLoom does not answer**, a search used to fall back to the local rows, which stopped changing the day GitLoom
  became the store. With `KARMAX_MEMORY_SCOPES=on` it says since when memory is degraded, and gives only what is still
  queued and earlier answers to the same question, with their age. Otherwise those rows are still used, each labelled
  with its date.

## Decisions the spec leaves open

- The secret filter has no switch: masking a credential on its way into memory is never unwanted.
- A write without a source is stored as the operator's only and logged. Refusing it would lose the write.
- `scope=org` does not mark a memory as everyone's in the boundary: the model chooses it, possibly for an outsider.
- Reconciling compares only facts with the same audience and boundary, so one chat cannot rewrite another's fact.
- Accessors for the new tables go in a new file, `internal/store/memory_outbox_store.go`.
- `Source.Operator` marks the operator's own chat. Only the host knows which chats are theirs, so it must set it; until it
  does, `on` treats the operator as anyone else.
- The thresholds for acting on a reconcile decision are cautious guesses (0.9) until they are measured.
