# Sessions that don't hang

## Why

Claude Code sessions stop and wait for a person when an API call fails, when a command trips the removal guard, and when Claude asks a question. In five days of desk sessions the question picker waited 27 times (median 3.4 min, longest 2 h 23 min), a lost API connection ended a turn 5 times (median about 12 min, longest 53 min), and the removal guard stopped two commands that removed nothing.

**Goal:** no session waits for a person except on a question it means to ask that person, and then the person is told.

**Not a goal:** answering questions for the operator, or turning the removal guard off.

## What was measured (Claude Code 2.1.357, interactive, against a fake API)

- `--dangerously-skip-permissions` still prompts for a removal whose target the guard can't resolve or finds critical. It denies itself after 2 min; one keypress cancels that countdown, and then it waits for ever. `dialogExpiry: never`, which agents have today, was not tested; assume it removes the countdown.
- **Typing `continue` and Enter while that prompt is up approves the removal.**
- A `PermissionRequest` hook that answers `deny` works at once in bypass mode, and its message reaches the model. A `PreToolUse` `allow` doesn't skip the prompt.
- `permissions.denyInsteadOfPrompting` works in bypass mode, and also removes AskUserQuestion and the plan tools.
- `CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS=1` lets every removal through, a home folder included. Not used.
- After an API error ends a turn, nothing resumes it. `StopFailure` fires (`error`: `server_error`, `rate_limit`, …). A `StopFailure` hook with `"asyncRewake": true` that exits 2 wakes the session with its stderr as the message. A stream cut after a finished block ends the turn in 2 s with no retry, even with the retry watchdog on.
- A `--settings` file, the user's settings and hooks from both are combined.

## Approaches

1. **Hooks in the settings fleet already writes (chosen).** Works inside the session, needs no typing into panes, survives fleetd being down.
2. fleetd watches panes and types. Rejected: typing into a prompt can approve a removal.
3. Launch variables that turn guards off. Rejected: removes the guard for real mistakes too.

## Design

### 1. API errors: the session carries on by itself
- Desk sessions and leads get a `StopFailure` hook with `asyncRewake`. On `server_error`, `overloaded`, `rate_limit` or `unknown` it waits 30 s, then 60, 120, 240, and 300 s from then on, and wakes the session with: "The last turn ended on a temporary API error, not because the work was done. Continue from where you stopped." It does nothing if the session has had a new message meanwhile. The count starts again after 20 quiet minutes, and it gives up after 100 wakes. It never acts on sign-in, billing or bad-request errors.
- Agents get the same hook for `server_error`, `overloaded` and `unknown` only. `rate_limit` stays with the reconciler, which owns quota holds.
- `observe.KnownErrors` and the reconciler learn `server_error` and `overloaded`: recorded and shown, no second "continue", and one alert when a session gave up.

### 2. The removal guard: an answer at once, not a prompt
- Desk sessions and leads get a `PermissionRequest` hook, matcher `Bash`, that denies with: "The removal guard could not be sure what this deletes, so it was not run. Name the exact path, or use a command that removes nothing. If it must be this command, ask the operator with AskUserQuestion."
- Agents get `permissions.denyInsteadOfPrompting: true`, and `dialogExpiry` goes.

### 3. Questions
- The picker stays, in desk sessions and leads.
- The model may not open plan mode by itself (`permissions.deny: ["EnterPlanMode"]`). `ExitPlanMode` stays, so plan mode works when a person turns it on.
- A question (or a plan) left open for `desk.question_alert` (default 5m, `0` turns it off) sends ONE notification through the fleet's notifier, with the session's label and nothing of the question's text. The same question is never sent twice, a fleetd restart included, and none is sent when it was answered in time.

### 4. Nothing types into a prompt
- Every path that types into a pane first reads the screen. When a permission prompt, a picker or any known dialog is up, it types nothing and returns an error that says so; the caller tries again later. Paths that press keys on purpose, with a person at them (`ssh --type`, the TUI), are not changed.

### 5. Startup dialogs
- `desk.Create` marks the folder's git root trusted in the Claude config before it starts Claude Code, as leads already do. Only for a folder the operator opens from the desk.

### 6. Sessions started by hand
- `fleetctl desk hooks --print` prints the same hooks as a settings fragment. `fleetctl desk hooks --install` merges them into the user's `~/.claude/settings.json`: it shows the change, keeps a backup, keeps every setting already there, and a second run changes nothing. When both that file and the desk's `--settings` carry the hooks, a session is woken once and a removal answered once.

### Rollout
- The desk settings file gets a new name (`desk-hooks-v3.json`): running sessions keep the file they started with. New and restored sessions get the new one. Agents get theirs at their next start; nothing is recreated for it.
