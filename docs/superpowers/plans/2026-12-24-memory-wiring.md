# Memory wiring (plan)

The parts exist (outbox, scopes, reconciler seam, notes, capture, auto-memory, folding); nothing starts them.
Everything stays off until its switch is set, and with none set nothing is read, written or started.

## 1. `internal/runtime/memoryhost.go`, one line in `runtime.go`

- `(*KarmaxRuntime).startMemory(ctx, decide chatmemory.Decide)`. `decide` is the one gate for the paid decision model;
  nil until it is merged. nil means "no judgement": facts are kept beside each other and linked, and capture and folding,
  which need a judgement, do not start.
- `UseReconciler` when `KARMAX_MEMORY_OUTBOX`, `KARMAX_MEMORY_SCOPES` or `KARMAX_MEMORY_RECONCILE=1` is on; `UseNotes`
  with the same and `KARMAX_WORK=on`.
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

## 4. Folding again replaces

- `Manager.FactsFrom(ctx, handle, from func(Source) bool)`, `Manager.ReplaceFact(ctx, handle, was, entry)`;
  `workfold.Memory.Update` becomes `Replace(ctx, Held, entry)`, `Judge.Lasts` is shown what the item's memory says now.
- `workfold.NewJudge(ask, decide)`. An item that cannot be finished waits longer each time and blocks no other.

## Tests

Nothing set: no goroutine, no read, no write. A day with a fake clock. A crash after every step, a restart in the middle.
A transcript changed under an unchanged stat is not read. A fold done again leaves one fact, in a shared document too.
