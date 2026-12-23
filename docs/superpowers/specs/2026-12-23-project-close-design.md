# Project close and the archive desk (design, 2026-12-23)

## Intent

A finished project should stop taking up the desk. Today nothing closes a project: its state stays
`active` forever, its lead's desk session runs forever, and the lead's token never expires. The
operator wants a done project closed automatically, its lead moved off the fleet desk to an archive
desk, and the project still viewable (read-only) in the TUI.

## Decided by the operator

- Closing is automatic. No one has to press anything.

## Design

**When a project is done.** All of these hold:
- it has at least one milestone (a project still planning has none, so it never closes);
- every milestone is `done`;
- no task, merge, open question or pending approval of the project is open.

**Grace period.** When a project first becomes done, fleetd records `close_at = now + grace`
(`projects.close_grace` in fleet.yaml, default 30m). It tells the lead (desk Tell) that the project
closes at that time unless more work is added, and the TUI shows "closes in N m". Anything that breaks
the condition before then (a new milestone, a dispatched task, a queued merge) cancels the pending
close. `fleetctl project close <id> [--now]` closes by hand (same checks; `--now` skips the grace).

**New state `closed`.** Not `archived`: lists drop `archived`, and the project must stay visible.
A closed project:
- is listed by default, with its state and closed time;
- refuses every write route (import, dispatch, merge, block, park, plan and settings changes) with
  409 "project closed";
- is skipped by the plans and merges ticks (they already skip non-active projects).

**Closing, in order:**
1. set state `closed` and `closed_at`;
2. revoke the lead's token;
3. keep the lead's conversation: its Claude session id, a copy of its transcript and its final screen,
   in fleetd's data directory, indexed by a new ledger table;
4. end that one desk session (`lead-<id>`, never the desk server or any other session) and drop it
   from the desk's record, so a reboot does not bring it back.

**Archive desk.** A TUI view listing closed projects' leads: project, closed at, last line. Enter opens
the kept conversation read-only. A key reopens.

**Reopen.** `fleetctl project reopen <id>` (and the archive desk key): state back to `active`, a new
token, and a new desk session `lead-<id>` that resumes the kept conversation (`claude --resume <id>`
in the same directory). If the conversation cannot be resumed, start a fresh lead with a note that
points at the kept transcript.

**Lead skill.** The fleet-lead skill tells the lead that a project closes 30 minutes after its last
milestone is done, and that adding a milestone keeps it open.

## Approaches considered

1. **End the lead's session and keep its conversation; resume on demand (chosen).** A closed project
   holds no process, and a reboot cleanly leaves it off the desk.
2. Move the running lead to a hidden "Archive" workspace. Simple, but every closed project keeps a
   Claude process forever, and the desk's reboot restore brings them all back.
3. A second tmux server for archived leads. The costs of 2 plus a second desk server to manage.

## Non-goals and anti-goals

- Non-goals: removing branches, worktrees or tasks; changing the agents' session archive (`fleetctl
  archive`, `internal/archive`), which keeps its name.
- Anti-goals: closing a project that is still planning; an archived lead coming back on the main desk
  after a reboot; ending anything but the closed project's lead session.

## Constraints

- The desk's tmux server is never restarted or killed, in code or in tests. Tests use a scratch tmux
  socket and a throwaway project; no real project is closed as a test.
- The repo is public: no personal data in code, tests or docs.

## Left to the builder

The TUI keys, the layout of the closed section and the archive desk, how the transcript is rendered,
how the lead's Claude session id is found (the desk's status hooks see it), and the table's name.
