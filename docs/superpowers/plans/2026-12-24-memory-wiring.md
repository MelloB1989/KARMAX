# Memory wiring (plan)

The parts exist (outbox, scopes, reconciler seam, notes, capture, auto-memory, folding); nothing starts them.
Everything stays off until its switch is set, and with none set nothing is read, written or started.

## 1. `internal/runtime/memoryhost.go`, one line in `runtime.go`

- `(*KarmaxRuntime).startMemory(ctx, decide chatmemory.Decide)`. `decide` is the one gate for the paid decision model;
  nil until it is merged. nil means "no judgement": facts are kept beside each other and linked, and capture and folding,
  which need a judgement, do not start.
- `UseReconciler` only with `KARMAX_MEMORY_RECONCILE`: `1` skips what is held already and keeps both of the rest; the
  newer one supersedes the older one's document when that holds nothing else, and is linked to it otherwise. `merge` puts
  the newer one in the older one's place. Measured on real memory that is worse (right answer found for 62 to 71% of
  questions against 81%), so it is there to measure with.
- `UseNotes` with `KARMAX_WORK=on` and the outbox, scopes or reconcile switch. Without notes, what `memory.ingest` is told
  to keep for some days goes under `incidents/`, one document for each subject and last day: GitLoom ends nothing
  elsewhere, ends a document as a whole, and counts a TTL from the day the memory is about. That, and counting the TTL so
  that a memory ends when it was told to and keeps its end when written again, is with `KARMAX_MEMORY_RECONCILE` only.
- Capture: `KARMAX_MEMORY_CAPTURE=1`, every 20 minutes. Auto-memory files: `KARMAX_MEMORY_AUTOFILES=1`, in the same loop.
- Folding: `KARMAX_WORK=on`, one step a minute.

## 2. Bounds of capture (`internal/chatmemory/captureday.go`)

- `KV` (the store's `KVGet`, `KVSet`, `KVDelete`, `KVList`), `DayLimit{Facts, Chars, Read}` (30, 8,000 and 2,000,000 read
  by the model), `CaptureDay`, `CaptureLine(kv, now)`. Days are UTC. Counted before the write, so a crash can only leave
  the day smaller.
- Judged facts are stored before the first is written: a crash asks no model twice and loses nothing. What does not fit a
  day waits for the next. At 30 the operator is told once.
- `AutoMemory.MaxNew` (50): a sync that would add more writes nothing and says how many files and characters;
  `KARMAX_MEMORY_AUTOFILES_MAX` is the person's yes. State is stored after every file.
- Counters in `GET /api/loops/health` (`memory_capture`), `karmax status` and `karmax doctor`.

## 3. An unchanged transcript costs a stat

- `SessionSource` keeps an offset for each file; `sessionconsult.Config.Cache` does the same for listing.
- Across restarts it is in the database (`place`, group `memory-capture-files`, 30 days), stored after the facts and the
  cursor. A file that is shorter, or whose first or last 4 KiB before the offset changed, is read from its start, as is one
  whose cursor is gone. The model was never asked twice: the cursor of each session, in the database too, prevents that.
- All files of one name are read, and every session of the last 72 hours is listed, not only the newest 200.

## 4. Folding again replaces

- `Manager.FactsFrom(ctx, handle, from func(Source) bool)`, `Manager.ReplaceFact(ctx, handle, was, entry)`;
  `workfold.Memory.Update` becomes `Replace(ctx, Held, entry)`, `Judge.Lasts` is shown what the item's memory says now.
- `workfold.NewJudge(ask, decide)`. An item that cannot be finished waits longer each time and blocks no other.

## Tests

Nothing set: no goroutine, no read, no write. A day with a fake clock. A crash after every step, a restart in the middle.
A transcript changed under an unchanged stat is not read. A fold done again leaves one fact, in a shared document too.
