# Memory writes (track F): plan

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md`, sections 5 (without Capture and Folding), 8, 9
and 11.3. Built in the order below, so that what ships first is what the other tracks need first.

|#|Files|Names others call|Tests|
|---|---|---|---|
|1. One secret filter|`internal/safety/secrets.go`|`Mask(s) string`, `Secrets(s) []string` (the classes found), `NewFilter(known...) *Filter`|planted shapes masked; commit hashes, ids, URLs, plain sentences left alone; masking twice changes nothing|
|2. Provenance|`internal/memory/source.go`, `provenance.go`, `pkg/karmahelper/claudecode.go`|`Source` (channel, account, conversation, person, audience, boundary, message id, time, item), `SourceOf(bus.Event)`, `Narrowest(...Source)`, `Manager.SourceOfFacts(ids)`, `karmahelper.OpenTurn(ctx, tools)`|the token's source wins over the caller's; two chats in one document stay apart; a repository scan fails on a write without a source|
|3. Outbox|`internal/store/migrations_outbox.go`, `memory_outbox_store.go`, `internal/memory/outbox.go`|`Manager.Save(ctx, entry) (Saved, error)`, `ManagerFactory.OutboxStatus()`, `FlushOutbox(ctx)`|backlog, crash at each step, full disk, lost and refused writes, forget and correct of a pending fact, off is today's path|
|4. Expiry|`internal/memory/notes.go`, `builtin/memory_*.go`|`ManagerFactory.UseNotes(Notes)`|an expiry becomes a note; with notes off the reply says the expiry was not kept, except where it is; retrieve and forget cover notes|
|5. One door for reads|`internal/memory/recall.go`, `reader.go`, `degraded.go`, `scan_test.go`|`Manager.Recall(ctx, Query, Asker) (Recalled, error)`, `Manager.As(Asker) Reader`, `TheOperator`, `AskerFrom(ctx)`, `Manager.Shown(ctx, handle) bool`, `ScopesFromEnv()`|off is today's answer; shadow logs ids only; on applies the rule to each fact and to every kind of read; no read that does not say who asks|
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

- **A write that is refused is still read.** It is set aside, never sent or built on again, and shown by every read, as the
  caller was told that it is kept. A document that is too long gets a next part instead, a forget in it is left to the
  store's own section forget, and after three faults on one document its facts go one by one, so one bad fact blocks
  nothing.
- **More than one process may queue.** Every look at the queue reads the database again, at least once a minute.

- **When GitLoom does not answer**, a search used to fall back to the local rows, which stopped changing the day GitLoom
  became the store. With `KARMAX_MEMORY_SCOPES=on` it says since when memory is degraded, and gives only what is still
  queued and earlier answers to the same question, with their age. Otherwise those rows are still used, each labelled
  with its date.

## Decisions the spec leaves open

- The secret filter has no switch: masking a credential on its way into memory is never unwanted. It masks what is a
  credential by its shape or its name, and exact values of the environment that are long and look made up. A long random
  string with neither is kept, as ids look the same, and only logged (without the string).
- A write without a source is stored as the operator's only and logged. Refusing it would lose the write.
- `scope=org` does not mark a memory as everyone's in the boundary: the model chooses it, possibly for an outsider.
- Reconciling compares only facts whose sources are known and whose audience and boundary are the same, and for the
  operator's facts both must be the operator's or KARMAX's own. So facts from before sources were kept are never
  replaced.
- With `KARMAX_MEMORY_SCOPES=on`, a read that does not say who asks is told nothing. `on` stays `shadow`, with an error in
  the log, while `memory.Unconverted` names a reader; the scan test keeps that list true.
- What cannot be cut to one asker (the graph, the history, the store's own agent, the local rows and their index) is the
  operator's only with `on`.
- With the rule off, chat extraction still sees every fact, as before; what it makes of a private one stays private.
- Accessors for the new tables go in a new file, `internal/store/memory_outbox_store.go`.
- `Source.Operator` marks the operator's own chat. An agent sets it for the chats it was told are the operator's
  (`SetOperatorChats`), a loop for the ones named in the environment. The sender being the operator is not enough: they
  also write in chats others read.
- With `on`, a turn whose origin is not known is told nothing: a scheduled job, an account's event without a
  conversation, a webhook, a loop's timer or retry, and the API's `as` another member. A schedule's or a manual run of a
  loop is the loop's own, so the operator's. To let one of these read, give its turn a source.
- A fact replaced in place is protected for ten minutes from one forget of its old handle, because callers correct by
  writing first and forgetting after.
- A Google Chat fact filed under a space and a turn in one of its threads have different keys, so with `on` the thread is
  not told it.
- The thresholds for acting on a reconcile decision are cautious guesses (0.9) until they are measured.

## What differs with no switch set

Writing:

- Credentials are masked in facts, tags, corrections and search queries. What was refused before still is.
- `memory_sources` gets a row for each fact written, by document and hash: no text. None for a loop's log. A row goes with
  its fact, and once a day `Maintain` drops those of documents that are gone, which is one listing of the store a day for
  each namespace.
- A document that holds facts of a chat gets one `aud:` tag, which says who may be told all of it.
- A write that does not say where it came from is stored and logged as a warning, once per write.
- Inside a turn, the turn's own actor and source win over what the caller put in. A loop's ask, the app's chat, an
  approved action and a phone call are turns with a source too, on every engine: what they save says where it came from.
- `person:` and `chat:` tags no longer choose the document a fact goes to, nor become its cues.
- A fact that a chat said and that a longer fact of somebody else already contains is kept as a fact of its own.
- What chat extraction makes of a private fact is stored as private.
- An expiry that could not be kept is said in the reply and logged.
- `memory.ingest` with GitLoom no longer looks in the local page index for what is already held: it stopped changing when
  GitLoom took over.
- `memingest` ends with a flush, which does nothing with an empty queue.

Reading:

- Rows of the local store that stand in while GitLoom does not answer carry their date.
- Hits with the same score come in one fixed order.
- A chat's recall for extraction no longer starts with a space when the chat has no name.
- `memory-merge` without a memory manager is an error; it used to read the local rows.
- A phone call without a memory manager has no memory; it used to read the local table, which nothing writes.

Status and doctor print a line on memory writes only when there is one to tell of.

New tables are only added. The release before this one opens the database, writes, and leaves them as they are; what it
queued before is sent when this one comes back. That is tested with the older release's list of migrations and a
document written as it writes one, not with its binary (`TestAnOlderReleaseOpensTheDatabaseAndLeavesTheOutboxAlone`,
`TestWritesQueuedBeforeARollbackAreSentAfterIt`). What the older release writes has no source, so it is the operator's.
