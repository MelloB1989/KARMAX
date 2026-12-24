# Track J: capture and folding (plan)

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md`, sections 5 (Capture, Folding, Expiry), 1.4, 8, 9 row J.
Files owned: `internal/chatmemory/`, `internal/sessionconsult/`, `internal/workfold/`. Everything is off unless
`KARMAX_MEMORY_CAPTURE=1`; nothing here is started by default.

## 1. Sessions as a source (`internal/sessionconsult`, `internal/chatmemory`)

- `sessionconsult.Session.Transcript() string`: the transcript path `List` already found.
- `chatmemory.ReadTranscript(path string) (Transcript, error)`: prose only, in order. Skips tool calls, tool results,
  command output (`<local-command-stdout>` and the like), meta and sidechain records, compaction summaries. A last line
  cut mid-write is not read (`Transcript.Cut`), so the cursor stops before it. Each turn keeps its own `sessionId`,
  uuid, time and directory.
- `chatmemory.SessionSource` implements `chatmemory.Source` over `sessionconsult.List`: `Chats` lists sessions that
  ended or sat idle 15 minutes; `Messages` returns their unread turns. KARMAX's own (`Exclude`) and programmatic
  sessions are skipped by `List` already.
- Cursor per session id of the record (`Cursors`, the existing interface). A resumed session that copies its history
  under the old id is read from the old id's cursor; one that appends to the same file continues from its own.

## 2. Capture (`internal/chatmemory/capture.go`)

- `CaptureFromEnv() bool` (`KARMAX_MEMORY_CAPTURE=1`).
- `type Capturer`, `NewCapturer(CaptureConfig, src *SessionSource, mem CaptureMemory, cur Cursors, model CaptureModel)`,
  `(*Capturer).Tick(ctx) (CaptureResult, error)`. Run every 20 minutes by whoever hosts it.
- `CaptureModel`: `Extract(ctx, Stretch) ([]Candidate, error)` (a text call through karmahelper, injected) and
  `Judge(ctx, Candidate) (Verdict, error)` (the shared decision call: one `loopkit.Choice` keep / until / drop).
  With no model, nothing is captured and no cursor moves.
- A pause is a session's unread turns. They are split into stretches by boundary (`Boundary func(cwd) string`);
  a stretch whose boundary cannot be told is filed as unknown (empty boundary, the operator's audience).
- At most 5 facts a pause. A line `safety.Mask` would change is never sent; a candidate it would change, or that
  repeats a prompt, is dropped.
- keep: `Save` (F's reconcile seam answers same / replaced, outbox included). until: a note with its end date
  (`AddNote`), unless a held memory already says the same. drop: nothing.
- `DryRun(dir string, model CaptureModel, w io.Writer) (DryRunReport, error)`: counts per outcome and every fact
  with its reason, for a directory of transcripts; writes nothing.

## 3. Claude auto-memory files (`internal/chatmemory/automemory.go`)

- `type AutoMemory`, `NewAutoMemory(dir string, mem FileMemory, ledger Cursors-like KV)`, `Sync(ctx)`.
- Each file is one memory tagged `claude-memory:<id>`. Changed text replaces; a deleted file is forgotten; a file
  renamed (same text or same frontmatter name) keeps its memory.

## 4. Folding (`internal/workfold`)

- `type Folder`, `New(Config, Items, Memory, Judge) *Folder`, `(*Folder).Tick(ctx) (Result, error)`.
- Done for 10 quiet minutes → the judge (decision call) says if anything lasts. No: `StartFold` + `FinishFold`,
  no memory. Yes: claim `folding`, write one memory tagged `work:<id>` unless one is held, mark `folded` only when an
  exact read shows it. One write a minute. A crash at any step gives one memory: a held tag is never written again.
  Reopened during folding: stop.

## 5. Command

- `karmax capture --dry-run <dir> --recorded <file>` (needs one line in `cmd/karmax/root.go`, reported).

## Tests

12+ made-up transcripts (long, empty, resumed, compacted, cut mid-line, two boundaries, one with a key, one that only
ran commands, ...) with recorded decisions: expected facts, expected drops, zero secrets, a second run writes nothing,
a restart loses nothing. Folding: lasting / not, crash after each step, reopened mid-fold, rate.
