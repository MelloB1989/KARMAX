# Project Close and the Archive Tab Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** fleetd closes a finished project by itself after a grace period. It ends only that project's lead desk session and keeps the lead's conversation. The project stays listed and readable, and a closed project can be reopened with its conversation resumed.

**Architecture:** The ledger gets a `closed` project state, two timestamps on `projects` (`close_at`, `closed_at`) and a `lead_archives` table. The plans pass that already runs beside every tick decides when a project is "done". It arms `close_at`, clears it when work comes back, and closes the project under the project's lock once the time is up. Closing goes through four steps, and each step is safe to repeat, so a fleetd restart in the middle finishes the close on the next pass. The desk gets three read methods (`Screen`, `Transcript`, `Resumable`). Its existing `End` ends the lead's session. The TUI gets an admin-only "Archive" tab in project mode, and fleetctl gets `project close` and `project reopen`.

**Tech Stack:** Go 1.26.11 (module `fleet/`), SQLite ledger (`modernc` driver already in go.mod), tmux desk, bubbletea v2 / lipgloss v2 TUI, `github.com/charmbracelet/x/ansi` (already a dependency).

**Spec:** `docs/superpowers/specs/2026-12-23-project-close-design.md`. Read it before you start; this plan argues from it.

**Done detection, decided:** detection runs in the **tick**, inside the plans pass (`tickPlans`, `fleet/internal/daemon/projects.go:80`), not in a hook on `milestoneDone`. The reason in one line: "done" depends on things `milestoneDone` never sees (tasks closing, approvals decided, plain-task merges, plan drops), and the grace needs a clock. The pass arms and clears `close_at` and re-checks it under `projLock` when it expires. The pass keeps no state in memory, so it reads `close_at` from the ledger and repeats safely across fleetd restarts.

## Global Constraints

- Go module `fleet/` (`go 1.26.11` in `fleet/go.mod`). **No new third-party modules**: `go.mod` and `go.sum` stay unchanged.
- **The desk's tmux server is never restarted or killed, in code or in tests.**
  - Product code ends only `lead-<id>`, through `(*desk.Manager).End`, which runs `kill-session -t =lead-<id>` (`fleet/internal/desk/desk.go:467-487`).
  - No `kill-server` appears in any non-test file.
  - Desk tests use `newTestDesk` (`fleet/internal/desk/desk_test.go:33`). It gives each test a scratch socket `dt-<random>` under a `TMUX_TMPDIR` of its own. A `kill-server` is allowed only on that scratch server, through `d.tmux("kill-server")`: the helper's cleanup, and a simulated reboot as `TestARebootBringsEverySessionBackInOrder` (`desk_test.go:417`) already does.
  - Never use `-L fleet-desk`, and never the default tmux server.
- **No real project is closed as a test.**
  - Tests use throwaway project ids (`shop`, `web`, `receipts`) in `t.TempDir()` state.
  - Never run `fleetctl project close` or `fleetctl project reopen` against a live fleetd.
- **The repo is public.**
  - No personal data in code, tests or docs: no real person, host, account or client names, and no real IPs.
  - Use `example.com`, `192.0.2.x`, `agent-01`, `build-1`.
  - Some fixtures already use other host names. Do not add new uses of those names.
- Never run `rm`, `kill`, `git clean`, `git reset --hard` or similar outside a test's temp dir. Product code may remove its own files (the lead's token file).
- Leave `fleetctl archive` and `fleet/internal/archive` (the agents' session archive) as they are, and keep their names. New names here are `lead archive`, `lead_archives` and the TUI's "Archive" tab. No new CLI verb is named `archive`.
- **File ownership.** The fleet-switch track runs in parallel, so this plan modifies only the following files:
  - `fleet/internal/ledger/*`
  - `fleet/internal/daemon/projects.go`, `lead.go`, `merges.go`, and new daemon files
  - `fleet/internal/desk/*`
  - `fleet/internal/server/projects.go`
  - `fleet/internal/fleetapi/projects.go`
  - `fleet/cmd/fleetctl/project.go` and `tui_projects.go`
  - `fleet/internal/config/projects.go`
  - `fleet/internal/tui/project.go`, `leads.go`, `desk_view.go`, and new tui files
  - `fleet/internal/daemon/skills/fleet-lead/SKILL.md`

  New test files sit next to the files they test.
- **Never touch** `internal/tui/app.go`, `internal/tui/tui.go`, `internal/tui/tab_sessions.go`, `cmd/fleetctl/tui.go`, `tui_fleet.go`, `fleets.go`, `operator.go`, `connect.go`, `discover.go` or `internal/tailnet`.
- Write new tests in new files.
  - An existing test in `ledger`, `desk`, `daemon`, `server` or `config` may change only when this feature legitimately changes what it expects. For example, a test that finishes every milestone may now see a close being scheduled. When that happens, update the expectation (never weaken a token, scope or socket assertion) and name the test in the commit message.
  - Existing tests under `internal/tui` and `cmd/fleetctl`, and every existing golden, stay unchanged: the fleet-switch track works there.
- Existing TUI goldens (`fleet/internal/tui/testdata/*.golden`) must pass **unchanged**. New goldens go in new files only (`go test ./internal/tui -run X -update` writes only the goldens that test names).
- Fixed copy:
  - The state is `closed`.
  - A refused write is an error wrapping `daemon.ErrConflict` (HTTP 409), and its text contains `project closed`.
  - The config key is `projects.close_grace`, default `30m`.
  - The routes are `POST /v1/projects/{id}/close`, `POST /v1/projects/{id}/reopen` and `GET /v1/projects/{id}/conversation`.
  - The CLI usage is `project close <id> [--now]` and `project reopen <id>`.
- Comments: match the surrounding code (one-line doc comments on declarations, few inline).
- Commit trailer, the last line of every commit message: `Co-Authored by MelloB's coding agent <build@mellob.in>`.
- Quick tests run locally from `fleet/`: `go test ./<pkg> -run X -count=1`. The full suite, `go vet ./... && go test -race ./...` in `fleet/`, runs on the build host via `kbuild`.

## Review Focus

1. **The lead's token comes back after close.** `leadToken` (`lead.go:233`) re-creates a missing token file. `briefLead` calls it on every `tellLead`, and `checkLoops` is also handed closed projects. Expected: once closed, the old token is refused and no path mints a new one; only a reopen does. Tested in Task 3 (`TestAClosedProjectsLeadGetsNoNewToken`) and Task 4 (`TestClosingRunsItsStepsInOrder`, which checks `LeadProject(old)` after one more tick).
2. **fleetd stops halfway through a close.** Expected: the next pass finishes steps 2–4 exactly once, and a reboot never brings the lead back. Tested in Task 4 (`TestAnInterruptedCloseIsFinishedByTheNextTick`).
3. **A reopen leaves a stale `close_at` or `closed_at`.** Expected: both are cleared. The done condition still holds after a reopen, so the next pass arms a *fresh* grace (now + 30m) rather than closing at once. Tested in Task 6 (`TestAReopenedProjectGetsAFreshGrace`).
4. **The lead is mid-turn when the grace ends.** Expected: a busy lead delays the close by up to 10 minutes, so its transcript tail is not cut off. Tested in Task 5 (`TestABusyLeadDelaysTheClose`).
5. **A kept transcript carries escape or control bytes.** Expected: the Archive tab never sends them to the operator's terminal. Text stays multi-line only in fields named `Text` (scrub's allowlist, `tui/project_clean.go:16`). Tested in Task 9 (`TestAKeptConversationIsDrawnWithoutItsEscapes`).

## Design gaps (decided in this plan)

- `milestoneDone` (`merges.go:1386`) runs only on a merge. A milestone whose last open task was dropped from the plan would therefore never become `done`, and the project would never close. The close check therefore **settles milestones** first: a milestone with at least one merged task and every task merged or cancelled becomes `done`. A milestone with no merged task (empty, or all cancelled) still counts as not done, so a project still planning never closes. The lead removes such a milestone from plan.yaml.
- New tasks can be imported into a milestone that is already done. `ImportPlan` keeps the milestone's state (`ledger/projects.go:224-227`), so "done" also requires every plan task to be `merged` or `cancelled`.
- In the design, an "open question" is either `ledger.Unanswered` or the lead's own question to the operator.
  - `ledger.Unanswered` requires an open task (`ledger.go:920`), so the open-task count covers it.
  - The lead's own question counts as open work when no later relay has reached the lead.
- Queued and running jobs of the project also count as open work, although the design does not list them.
- With `leads.user` set, a fresh lead cannot read fleetd's state dir. The reopen note therefore also carries the conversation's last line and says the operator can read the rest from the Archive tab.
- If `lead-<id>` is the desk's only session, ending it lets tmux exit on its own (its `exit-empty` default). That is not a kill: the desk already starts a new server on the next `Create` (`tmux.go:84-113`).

## Every project write route

| Route | Daemon method | Decision | Test |
|---|---|---|---|
| `POST /v1/projects/{id}/import` | `ImportPlan` → `importPlan` (`projects.go:199,242`) | refuse under `projLock` | Task 3 table, Task 7 409 |
| `POST /v1/projects/{id}/dispatch` | `DispatchPlanTask` (`projects.go:1102`) | refuse under `projLock` | Task 3 table |
| `POST /v1/block` | `Block` → `lockMyPlanTask` (`projects.go:797,812`) | refuse in `lockMyPlanTask` | Task 3 table |
| `POST /v1/park` | `Park` → `lockMyPlanTask` (`projects.go:873`) | same | Task 3 table |
| `POST /v1/merges` | `RequestMerge` (`merges.go:148`) | refuse under `projLock` | Task 3 table |
| `POST /v1/merges/cancel` | `CancelMerge` (`merges.go:1426`) | refuse under `projLock` | Task 3 table |
| `POST /v1/threads` to `project/task` | `SendThread` (`threads.go:109`, not owned) | refuse in the route (`server/projects.go`) via `ProjectWritable` | Task 7 |
| plan and settings changes | none of their own | they arrive only through import (`Settings` is plan.yaml's) | covered by import |
| `POST /v1/projects` (add) | `AddProject` | already 409 for any existing id (`projects.go:157`); unchanged | none |
| `POST /v1/jobs`, `/v1/jobs/{id}/cancel` | `SubmitJob`, `CancelJob` | none: a job's project is its agent's open task's, and a closed project has no open task (the close requires none, and dispatch is refused) | none |
| skills library `POST`/`DELETE /v1/projects/{id}/skills` | `skilllib.go` | none: library files are kept for a reopen, not project state | none |
| `POST /v1/views/run` | `ViewRun` | none: it runs a read-side command | none |
| `DELETE /v1/block` | none | not registered (the comment at `fleetapi/projects.go:19` only) | none |
| `POST /v1/run` with `project` | `Run` (`server/server.go:580-591`) | **outside both tracks' files**: follow-up below | none |
| ticks | `advanceWith`, `advanceMerges` (also reached from `approvalGate`), `checkLoops` | skip a closed project | Task 3 |

Read before Task 1 (anchors checked at 09d8a3ea):
- `ledger/projects.go:11-39`, `:133-190`
- `ledger/ledger.go:82-147` (schema and `migrate`)
- `daemon/projects.go:80-111` (`tickPlans`), `:141-185` (`AddProject`), `:1192-1314` (summaries)
- `daemon/lead.go` (whole file)
- `daemon/merges.go:648-662,1332-1404`
- `desk/desk.go:241-331` (reboot restore), `:467-487` (`End`)
- `desk/claude.go:82-91`, `desk/asuser.go:25-95`
- `server/projects.go:86-215`
- `tui/project.go:97-146,344-415`
- `tui/leads.go`
- `tui/app.go:178,208-232,326-333,423-475`: read only, to see that only six `proj*Msg` types reach `projState`, and how `visible()` and `Background` work.

---

### Task 1: Ledger — closed state, close stamps, open work, lead archives

**Files:**
- Modify: `fleet/internal/ledger/projects.go:11-39` (schema columns, `ProjectClosed`), `:74-86` (`Project` fields), `:148-156` (`projectCols`, `scanProject`)
- Modify: `fleet/internal/ledger/ledger.go:91` (append `leadArchiveSchema`), `:104-134` (migrate adds)
- Create: `fleet/internal/ledger/close.go`
- Test: `fleet/internal/ledger/close_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces:
  - `const ProjectClosed = "closed"`.
  - `Project.CloseAt`, `Project.ClosedAt` (`time.Time`, json `close_at,omitzero` / `closed_at,omitzero`). `PutProject` never writes them.
  - `func (db *DB) ScheduleClose(project string, at time.Time) (bool, error)`: sets `close_at` only where `state='active' AND close_at IS NULL`. Returns true when it set it.
  - `func (db *DB) CancelClose(project string) (bool, error)`: clears `close_at`. Returns true when one was set.
  - `func (db *DB) CloseProject(project string, at time.Time) (bool, error)`: `active→closed`, `closed_at=at`, `close_at=NULL`, `updated=at`. Returns true on the first call.
  - `func (db *DB) ReopenProject(project string, at time.Time) (bool, error)`: `closed→active`, both stamps NULL, `updated=at`. Returns true on the first call.
  - `type OpenWork struct{ Tasks, Merges, Approvals, Jobs, Questions int }` with `func (w OpenWork) None() bool` and `func (w OpenWork) String() string`.
  - `func (db *DB) ProjectOpenWork(project, lead string) (OpenWork, error)`. It counts:
    - tasks with `closed IS NULL AND (project=? OR assigner=?lead)`;
    - merges in `waiting`, `ready` or `running`;
    - approvals with `project=? AND state='pending'`;
    - jobs in `queued`, `starting` or `running` with `project=?`;
    - relays with `sender=?lead AND kind='question'` and no later relay where `recipient=?lead`.
  - `type LeadArchive struct{ ID int64; Project, Lead, Session, User, Dir, Kept, LastLine, Error string; Closed, Ended, Reopened time.Time }`. `Dir` is where the lead ran; `Kept` is the directory holding `transcript.jsonl` and `screen.txt`.
  - `func (db *DB) AddLeadArchive(a LeadArchive) (int64, error)`
  - `func (db *DB) LeadArchiveOf(project string) (*LeadArchive, error)`: the newest row. Returns `nil, nil` when there is none.
  - `func (db *DB) SetLeadArchiveEnded(id int64, at time.Time) error`
  - `func (db *DB) SetLeadArchiveReopened(id int64, at time.Time) error`

- [ ] **Step 1: Write the failing tests** in `close_test.go` (use `open(t)` from `ledger_test.go:17`; `t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)`):

```go
func TestAClosedProjectStaysListed(t *testing.T) {
	db := open(t)
	db.PutProject(Project{ID: "shop", Repo: "shop", PlanPath: ".fleet/plan.yaml", Base: "main", Created: t0, Updated: t0})
	if ok, err := db.CloseProject("shop", t0.Add(time.Hour)); !ok || err != nil { t.Fatal(ok, err) }
	if ok, _ := db.CloseProject("shop", t0.Add(2*time.Hour)); ok { t.Fatal("closed twice") }
	ps, _ := db.Projects(false)
	if len(ps) != 1 || ps[0].State != ProjectClosed || !ps[0].ClosedAt.Equal(t0.Add(time.Hour)) || !ps[0].CloseAt.IsZero() {
		t.Fatalf("%+v", ps)
	}
}

func TestScheduleAndCancelClose(t *testing.T) {
	// ScheduleClose true, then false (already set); PutProject (lead change) keeps CloseAt;
	// CancelClose true, then false; ScheduleClose on a closed project false.
}

func TestReopenClearsBothStamps(t *testing.T) {
	// Schedule at t0+30m, Close at t0+30m, Reopen at t0+2h: State "active", CloseAt and ClosedAt zero, Updated t0+2h; Reopen again false.
}

func TestOpenWorkCountsWhatAProjectStillHas(t *testing.T) {
	// OpenTask T1 (agent-01, assigner lead-shop) and SetTaskPlan T1 under shop; OpenTask T2 by lead-shop filed under none;
	// OpenTask T3 + CloseTask T3; AddMerge waiting + AddMerge merged; AddApproval pending Project shop;
	// AddJob running Project shop; AddRelay{From: "lead-shop", To: "operator", Kind: KindQuestion}.
	w, _ := db.ProjectOpenWork("shop", "lead-shop")
	if w != (OpenWork{Tasks: 2, Merges: 1, Approvals: 1, Jobs: 1, Questions: 1}) || w.None() { t.Fatalf("%+v", w) }
	if got := w.String(); got != "2 tasks, 1 merge, 1 approval, 1 job, 1 question open" { t.Fatal(got) }
	// AddRelay{From: "operator", To: "lead-shop", Kind: KindAnswer}: Questions 0. Close T1, T2, the merge, the job, decide the approval: None() true, String() "".
}

func TestLeadArchiveRows(t *testing.T) {
	// LeadArchiveOf("shop") nil, nil; AddLeadArchive two rows; LeadArchiveOf returns the second (ID larger);
	// SetLeadArchiveEnded/Reopened set Ended/Reopened on that row only.
}

func TestAnOldLedgerGainsTheCloseColumns(t *testing.T) {
	// sql.Open a file in t.TempDir(), create the projects table exactly as projectsSchema at 2e002c26 (no close_at/closed_at),
	// insert one row, close it; Open(path) succeeds; Project("shop") has zero CloseAt and ClosedAt.
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `cd fleet && go test ./internal/ledger -run 'TestAClosedProjectStaysListed|TestScheduleAndCancelClose|TestReopenClearsBothStamps|TestOpenWorkCountsWhatAProjectStillHas|TestLeadArchiveRows|TestAnOldLedgerGainsTheCloseColumns' -count=1`
Expected: FAIL to compile with `undefined: ProjectClosed` (and the new methods).

- [ ] **Step 3: Implement.**
  - Add `close_at INTEGER, closed_at INTEGER` to the `projects` CREATE.
  - Add the matching `{"projects", "close_at", "INTEGER"}` and `{"projects", "closed_at", "INTEGER"}` entries to `migrate`.
  - Extend `projectCols` and `scanProject` with `close_at`, `closed_at` (via `sql.NullInt64` and `fromUnix`).
  - `leadArchiveSchema` in `close.go`:
    `CREATE TABLE IF NOT EXISTS lead_archives (id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, lead TEXT NOT NULL, session TEXT, user TEXT, dir TEXT NOT NULL, kept TEXT NOT NULL, last_line TEXT, error TEXT, closed INTEGER NOT NULL, ended INTEGER, reopened INTEGER); CREATE INDEX IF NOT EXISTS lead_archives_project ON lead_archives(project, id);`
  - `OpenWork.String` joins the non-zero counts as `"%d task(s)"` style: singular at 1, else plural with `s`. The order is tasks, merges, approvals, jobs, questions, followed by ` open`. It returns `""` when every count is 0.

- [ ] **Step 4: Run them and see them pass**

Run: the command from Step 2.
Expected: `ok  	github.com/MelloB1989/karmax/fleet/internal/ledger`. Then `go test ./internal/ledger -count=1` passes whole.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/ledger/projects.go fleet/internal/ledger/ledger.go fleet/internal/ledger/close.go fleet/internal/ledger/close_test.go
git commit -m "ledger: a project can be closed, its close scheduled, its open work counted and its lead's conversation indexed

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 2: Desk — a lead's screen, transcript and resumability; an ended lead stays gone

**Files:**
- Create: `fleet/internal/desk/archive.go`
- Test: `fleet/internal/desk/archive_test.go`

**Interfaces:**
- Consumes: `m.capture` (`tmux.go:223`), `m.find`, `sessionID` (`claude.go:82`), `m.resumable`, `m.resumableAs`, `m.runAs` (`asuser.go:26`).
- Produces (all on `*desk.Manager`; `End` is already there and unchanged):
  - `const MaxTranscript = 64 << 20`
  - `func (m *Manager) Screen(ctx context.Context, name string, lines int) (string, error)`: the session's last lines, ANSI kept, at most `maxLines`. Returns `ErrNoSession` for a name that is not recorded.
  - `func (m *Manager) Transcript(ctx context.Context, user, id string) ([]byte, error)`: reads `ClaudeDir/projects/*/<id>.jsonl` (the newest match by mtime). With `user`, it reads that user's `~/.claude/projects/*/<id>.jsonl` through `runAs` instead. An id that fails `sessionID` returns an error wrapping `ErrInvalid`; a missing file returns an error wrapping `os.ErrNotExist`; more than `MaxTranscript` bytes returns an error.
  - `func (m *Manager) Resumable(user, id string) bool`: `m.resumable(id)` when `user == ""`, else `m.resumableAs(user, id)`.

- [ ] **Step 1: Write the failing tests** (every one starts `d := newTestDesk(t)`, which skips without tmux):

```go
func TestScreenIsASessionsLastLines(t *testing.T) {
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code/api", Command: "claude --model opus"}) // the helper's fake claude prints "fake claude <id> in <dir>"
	eventually(t, "the screen", func() bool { s, err := d.Screen(context.Background(), "lead-shop", 50); return err == nil && strings.Contains(s, "fake claude") })
	if _, err := d.Screen(context.Background(), "nope", 50); !errors.Is(err, ErrNoSession) { t.Fatal(err) }
}

func TestTranscriptIsTheSessionsJSONL(t *testing.T) {
	d := newTestDesk(t)
	id := "0b5e7c1a-1111-4222-8333-944455556666"
	os.MkdirAll(filepath.Join(d.ClaudeDir, "projects", "-code-shop"), 0o755)
	os.WriteFile(filepath.Join(d.ClaudeDir, "projects", "-code-shop", id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600)
	b, err := d.Transcript(context.Background(), "", id)
	if err != nil || string(b) != `{"type":"user"}`+"\n" { t.Fatalf("%q %v", b, err) }
	if _, err := d.Transcript(context.Background(), "", "1c2d3e4f-0000-4000-8000-000000000000"); !errors.Is(err, os.ErrNotExist) { t.Fatal(err) }
	if _, err := d.Transcript(context.Background(), "", "../../etc"); !errors.Is(err, ErrInvalid) { t.Fatal(err) }
	if !d.Resumable("", id) || d.Resumable("", "1c2d3e4f-0000-4000-8000-000000000000") { t.Fatal("resumable") }
}

// The anti-goal: an archived lead never comes back on the desk after a reboot; the other sessions do.
func TestAnEndedLeadIsNotBroughtBackAfterAReboot(t *testing.T) {
	d := newTestDesk(t)
	if !strings.HasPrefix(d.Socket, "dt-") { t.Fatalf("not a scratch socket: %s", d.Socket) }
	d.create(fleetapi.DeskCreate{Name: "keep", Dir: "~", Command: "shell"})
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code/api", Command: "claude --model opus"})
	if err := d.End(context.Background(), "lead-shop"); err != nil { t.Fatal(err) }
	if out := d.tmux("has-session", "-t", "=keep"); out != "" { t.Fatalf("keep was ended too: %q", out) }
	d.tmux("kill-server") // the test's own scratch server, standing in for the reboot
	d.boot = "boot-2"
	d.restart()
	if err := d.Sync(context.Background()); err != nil { t.Fatal(err) }
	if got := names(d.list(0)); !slices.Equal(got, []string{"keep:0"}) { t.Fatalf("after the reboot: %v", got) }
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/desk -run 'TestScreenIsASessionsLastLines|TestTranscriptIsTheSessionsJSONL|TestAnEndedLeadIsNotBroughtBackAfterAReboot' -count=1`
Expected: FAIL to compile with `d.Screen undefined`.

- [ ] **Step 3: Implement** `Screen`, `Transcript` and `Resumable` in `archive.go`.
  - `Screen` takes `m.mu`, then `m.loadAll()` and `m.find`, then `m.capture`.
  - `Transcript` as another user runs, through `runAs`: `set -- "$HOME"/.claude/projects/*/"$1".jsonl; [ -f "$1" ] && head -c <MaxTranscript+1> "$1"`, with the id passed as `$1`, never spliced into the script.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2. Expected: `ok  	github.com/MelloB1989/karmax/fleet/internal/desk`. Then `go test ./internal/desk -count=1` (the whole package).

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/desk/archive.go fleet/internal/desk/archive_test.go
git commit -m "desk: a session's screen, its Claude Code transcript and whether it resumes, for keeping a closed project's lead

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 3: Daemon — a closed project refuses every write, and the ticks and leads leave it alone

**Files:**
- Create: `fleet/internal/daemon/closed.go`
- Modify: `fleet/internal/daemon/projects.go`:
  - `:80-111`: `tickPlans` hands `checkLoops` only projects that are not closed
  - `:242-248`: `importPlan` refuses under the lock
  - `:390-397`: `advanceWith` returns early for a closed project
  - `:797-809`: `lockMyPlanTask` refuses
  - `:1107-1109`: `DispatchPlanTask` refuses after the lock
- Modify: `fleet/internal/daemon/merges.go`:
  - `:155-157`: `RequestMerge` refuses after the lock
  - `:1431-1433`: `CancelMerge` refuses after the lock
  - `:675-678`: `advanceMerges` returns early for a closed project
- Modify: `fleet/internal/daemon/lead.go`:
  - `:206`: `tellLead` re-reads the project's state and drops the message for a closed one, telling neither the lead nor the operator
  - `:233`: `leadToken` refuses a closed project
- Test: `fleet/internal/daemon/closed_writes_test.go`

**Interfaces:**
- Consumes: `ledger.ProjectClosed`, `db.CloseProject` (Task 1).
- Produces:
  - `var ErrProjectClosed = fmt.Errorf("%w: project closed", ErrConflict)`
  - `func (f *Fleet) ProjectWritable(id string) error`. For a closed project it returns `fmt.Errorf("%w: %s; fleetctl project reopen %s brings it back", ErrProjectClosed, id, id)`. It returns nil for an unknown or open project, so the operation itself answers 404.
  - `leadToken(project)` on a closed project returns `fmt.Errorf("project %s is closed: its lead has no token", project)` and writes no file. It refuses only when the project's row exists and is `closed`. A project with no row yet (`AddProject` starts its lead between its two `PutProject` calls, `projects.go:157-170`) still gets its token.

- [ ] **Step 1: Write the failing tests** (use `projectFleet(t, shopPlan)` from `projects_test.go:132` and `t1 := t0.Add(time.Hour)`):

```go
var t1 = t0.Add(time.Hour)

// closedShop is shop added (cart working on an agent), then closed in the ledger with its work still open.
func closedShop(t *testing.T) (*Fleet, *fakeDesk, ledger.PlanTask)

func TestAClosedProjectRefusesEveryWrite(t *testing.T) {
	f, _, cart := closedShop(t)
	ctx := context.Background()
	ft, _ := f.db.Task(cart.Task) // as projects_test.go:445 finds a plan task's agent
	agent := ft.Agent
	for name, call := range map[string]func() error{
		"import":       func() error { return f.ImportPlan(ctx, "shop", t1) },
		"dispatch":     func() error { _, err := f.DispatchPlanTask(ctx, "shop", "checkout", t1); return err },
		"merge":        func() error { _, err := f.RequestMerge(ctx, fleetapi.MergeRequest{Project: "shop", Task: cart.Task, Queue: true}, t1); return err },
		"merge cancel": func() error { _, err := f.CancelMerge(ctx, "shop", cart.Task, "operator", t1); return err },
		"block":        func() error { _, err := f.Block(ctx, fleetapi.BlockRequest{From: agent, On: "checkout", Reason: "rates"}, t1); return err },
		"park":         func() error { return f.Park(ctx, fleetapi.ParkRequest{From: agent, Handoff: "half done"}, t1) },
	} {
		err := call()
		if !errors.Is(err, ErrProjectClosed) || !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "project closed") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if f.ProjectWritable("shop") == nil || f.ProjectWritable("nope") != nil { t.Fatal("ProjectWritable") }
}

func TestTicksLeaveAClosedProjectAlone(t *testing.T) {
	// closedShop; merge(t, f, "cart", t1) so checkout would be released; f.Tick(ctx, t1); f.Settle();
	// planTask(t, f, "checkout").State is still ledger.PlanPlanned (not released, not dispatched); f.repoBase("shop") == "".
}

// Review Focus 1: once closed, nothing mints the lead a token again.
func TestAClosedProjectsLeadGetsNoNewToken(t *testing.T) {
	f, d, _ := closedShop(t)
	tok := filepath.Join(f.leadsDir(), "shop.token")
	os.Remove(tok) // inside the test's temp state dir
	p, _ := f.db.Project("shop")
	before := len(d.told)
	f.tellLead(context.Background(), *p, "anything", t1)
	if _, err := os.Stat(tok); !errors.Is(err, os.ErrNotExist) { t.Fatal("tellLead minted a token") }
	if _, err := f.leadToken("shop"); err == nil || !strings.Contains(err.Error(), "closed") { t.Fatal(err) }
	if len(d.told) != before || len(f.notify.(*outbox).alerts) != 0 { t.Fatal("a closed project's lead or the operator was told") }
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/daemon -run 'TestAClosedProjectRefusesEveryWrite|TestTicksLeaveAClosedProjectAlone|TestAClosedProjectsLeadGetsNoNewToken' -count=1`
Expected: FAIL to compile with `undefined: ErrProjectClosed`.

- [ ] **Step 3: Implement** `closed.go` and the guards listed under Files.
  - Every guard runs *after* `projLock` is taken, so a close and a write never interleave.
  - Guards test `== ledger.ProjectClosed` only, so `paused` and `archived` behave as they do today.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2. Expected: `ok  	github.com/MelloB1989/karmax/fleet/internal/daemon`. Then the whole package, `go test ./internal/daemon -count=1`, must stay green.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/daemon/closed.go fleet/internal/daemon/closed_writes_test.go fleet/internal/daemon/projects.go fleet/internal/daemon/merges.go fleet/internal/daemon/lead.go
git commit -m "fleetd: a closed project refuses imports, dispatches, merges, blocks and parks with 409 project closed; ticks and leads leave it alone

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 4: Daemon — closing a project, in order, finished after a restart

**Files:**
- Create: `fleet/internal/daemon/close.go` (the closing half), `fleet/internal/daemon/transcript.go`
- Modify: `fleet/internal/daemon/projects.go:88-91`: in `tickPlans`, a closed project gets `f.finishClose(ctx, p, now)` before `continue`.
- Modify: `fleet/internal/fleetapi/projects.go`: add `LeadConversation` and `ConversationTurn`.
- Test: `fleet/internal/daemon/close_test.go`, `fleet/internal/daemon/transcript_test.go`

**Interfaces:**
- Consumes:
  - Task 1: `db.CloseProject`, `AddLeadArchive`, `LeadArchiveOf`, `SetLeadArchiveEnded`.
  - Task 2: the desk methods.
  - Task 3: `ErrProjectClosed`.
- Produces:
  - `type leadCloser interface { Screen(ctx context.Context, name string, lines int) (string, error); Transcript(ctx context.Context, user, id string) ([]byte, error); Resumable(user, id string) bool; End(ctx context.Context, name string) error }`. This is an optional interface on the lead desk, like `skillDesk` (`lead.go:32`); `*desk.Manager` satisfies it.
  - `func (f *Fleet) closeNow(ctx context.Context, p ledger.Project, now time.Time) error`: step 1 (`db.CloseProject`), then `finishClose`. It returns `ErrConflict` when the project is not active.
  - `func (f *Fleet) finishClose(ctx context.Context, p ledger.Project, now time.Time)`: steps 2–4, each skipped once done. It returns at once, touching only the DB, when `LeadArchiveOf(p.ID)` has `Closed == p.ClosedAt` and a non-zero `Ended`. When called from the tick, it takes `projLock(p.ID)` and re-reads the project first, returning if the project is no longer `closed`, so it cannot end a lead that a reopen just started. `closeNow` already holds the lock and calls an unlocked `finishCloseLocked`.
  - `func (f *Fleet) revokeLeadToken(project string) error`: removes `leadsDir/<id>.token` and `<id>.briefed`, and sets `f.proj.leads = nil` under `f.proj.mu`.
  - `func (f *Fleet) keepLead(ctx context.Context, p ledger.Project, now time.Time) (ledger.LeadArchive, error)`
  - `func (f *Fleet) leadArchiveDir(project string, closed time.Time) string`: `filepath.Join(f.cfg.StateDir, "lead-archive", project, strconv.FormatInt(closed.Unix(), 10))`, created 0o700, its files 0o600.
  - `func (f *Fleet) LeadConversation(id string) (*fleetapi.LeadConversation, error)`. An unknown project, or one with no kept lead, returns an error wrapping `ErrNoTask` (404).
  - `func parseTranscript(b []byte, maxTurns int) ([]fleetapi.ConversationTurn, bool)` and `func lastLine(turns []fleetapi.ConversationTurn, screen string) string`.
  - Constants: `maxTurns = 2000`, `maxTurnText = 8000` (runes, then `…`), `screenLines = 500`.
  - fleetapi:
    - `type ConversationTurn struct{ Role string \`json:"role"\`; Text string \`json:"text"\`; At time.Time \`json:"at,omitzero"\` }`
    - `const ( TurnUser = "user"; TurnAssistant = "assistant"; TurnTool = "tool"; TurnScreen = "screen" )`
    - `type LeadConversation struct{ Project, Lead, Session, Kept, Error string; ClosedAt time.Time; Turns []ConversationTurn; Truncated bool }`, with json tags `project, lead, session,omitempty, kept,omitempty, error,omitempty, closed_at, turns, truncated,omitempty`. `Turns` runs oldest first, and the last turn is the final screen (`TurnScreen`, ANSI stripped with `ansi.Strip`).

The four steps, exactly the design's order:
1. `db.CloseProject(id, now)` sets state `closed` and `closed_at`.
2. `revokeLeadToken`.
3. `keepLead`:
   - Find the lead's session in `List(ctx, 0)` by `p.Lead`. Its `DeskSession.Claude` is the session id and its `Dir` is the directory.
   - Get the screen with `Screen(ctx, p.Lead, screenLines)` and the transcript with `Transcript(ctx, cfg.Leads.User, sid)`. Write `transcript.jsonl` and `screen.txt` into `leadArchiveDir`.
   - Set `LastLine = lastLine(parseTranscript(...), screen)`.
   - What fails goes into `Error`. A missing desk becomes `"this fleetd has no desk"`; no session becomes `"no desk session lead-<id>"`. Then `AddLeadArchive`.
4. `End(ctx, p.Lead)`, where `ErrNoSession` counts as ended, then `SetLeadArchiveEnded`. A desk that is not a `leadCloser`, or no desk at all, ends nothing and is stamped ended too, so the pass stops retrying. If the ledger row cannot be written, step 4 does not run and the next pass retries.

`fleet.project_closed` is an event with `{"project": id}`.

- [ ] **Step 1: Write the failing tests.** In `close_test.go`, define the helpers the later daemon tasks reuse:

```go
// closeDesk is fakeDesk that is also a leadCloser; each call notes what fleetd had done by then.
type closeDesk struct {
	*fakeDesk
	f                         *Fleet
	mu                        sync.Mutex
	calls, ended              []string // calls: "screen lead-shop closed token=gone", "transcript <sid> closed token=gone", "end lead-shop"
	busy, resumable           bool
	session, transcript, screen string
}
// List: fakeDesk's creates not ended, each with Claude: session, Busy: busy, Dir: its create's Dir.

// doneShop is shop added at t0 on a closeDesk, every fleet task closed, cart and checkout merged, m1 done.
func doneShop(t *testing.T) (*Fleet, *closeDesk, *fakeRepo)

const sid = "0b5e7c1a-1111-4222-8333-944455556666"

// readFile is a file's text, failing the test when it cannot be read.
func readFile(t *testing.T, path string) string

// The real desk is a leadCloser: without this, a drifted signature would close projects and leave their leads running.
var _ leadCloser = (*desk.Manager)(nil)
```

(The assertion goes in `close_test.go`. The daemon already imports `desk` in `lead_trust.go`, so there is no import cycle.)

(`t1` is declared once, in Task 3's `closed_writes_test.go`. The notifier in Task 3's test is the `*outbox` that `newFleet` passes to `New`, as `daemon_test.go:236` does.)

```go
func TestClosingRunsItsStepsInOrder(t *testing.T) {
	f, d, _ := doneShop(t)
	d.session, d.screen = sid, "\x1b[1mlead-shop\x1b[0m idle"
	d.transcript = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"All merged.\nDone here."}]}}` + "\n"
	old := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil { t.Fatal(err) }
	want := []string{"screen lead-shop closed token=gone", "transcript " + sid + " closed token=gone", "end lead-shop"}
	if !slices.Equal(d.calls, want) { t.Fatalf("calls %q", d.calls) }
	p, _ = f.db.Project("shop")
	a, _ := f.db.LeadArchiveOf("shop")
	kept := filepath.Join(f.cfg.StateDir, "lead-archive", "shop", strconv.FormatInt(t1.Unix(), 10))
	if p.State != ledger.ProjectClosed || !p.ClosedAt.Equal(t1) || a.Session != sid || a.Kept != kept || a.LastLine != "Done here." || a.Ended.IsZero() || a.Dir != "/code/shop" {
		t.Fatalf("%+v %+v", p, a)
	}
	if readFile(t, filepath.Join(kept, "transcript.jsonl")) != d.transcript || readFile(t, filepath.Join(kept, "screen.txt")) != d.screen { t.Fatal("kept files") }
	f.Tick(context.Background(), t1.Add(time.Minute)); f.Settle()
	if _, ok := f.LeadProject(old); ok { t.Fatal("the old token is accepted") }
	if !slices.Equal(d.ended, []string{"lead-shop"}) || len(d.calls) != 3 { t.Fatalf("ended %q calls %q", d.ended, d.calls) }
}

// Review Focus 2.
func TestAnInterruptedCloseIsFinishedByTheNextTick(t *testing.T) {
	// doneShop; d.session = sid; f.db.CloseProject("shop", t1) only (fleetd stopped after step 1);
	// f.Tick(ctx, t1.Add(time.Minute)); f.Settle(): token file gone, LeadArchiveOf has Ended set, d.ended == ["lead-shop"];
	// Tick + Settle again: len(d.calls) unchanged (nothing kept or ended twice).
}

func TestClosingWithNoDeskStillClosesAndSaysWhy(t *testing.T) {
	// doneShop; f.SetLeadDesk(nil); closeNow: State closed; archive Error == "this fleetd has no desk", Ended set.
}

func TestTheKeptConversationReadsBack(t *testing.T) {
	// after TestClosingRunsItsStepsInOrder's close: c, _ := f.LeadConversation("shop");
	// c.Session == sid, c.ClosedAt == t1, c.Turns[0] == {Role: "assistant", Text: "All merged.\nDone here."},
	// last turn == {Role: "screen", Text: "lead-shop idle"};
	// f.LeadConversation("nope") and an active project with no archive: errors.Is(err, ErrNoTask).
}
```

In `transcript_test.go`:

```go
func TestParseTranscriptKeepsWordsAndToolNames(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"user","timestamp":"2026-12-01T11:00:00Z","message":{"role":"user","content":"Plan m1 for shop."}}`,
		`{"type":"assistant","timestamp":"2026-12-01T11:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"Reading the plan."},{"type":"tool_use","name":"Bash","input":{"command":"fleetctl project show shop"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`not json`,
		`{"type":"summary","summary":"x"}`,
	}, "\n")
	turns, cut := parseTranscript([]byte(in), 10)
	at := func(s string) time.Time { t, _ := time.Parse(time.RFC3339, s); return t }
	want := []fleetapi.ConversationTurn{
		{Role: "user", Text: "Plan m1 for shop.", At: at("2026-12-01T11:00:00Z")},
		{Role: "assistant", Text: "Reading the plan.", At: at("2026-12-01T11:00:05Z")},
		{Role: "tool", Text: "Bash", At: at("2026-12-01T11:00:05Z")},
	}
	if cut || !reflect.DeepEqual(turns, want) { t.Fatalf("%+v %v", turns, cut) }
}

func TestParseTranscriptKeepsTheNewestTurns(t *testing.T) {
	// five user lines "1".."5", maxTurns 2: turns are "4","5", cut true; one text of 9000 'x': 8000 runes then "…".
}

func TestLastLineIsTheLeadsLastWords(t *testing.T) {
	// lastLine([{assistant "a\n\nDone here.\n"}], "x") == "Done here."; no assistant turn: the screen's last non-blank line,
	// ANSI stripped ("\x1b[1m> \x1b[0m\n\n" gives ">"); a 300-rune line is clipped to 200 runes.
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/daemon -run 'TestClosingRunsItsStepsInOrder|TestAnInterruptedCloseIsFinishedByTheNextTick|TestClosingWithNoDeskStillClosesAndSaysWhy|TestTheKeptConversationReadsBack|TestParseTranscript|TestLastLine' -count=1`
Expected: FAIL to compile with `f.closeNow undefined`.

- [ ] **Step 3: Implement** `close.go` (the closing functions above), `transcript.go`, the fleetapi types and the `tickPlans` line.
  - Parsing: each JSONL line is `{"type", "timestamp", "message": {"role", "content"}}`. `content` is a string or an array of blocks.
  - Blocks: a `text` block becomes a turn of that role, and a `tool_use` block becomes a `tool` turn whose text is its `name`. `tool_result`, meta and other line types are skipped. A bad line is skipped.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2. Expected: `ok  	github.com/MelloB1989/karmax/fleet/internal/daemon`. Then the whole package, `go test ./internal/daemon -count=1`, must pass.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/daemon/close.go fleet/internal/daemon/transcript.go fleet/internal/daemon/close_test.go fleet/internal/daemon/transcript_test.go fleet/internal/daemon/projects.go fleet/internal/fleetapi/projects.go
git commit -m "fleetd: closing a project revokes its lead's token, keeps its conversation and ends only lead-<id>; a close cut short is finished by the next pass

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 5: Daemon — when a project is done: the grace, its cancel, closing by hand

**Files:**
- Modify: `fleet/internal/config/projects.go`:
  - `:144-164`: `CloseGrace time.Duration \`yaml:"close_grace"\``, with the doc comment `// CloseGrace is how long a done project waits before fleetd closes it; default 30m.`
  - `:415-422`: `dur(&p.CloseGrace, 30*time.Minute)`
  - `:555`: refuse a negative value with `projects: close_grace %s: want a duration above 0`
- Create: `fleet/internal/config/projects_test.go`
- Modify: `fleet/internal/daemon/close.go` (the deciding half), `fleet/internal/daemon/projects.go`:
  - `:100`: after `advanceWith`, `f.closeCheck(ctx, p.ID, now)`
  - `:1243-1244`: the summary's new fields
- Modify: `fleet/internal/fleetapi/projects.go`:
  - `ProjectSummary` gets `CloseAt time.Time \`json:"close_at,omitzero"\``, `ClosedAt time.Time \`json:"closed_at,omitzero"\`` and `LastLine string \`json:"last_line,omitempty"\``.
  - `type ProjectClose struct{ Now bool \`json:"now,omitempty"\` }`
  - `const ( ProjectClosed = "closed"; LeadArchived = "archived" )`
- Modify: `fleet/internal/daemon/skills/fleet-lead/SKILL.md`: a new section `## When the project is done`, after `## The merge gate`.
- Test: `fleet/internal/daemon/close_grace_test.go`

**Interfaces:**
- Consumes:
  - Task 1: `ScheduleClose`, `CancelClose`, `ProjectOpenWork`, `SetMilestoneState` (existing).
  - Task 4: `closeNow`, `closeDesk`, `doneShop`.
- Produces:
  - `const closeBusyWait = 10 * time.Minute`
  - `func (f *Fleet) closeCheck(ctx context.Context, id string, now time.Time)`: runs under `projLock`, for an active project only.
  - `func (f *Fleet) projectDone(p ledger.Project, now time.Time) (bool, string)`. When not done, the second value says why: `"no milestones yet"`, `"milestone m2 is planned"`, `"plan task cart is working"`, or `OpenWork.String()`.
  - `func (f *Fleet) settleMilestones(project string, now time.Time)`
  - `func (f *Fleet) CloseProject(ctx context.Context, id string, in fleetapi.ProjectClose, now time.Time) (*fleetapi.ProjectSummary, error)`. It returns `ErrConflict` with `project %s is already closed`, `ErrConflict` with `project %s is not done: <why>`, or `ErrNoTask` for an unknown id.
  - In the summary, a closed project has `LeadState: fleetapi.LeadArchived` and `LastLine` taken from `LeadArchiveOf`.

`closeCheck`, in order:
1. Settle the milestones.
2. Not done with `CloseAt` set: `CancelClose`, then tell the lead `project %s has work again (%s): its close at %s is cancelled.` and emit the event `fleet.project_close_cancelled`.
3. Done with `CloseAt` zero: `ScheduleClose(now+grace)`. Only when it returns true, tell the lead `project %s is done: every milestone is done and nothing is open. fleetd closes it at %s (in %s) unless more work is added: a milestone in plan.yaml, a dispatched task or a queued merge keeps it open.`, with the gap via `Dur`. Emit the event `fleet.project_close_scheduled`.

Every time in a tell is `at.UTC().Format("15:04 MST")`, so it reads the same on every host.
4. Done with `now >= CloseAt`: when the lead's desk session is `Busy` and `now < CloseAt+closeBusyWait`, wait for a later pass. Otherwise call `closeNow`.

`CloseProject` with `Now` calls `closeNow` at once (no busy wait). Without `Now`, it arms the grace as step 3 does and returns the summary with `CloseAt`.

- [ ] **Step 1: Write the failing tests**

```go
// config/projects_test.go
func TestCloseGraceDefaultsTo30m(t *testing.T) {
	c, err := Parse([]byte("home: /home/op\n"))
	if err != nil || c.Projects.CloseGrace != 30*time.Minute { t.Fatal(c.Projects.CloseGrace, err) }
	c, err = Parse([]byte("home: /home/op\nprojects: {close_grace: 2h}\n"))
	if err != nil || c.Projects.CloseGrace != 2*time.Hour { t.Fatal(err) }
	if _, err := Parse([]byte("home: /home/op\nprojects: {close_grace: -1m}\n")); err == nil || !strings.Contains(err.Error(), "close_grace") { t.Fatal(err) }
}
```

(If `Parse` needs more keys than `home:` to succeed, reuse `example` from `config_test.go:12` the way `config_test.go:27` does: `Parse([]byte(example + "projects: {close_grace: 2h}\n"))`.)

```go
// daemon/close_grace_test.go
func TestADoneProjectGetsAGraceAndItsLeadIsTold(t *testing.T) {
	f, d, _ := doneShop(t)
	f.closeCheck(context.Background(), "shop", t1)
	p, _ := f.db.Project("shop")
	told := d.toldLead()
	if p.State != ledger.ProjectActive || !p.CloseAt.Equal(t1.Add(30*time.Minute)) || !strings.Contains(told[len(told)-1], "closes it at 13:30 UTC (in 30m) unless more work is added") {
		t.Fatalf("%+v %q", p, told)
	}
	f.closeCheck(context.Background(), "shop", t1.Add(time.Minute))
	if len(d.toldLead()) != len(told) { t.Fatal("told twice") }
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute-time.Second))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectActive { t.Fatal("closed before its time") }
	f.closeCheck(context.Background(), "shop", t1.Add(30*time.Minute))
	if p, _ := f.db.Project("shop"); p.State != ledger.ProjectClosed { t.Fatal("not closed at its time") }
}

func TestAPendingCloseIsReadFromTheLedger(t *testing.T) {
	// doneShop; f.db.ScheduleClose("shop", t1) (as a fleetd before a restart did); closeCheck at t1: State closed;
	// no told line contains "closes it at".
}

func TestNewWorkCancelsAPendingClose(t *testing.T) {
	for name, work := range map[string]func(f *Fleet, repo *fakeRepo){
		"a new milestone":    func(f *Fleet, repo *fakeRepo) { repo.set("c2", ".fleet/plan.yaml", shopPlan+"  - id: m2\n    title: Receipts\n    tasks:\n      - {id: receipts, title: Receipts}\n"); f.ImportPlan(context.Background(), "shop", t1) },
		"an open task":       func(f *Fleet, _ *fakeRepo) { f.db.OpenTask("T9", "agent-03", "lead-shop", t1) },
		"a queued merge":     func(f *Fleet, _ *fakeRepo) { f.db.AddMerge(ledger.Merge{Project: "shop", Task: "T9", Repo: "shop", Branch: "fleet/agent-03/x", Base: "main", State: ledger.MergeWaiting, At: t1}) },
		"a pending approval": func(f *Fleet, _ *fakeRepo) { f.db.AddApproval(ledger.Approval{Agent: "lead-shop", Tool: "merge", Project: "shop", Kind: "merge", State: ledger.Pending, At: t1, Expires: t1.Add(72 * time.Hour)}) },
		"a lead's question":  func(f *Fleet, _ *fakeRepo) { f.db.AddRelay(ledger.Relay{From: "lead-shop", To: "operator", Kind: ledger.KindQuestion, Text: "ship it?", At: t1}) },
	} {
		t.Run(name, func(t *testing.T) {
			f, d, repo := doneShop(t)
			f.closeCheck(context.Background(), "shop", t1)
			work(f, repo)
			f.closeCheck(context.Background(), "shop", t1.Add(time.Minute))
			p, _ := f.db.Project("shop")
			told := d.toldLead()
			if !p.CloseAt.IsZero() || p.State != ledger.ProjectActive || !strings.Contains(told[len(told)-1], "its close at 13:30 UTC is cancelled") {
				t.Fatalf("%+v %q", p, told)
			}
		})
	}
}

// The anti-goal: a project still planning never closes.
func TestAProjectStillPlanningNeverCloses(t *testing.T) {
	// PutProject "web" with no import: closeCheck at t1 leaves CloseAt zero. ImportPlan("web", ledger.Plan{Milestones: [{ID: "m1"}]})
	// with no tasks: still zero, and projectDone's why is "milestone m1 is planned".
}

func TestAMilestoneWhoseLastTaskWasDroppedIsDone(t *testing.T) {
	// doneShop but checkout cancelled (UpdatePlanTask State PlanCancelled) and m1 still planned: closeCheck at t1
	// makes m1 "done" (Milestones) and sets CloseAt.
}

// Review Focus 4.
func TestABusyLeadDelaysTheClose(t *testing.T) {
	// doneShop; d.busy = true; closeCheck at t1 (arms 13:30), at t1+30m: still active; at t1+30m+closeBusyWait: closed.
}

func TestCloseByHand(t *testing.T) {
	// "web" (no milestones): CloseProject(..., ProjectClose{}, t1) is ErrConflict containing "is not done: no milestones yet".
	// doneShop: CloseProject{} gives s.State "active", s.CloseAt t1+30m; CloseProject{Now: true} gives s.State "closed",
	// s.ClosedAt t1, s.LeadState "archived"; again: ErrConflict "is already closed"; "nope": ErrNoTask.
}

func TestAClosedProjectIsListedWithWhenAndItsLeadsLastLine(t *testing.T) {
	// close as TestClosingRunsItsStepsInOrder does; ps, _ := f.ProjectList(false): one shop, State "closed", ClosedAt t1,
	// LastLine "Done here.", LeadState "archived".
}

func TestTheLeadSkillSaysWhenAProjectCloses(t *testing.T) {
	for _, want := range []string{"## When the project is done", "closes 30 minutes after its last milestone is done", "Adding a milestone keeps it open", "fleetctl project reopen"} {
		if !bytes.Contains(leadSkill, []byte(want)) { t.Errorf("the fleet-lead skill lacks %q", want) }
	}
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/config -run TestCloseGrace -count=1 && go test ./internal/daemon -run 'TestADoneProject|TestAPendingClose|TestNewWorkCancels|TestAProjectStillPlanning|TestAMilestoneWhoseLastTask|TestABusyLead|TestCloseByHand|TestAClosedProjectIsListed|TestTheLeadSkillSays' -count=1`
Expected: FAIL to compile with `c.Projects.CloseGrace undefined`.

- [ ] **Step 3: Implement** the config key, `closeCheck`, `projectDone`, `settleMilestones`, `CloseProject`, the `tickPlans` call, the summary fields and the skill section. The skill text:

```markdown
## When the project is done

Your project closes 30 minutes after its last milestone is done
(the default `projects.close_grace`), once nothing else is open: every plan
task merged or cancelled, and no task, merge, approval, job or question of
yours still waiting. fleetd tells you the time it will close.
Adding a milestone keeps it open, and so does dispatching a task or queueing
a merge; fleetd tells you when the close is cancelled. Report to the operator
before the last merge lands. When the project closes, your token stops working
and this session ends. Your conversation is kept, and the operator's
`fleetctl project reopen <project>` brings you back in it.
```

  The test matches each phrase within one line, so keep each of `closes 30 minutes after its last milestone is done` and `Adding a milestone keeps it open` on a single line.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2. Expected: both packages `ok`.
Then run the whole package, `go test ./internal/daemon -count=1`. This task changes what every pass does to a project that is done.
  - The tests that mark plan tasks merged are in `integ3_test.go`, `projects_fix_test.go`, `projects_test.go`, `rt1_park_test.go` and `worktrees_test.go` (all via `merge`, `projects_test.go:163`). Most still have the agents' ledger tasks open, so they are not "done".
  - If one of them now counts an extra lead tell or sees `closed`, follow the Global Constraints exit: update its expectation and name it in the commit.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/config/projects.go fleet/internal/config/projects_test.go fleet/internal/daemon/close.go fleet/internal/daemon/close_grace_test.go fleet/internal/daemon/projects.go fleet/internal/fleetapi/projects.go fleet/internal/daemon/skills/fleet-lead/SKILL.md
git commit -m "fleetd: a done project closes after projects.close_grace (30m) unless work comes back; close by hand; the lead skill says so

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 6: Daemon — reopening a closed project, its conversation resumed

**Files:**
- Modify: `fleet/internal/daemon/lead.go:59-99` (`startLead` becomes a wrapper), `:126-139` (`briefLeadSoon` takes a note)
- Create: `fleet/internal/daemon/reopen.go`
- Test: `fleet/internal/daemon/reopen_test.go`

**Interfaces:**
- Consumes:
  - Task 1: `ReopenProject`, `LeadArchiveOf`, `SetLeadArchiveReopened`.
  - Task 4: `leadCloser.Resumable`, `closeDesk`, `doneShop`, `closeNow`.
  - Task 5: `closeCheck`.
- Produces:
  - `type leadStart struct{ Resume, Note string }`. `Resume` is a Claude Code session id to resume, and it must match `^[A-Za-z0-9-]{8,64}$`. `Note` is sent after the brief.
  - `func (f *Fleet) startLeadWith(ctx context.Context, p ledger.Project, how leadStart) (string, error)`. `startLead(ctx, p)` stays as `startLeadWith(ctx, p, leadStart{})`, so its callers (`projects.go:167`, `lead_trust_test.go:107`) are unchanged.
    - With `Resume`, the command is `claude --model <m> --resume <id>`. The desk then follows the resumed session (`desk/claude.go:24-33`).
  - `func (f *Fleet) briefLeadSoon(ctx context.Context, p ledger.Project, note string)`: after the brief lands, it tells `note` (when set) under the same retries.
  - `func (f *Fleet) ReopenProject(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error)`. It runs under `projLock`, in this order:
    1. `db.ReopenProject` (state `active`, both stamps cleared).
    2. Choose: resume when the latest archive has a `Session` and the desk's `Resumable(cfg.Leads.User, sid)` holds; otherwise a fresh lead.
    3. `startLeadWith` (`leadToken` mints a new token, as the file was removed).
    4. `PutProject` with the lead, then `SetLeadArchiveReopened`, then the event `fleet.project_reopen`.

    Errors: `ErrConflict` with `project %s is not closed`, or `ErrNoTask` for an unknown id.
  - `Summary.Note`:
    - `"conversation resumed"`;
    - `"fresh lead: the conversation could not be resumed"`;
    - `"no lead: this fleetd has no desk"`.
  - The reopen note when resumed: `Project %s was reopened at %s: this is your conversation from before it closed, resumed. Your fleetctl token is new. It closes again %s after it is done unless you add work: a milestone in plan.yaml keeps it open.`
  - The reopen note for a fresh lead: `Project %s was reopened at %s. fleetd could not resume your conversation from before it closed (session %s); it is kept on fleetd's machine in %s and the operator can read it on the TUI's Archive tab. Its last line was: %q`

- [ ] **Step 1: Write the failing tests**

```go
func TestReopenResumesTheKeptConversation(t *testing.T) {
	f, d, _ := doneShop(t)
	d.session, d.resumable = sid, true
	old := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	p, _ := f.db.Project("shop")
	f.closeNow(context.Background(), *p, t1)
	t2 := t1.Add(time.Hour)
	s, err := f.ReopenProject(context.Background(), "shop", t2)
	f.Settle()
	if err != nil || s.State != "active" || s.Note != "conversation resumed" { t.Fatalf("%+v %v", s, err) }
	c := d.created[len(d.created)-1]
	if c.Name != "lead-shop" || c.Dir != "/code/shop" || c.Command != "claude --model opus --resume "+sid { t.Fatalf("%+v", c) }
	tok := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	if tok == old { t.Fatal("the token is not new") }
	if p, ok := f.LeadProject(tok); !ok || p != "shop" { t.Fatal("the new token is refused") }
	if _, ok := f.LeadProject(old); ok { t.Fatal("the old token is accepted") }
	if a, _ := f.db.LeadArchiveOf("shop"); !a.Reopened.Equal(t2) { t.Fatalf("%+v", a) }
	if told := d.toldLead(); !strings.Contains(told[len(told)-1], "this is your conversation from before it closed, resumed") { t.Fatalf("%q", told) }
}

func TestReopenStartsAFreshLeadWhenItCannotResume(t *testing.T) {
	// as above with d.resumable = false: Command "claude --model opus"; s.Note "fresh lead: the conversation could not be resumed";
	// the last told line contains the archive's Kept path and `"Done here."`.
}

// Review Focus 3.
func TestAReopenedProjectGetsAFreshGrace(t *testing.T) {
	// close at t1, reopen at t2: CloseAt and ClosedAt zero; closeCheck at t2: State active, CloseAt == t2+30m;
	// closeCheck at t2+29m: still active.
}

func TestReopenRefusesAProjectThatIsNotClosed(t *testing.T) {
	// doneShop: ReopenProject("shop") is ErrConflict containing "is not closed"; "nope": ErrNoTask.
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/daemon -run 'TestReopen|TestAReopenedProject' -count=1`
Expected: FAIL to compile with `f.ReopenProject undefined`.

- [ ] **Step 3: Implement** `leadStart`, `startLeadWith`, `briefLeadSoon(ctx, p, note)` and `reopen.go`.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2, then `go test ./internal/daemon -count=1`. Expected: `ok`. `briefLeadSoon`'s only caller is `startLead` (`lead.go:97`), so changing its signature touches no other file.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/daemon/lead.go fleet/internal/daemon/reopen.go fleet/internal/daemon/reopen_test.go
git commit -m "fleetd: reopening a closed project gives its lead a new token and resumes its kept conversation, or starts afresh with a note

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 7: API — the close, reopen and conversation routes; a thread to a closed project is 409

**Files:**
- Modify: `fleet/internal/server/projects.go`:
  - `:20-31`: a new `ProjectCloseOps` beside `ProjectOps`, which itself stays unchanged
  - `:118-141`: three routes after dispatch
  - `:170-185`: the threads route's gate
- Modify: `fleet/internal/fleetapi/projects.go`:
  - `:12`: extend the `PathProject` comment with `POST {id}/close ProjectClose, POST {id}/reopen, GET {id}/conversation: LeadConversation`
  - add `LeadArchiveClient`
- Test: `fleet/internal/server/projects_close_test.go`

**Interfaces:**
- Consumes: Task 3 `ErrProjectClosed`, `ProjectWritable`; Task 4 `LeadConversation`; Task 5 `CloseProject`, `ProjectClose`; Task 6 `ReopenProject`.
- Produces:

```go
// ProjectCloseOps is closing and reopening projects, and their leads' kept conversations (project close).
type ProjectCloseOps interface {
	CloseProject(ctx context.Context, id string, in fleetapi.ProjectClose, now time.Time) (*fleetapi.ProjectSummary, error)
	ReopenProject(ctx context.Context, id string, now time.Time) (*fleetapi.ProjectSummary, error)
	LeadConversation(id string) (*fleetapi.LeadConversation, error)
	ProjectWritable(id string) error
}
```

  - The routes, each answering 501 through `opsAs` until implemented, and each `fullOnly`:
    - `POST {id}/close`
    - `POST {id}/reopen`
    - `GET {id}/conversation`

    They are not in `leadWrites` (`server/server.go:1636`), so a lead's token gets 403.
  - Threads: when `m.To` has the form `project/task`, the route calls `ProjectWritable(project)` before `SendThread`.
  - In `fleetapi`:

```go
// LeadArchiveClient is the Archive tab's calls: fleetctl's apiClient has them, the demo Fake does not.
type LeadArchiveClient interface {
	ReopenProject(ctx context.Context, id string) (*ProjectSummary, error)
	LeadConversation(ctx context.Context, id string) (*LeadConversation, error)
}
```

- [ ] **Step 1: Write the failing tests** (use `setup`, `do`, `ado` and `leadHandler` from `server_test.go:219`, `identity_test.go:21` and `lead_scope_test.go:60`):

```go
type closeFake struct {
	*fake
	ProjectOps
	closed map[string]bool // projects ProjectWritable refuses
}
// CloseProject, ReopenProject, LeadConversation append "close shop now=true", "reopen shop", "conversation shop" to f.calls;
// ProjectWritable returns fmt.Errorf("%w: %s", daemon.ErrProjectClosed, id) for closed ones; SendThread appends "thread <to>";
// ImportPlan, DispatchPlanTask, Block, Park (ProjectOps) and RequestMerge, CancelMerge (MergeOps, with MergeList nil, nil)
// return fmt.Errorf("%w: receipts", daemon.ErrProjectClosed), as the daemon's guards do.

// The daemon is what the routes reach: without this, a drifted signature is a silent 501.
var _ ProjectCloseOps = (*daemon.Fleet)(nil)

func TestTheCloseRoutesAreTheOperatorsOnly(t *testing.T) {
	f, tok := leadHandler()
	h := Handler(closeFake{fake: f}, tok, nil)
	for _, c := range []struct{ method, path, body, token string; want int; call string }{
		{"POST", "/v1/projects/shop/close", `{"now":true}`, "full", 200, "close shop now=true"},
		{"POST", "/v1/projects/shop/close", `{}`, "full", 200, "close shop now=false"},
		{"POST", "/v1/projects/shop/reopen", ``, "full", 200, "reopen shop"},
		{"GET", "/v1/projects/shop/conversation", ``, "full", 200, "conversation shop"},
		{"POST", "/v1/projects/shop/close", `{"now":true}`, "lead-token", 403, ""},
		{"POST", "/v1/projects/shop/reopen", ``, "lead-token", 403, ""},
		{"GET", "/v1/projects/shop/conversation", ``, "lead-token", 403, ""},
	} {
		f.calls = nil
		rec := do(t, h, c.method, c.path, c.token, c.body)
		if rec.Code != c.want || (c.call == "") != (len(f.calls) == 0) || c.call != "" && f.calls[0] != c.call {
			t.Errorf("%s %s as %s: %d %v", c.method, c.path, c.token, rec.Code, f.calls)
		}
	}
}

// Each write route in the plan's route table answers 409 "project closed" for a closed project.
func TestAWriteToAClosedProjectIs409(t *testing.T) {
	f, _ := setup(t)
	h := Handler(closeFake{fake: f, closed: map[string]bool{"receipts": true}}, Tokens{Full: "full", Relay: "relay"}, nil)
	for _, c := range []struct{ name, path, body string }{
		{"import", "/v1/projects/receipts/import", ``},
		{"dispatch", "/v1/projects/receipts/dispatch", `{"task":"api"}`},
		{"block", "/v1/block", `{"from":"agent-03","on":"api","reason":"v2 table"}`},
		{"park", "/v1/park", `{"from":"agent-03","handoff":"half done"}`},
		{"merge", "/v1/merges", `{"project":"receipts","task":"T9","queue":true}`},
		{"merge cancel", "/v1/merges/cancel", `{"project":"receipts","task":"T9"}`},
	} {
		if rec := do(t, h, "POST", c.path, "full", c.body); rec.Code != 409 || !strings.Contains(rec.Body.String(), "project closed") {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	resp := ado(t, h, "POST", "/v1/threads", "agent-03", `{"to":"receipts/api","kind":"fyi","text":"v2 table"}`)
	if resp.StatusCode != 409 || slices.Contains(f.calls, "thread receipts/api") { t.Fatalf("thread to a closed project: %d %v", resp.StatusCode, f.calls) }
	if resp := ado(t, h, "POST", "/v1/threads", "agent-03", `{"to":"shop/api","kind":"fyi","text":"v2 table"}`); resp.StatusCode != 200 { t.Fatalf("thread to an open project: %d", resp.StatusCode) }
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/server -run 'TestTheCloseRoutesAreTheOperatorsOnly|TestAWriteToAClosedProjectIs409' -count=1`
Expected: FAIL; the new routes answer 404 or 405.

- [ ] **Step 3: Implement** the interface, the routes, the threads gate and the fleetapi interface. The close route decodes its body with `body(r, &in)` and takes an empty body as `{}`. If `body` refuses an empty body, read it with `io.ReadAll` and decode only when it is not empty.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2, then `go test ./internal/server -count=1` (the whole package, including any test that lists routes or scopes). Expected: `ok`. The `var _ ProjectCloseOps = (*daemon.Fleet)(nil)` line compiles only if the daemon methods from Tasks 3–6 match the interface exactly. `server` already imports `daemon` (`access.go`), so there is no cycle. Check the JSON field names in the dispatch body against `fleetapi.ProjectDispatch` and fix the body if they differ.

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/server/projects.go fleet/internal/server/projects_close_test.go fleet/internal/fleetapi/projects.go
git commit -m "fleetd: routes to close and reopen a project and read its lead's kept conversation; a thread to a closed project is 409

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 8: fleetctl — project close and reopen, close times in ls and show

**Files:**
- Modify: `fleet/cmd/fleetctl/project.go`:
  - `:18`: the usage string
  - `:62-102`: `ls` and `show` use `stateLine`
  - `:112-131`: the `close` and `reopen` cases, and the unknown-command text
- Modify: `fleet/cmd/fleetctl/tui_projects.go`: `apiClient` gets `ReopenProject` and `LeadConversation`.
- Test: `fleet/cmd/fleetctl/project_close_test.go`

**Interfaces:**
- Consumes: Task 7 routes and `LeadArchiveClient`; `fleetapi.ProjectClose`, `ProjectSummary.CloseAt`/`ClosedAt`.
- Produces:
  - The usage string, which appends ` | project close <id> [--now] | project reopen <id>`.
  - `func stateLine(p fleetapi.ProjectSummary) string`:
    - `closed ` + `clock(p.ClosedAt)` for a closed project;
    - `active, closes ` + `clock(p.CloseAt)` while the grace runs;
    - otherwise `p.State`.
  - The unknown-command error becomes `unknown project command %q (want add, ls, show, import, dispatch, close or reopen)`.
  - `func (a *apiClient) ReopenProject(ctx context.Context, id string) (*fleetapi.ProjectSummary, error)` and `func (a *apiClient) LeadConversation(ctx context.Context, id string) (*fleetapi.LeadConversation, error)`, both on `projectTimeout`.
  - Output, exactly:
    - close without `--now`: `%s closes at %s unless more work is added; --now closes it at once\n` (id, `clock(s.CloseAt)`)
    - close with `--now`: `closed %s: its lead's conversation is kept; fleetctl project reopen %s brings it back\n`
    - reopen: `reopened %s: lead %s, %s\n` (id, `dash(s.Lead)`, `s.Note`)

- [ ] **Step 1: Write the failing tests** (use `fakeFleetd`, `fleetctl` and `mustJSON` from `main_test.go:19` and `project_test.go:16`):

```go
func TestProjectCloseStartsTheGraceOrClosesNow(t *testing.T) {
	at := time.Now().Add(30 * time.Minute).Truncate(time.Minute)
	f := &fakeFleetd{reply: map[string]string{"/v1/projects/shop/close": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", CloseAt: at})}}
	out, err := fleetctl(t, f, "project", "close", "shop")
	if err != nil || out != "shop closes at "+clock(at)+" unless more work is added; --now closes it at once\n" { t.Fatalf("%q %v", out, err) }
	if f.reqs[0] != `POST /v1/projects/shop/close {}` { t.Fatal(f.reqs[0]) }
	f.reply["/v1/projects/shop/close"] = mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "closed", ClosedAt: at})
	out, err = fleetctl(t, f, "project", "close", "shop", "--now")
	if err != nil || out != "closed shop: its lead's conversation is kept; fleetctl project reopen shop brings it back\n" { t.Fatalf("%q %v", out, err) }
	if f.reqs[1] != `POST /v1/projects/shop/close {"now":true}` { t.Fatal(f.reqs[1]) }
	if _, err := fleetctl(t, f, "project", "close"); err == nil || !strings.Contains(err.Error(), "project close <id> [--now]") { t.Fatal(err) }
}

func TestProjectReopenSaysHowItsLeadCameBack(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/projects/shop/reopen": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", State: "active", Lead: "lead-shop", Note: "conversation resumed"})}}
	out, err := fleetctl(t, f, "project", "reopen", "shop")
	if err != nil || out != "reopened shop: lead lead-shop, conversation resumed\n" || !strings.HasPrefix(f.reqs[0], "POST /v1/projects/shop/reopen") { t.Fatalf("%q %v %v", out, err, f.reqs) }
}

func TestProjectLsShowsWhenProjectsClose(t *testing.T) {
	// ls reply: shop closed (ClosedAt c), web active CloseAt w, docs active: out contains "closed "+clock(c), "active, closes "+clock(w),
	// and docs's STATE cell is exactly "active".
}

func TestTheTUIClientReadsTheArchive(t *testing.T) {
	// httptest.NewServer(f) with reply for /v1/projects/shop/conversation (a LeadConversation with one turn) and /reopen;
	// a := &apiClient{c: &client{base: srv.URL, token: "tok"}}; LeadConversation and ReopenProject decode their replies;
	// f.reqs: "GET /v1/projects/shop/conversation", "POST /v1/projects/shop/reopen"; var _ fleetapi.LeadArchiveClient = a.
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./cmd/fleetctl -run 'TestProjectClose|TestProjectReopen|TestProjectLsShows|TestTheTUIClientReadsTheArchive' -count=1`
Expected: FAIL with `unknown project command "close"`, or fail to compile on `a.LeadConversation`.

- [ ] **Step 3: Implement** the cases, `stateLine`, and the two `apiClient` methods. `close` posts `fleetapi.ProjectClose{Now: now}` with `c.do("POST", ...)`; `reopen` posts `nil`.

- [ ] **Step 4: Run and see them pass**

Run: the command from Step 2, then `go test ./cmd/fleetctl -run 'Project|Tell|Threads' -count=1`. Expected: `ok`. `TestProjectShowPrintsTasksBlocksAndLoops` stays green, because the line for an active project is unchanged.

- [ ] **Step 5: Commit**

```bash
git add fleet/cmd/fleetctl/project.go fleet/cmd/fleetctl/tui_projects.go fleet/cmd/fleetctl/project_close_test.go
git commit -m "fleetctl: project close [--now] and project reopen; ls and show say when a project closes or closed

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

### Task 9: TUI — the Archive tab, close notes in the picker and header, leads of closed projects

**Files:**
- Create: `fleet/internal/tui/archive_desk.go`
- Modify: `fleet/internal/tui/project.go`:
  - `:97-103`: `newProjState` adds `&archiveTab{projBase: projBase{ps: ps}}` as the last fixed tab
  - `:148-155`: `repick` no longer toasts "one project" when that project is closed
  - `:370-395`: picker rows add `closeNote`
  - `:515-528`: header
  - a new `hasClosed` and a new `closeNote`
- Modify: `fleet/internal/tui/leads.go`:
  - `:26-34`: `leadsOf` skips closed projects
  - `:92-119`: `toLead` on a closed project toasts `<id> is closed: its lead's conversation is on the Archive tab`
- `fleet/internal/tui/desk_view.go`: no change needed. A closed project's lead is no longer in `c.Leads`, so its badge (`:332`, `:649`) goes with it.
- Test: `fleet/internal/tui/archive_desk_test.go`, plus new goldens `testdata/archive_list_120x40.golden` and `testdata/archive_conversation_120x40.golden`.

**Interfaces:**
- Consumes: Task 7 `fleetapi.LeadArchiveClient` (type-asserted from `c.Client`); Task 4/5 fleetapi types (`LeadConversation`, `ConversationTurn`, `ProjectClosed`, `CloseAt`, `ClosedAt`, `LastLine`).
- Produces:
  - `func (ps *projState) hasClosed() bool`: any `ps.list` entry with `State == fleetapi.ProjectClosed`.
  - `func closeNote(p fleetapi.ProjectSummary, now time.Time) string`:
    - `closes in ` + `Age(p.CloseAt.Sub(now))` while the grace runs;
    - `closed ` + `Since(now, p.ClosedAt)` + ` ago` for a closed project;
    - otherwise `""`.
  - The header adds `closeNote` before `updated … ago` on the right; a closed project's header also adds ` · read-only`.
  - `type archiveTab struct { projBase; list []fleetapi.ProjectSummary; sel, off int; conv *fleetapi.LeadConversation; err error; confirm string; asking bool }`. It embeds `projBase` (`project_overview.go:16`) as the other fixed tabs do, and overrides `Visible` and `Background`.
    - `Background(msg tea.Msg) bool` returns true for its own messages, or when `projBase.Background(msg)` is true.
    - While the picker is up (`ps.picking()`), it behaves like the other fixed tabs. `Update` calls `t.common(msg, c)` first and returns when that reports the key was handled. `View` returns `t.ps.waiting(c, w, h)` when that is not empty.
    - The Archive tab never changes `ps.id`. It lists every closed project, whichever project is open.
    - `Title()` is `"Archive"`.
    - `Visible(me)` is `me.Role == fleetapi.RoleAdmin && t.ps.hasClosed()`. With no closed project it stays hidden, so every existing golden and tab number is unchanged.
    - `Capturing()` is false.
  - Its own messages: `archListMsg{list []fleetapi.ProjectSummary; err error}`, `archConvMsg{id string; c *fleetapi.LeadConversation; err error}`, `archReopenMsg{id string; s *fleetapi.ProjectSummary; err error}`. They reach the tab because it is current, or through `Background`; app.go routes them that way already (`app.go:404-410`). Each is passed through `scrub` on arrival.
  - Keys:
    - In the list: `↑↓`/`k j` select, `⏎` opens the conversation, `R` asks `reopen <id>? y/n`, `y` reopens, `n` or `esc` cancels.
    - In the conversation: `↑↓`, `pgup`, `pgdn`, `g` and `G` scroll, and `esc` goes back to the list.
    - On a `projTickMsg` while shown, the tab fetches the list again (`Projects`, keeping the closed projects, newest `ClosedAt` first).
  - A client without `LeadArchiveClient` shows `this fleetctl cannot read the archive` in place of the conversation and of reopen.
  - Rows: `<id>  closed <hh:mm> (<Since> ago)  <LastLine>`.
    - `<hh:mm>` is `ClosedAt.Local().Format("15:04")`, as `project_task.go:758` formats times.
    - The TUI tests run with `time.Local = time.UTC` (`main_test.go:13`), so goldens read the same on every host.
  - The conversation:
    - The head line is `<lead> · <project> · closed <time> · read-only`.
    - Each turn shows its role (`fleetd`/`operator` for `user`, `lead` for `assistant`, `→ <tool>` for `tool`), then its `Text` wrapped with `wrapped` (`desk_view.go:798`).
    - The screen turn comes last, under `section(t, "final screen", w)`.
    - A non-empty `Error` shows as one line in the theme's `Danger` style.

- [ ] **Step 1: Write the failing tests** (use `newApp`, `snap`, `pressSettle`, `shows`, `view`, `golden`, `goProjTab` and `clock` from `app_test.go` and `project_test.go`):

```go
// archiveFake is the demo Fake with one closed project, receipts, and the archive calls.
type archiveFake struct {
	*fleetapi.Fake
	mu       sync.Mutex
	reopened []string
}
// Projects: the Fake's list plus {ID: "receipts", Repo: "receipts", Base: "main", Lead: "lead-receipts", State: "closed",
//   ClosedAt: clock().Add(-3*time.Hour), LastLine: "All milestones merged; closing."} (receipts flips to "active" once reopened).
// LeadConversation("receipts"): Turns {user "Plan m1 for receipts."}, {assistant "All milestones merged; closing.\x1b[2J\x07"},
//   {tool "Bash"}, {screen "> idle"}; Session "0b5e7c1a-1111-4222-8333-944455556666".
// ReopenProject: records the id, returns {ID: id, State: "active", Lead: "lead-"+id, Note: "conversation resumed"}.

// archiveApp is projApp (project_test.go:56) on an archiveFake: shop open in the project view, receipts closed in the list.
func archiveApp(t *testing.T, role fleetapi.Role) (*App, *archiveFake)
// body: f := &archiveFake{Fake: fleetapi.NewFake(role, clock)}; a := newApp(context.Background(), Options{Client: f,
// Version: "v0.3.0", NoAnim: true, Now: clock, Rand: func(int) int { return 0 }}); a.Init(); a.Update(tea.WindowSizeMsg{Width: 120, Height: 40});
// snap(t, a, f.Fake); a.openProject("shop"); settle(a, a.proj.start(&a.c)); fail if a.proj.detail == nil.

func TestTheArchiveTabShowsOnlyWithAClosedProject(t *testing.T) {
	a, f := testApp(t, fleetapi.RoleAdmin, 120, 40, false); snap(t, a, f); pressSettle(a, "P")
	for _, tb := range a.visible() { if tb.Title() == "Archive" { t.Fatal("an Archive tab with nothing closed") } }
	a2, _ := archiveApp(t, fleetapi.RoleAdmin)
	shows(t, a2, "Archive") // after the five fixed tabs, before the project's views
	a3, _ := archiveApp(t, fleetapi.RoleGuest)
	for _, tb := range a3.visible() { if tb.Title() == "Archive" { t.Fatal("a guest sees the Archive tab") } }
}

func TestTheArchiveListsClosedLeadsAndOpensAConversation(t *testing.T) {
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive")
	shows(t, a, "receipts", "closed", "3h ago", "All milestones merged; closing.")
	golden(t, "archive_list_120x40", view(a))
	pressSettle(a, "enter")
	shows(t, a, "lead-receipts", "read-only", "Plan m1 for receipts.", "→ Bash", "final screen", "> idle")
	golden(t, "archive_conversation_120x40", view(a))
	pressSettle(a, "esc")
	shows(t, a, "All milestones merged; closing.")
}

// Review Focus 5.
func TestAKeptConversationIsDrawnWithoutItsEscapes(t *testing.T) {
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive"); pressSettle(a, "enter")
	v := view(a)
	if strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x07") || !strings.Contains(ansi.Strip(v), "All milestones merged; closing.") { t.Fatalf("%q", v) }
}

func TestRReopensAfterAYes(t *testing.T) {
	a, f := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive")
	pressSettle(a, "R"); shows(t, a, "reopen receipts? y/n")
	pressSettle(a, "n")
	if len(f.reopened) != 0 { t.Fatal("n reopened") }
	pressSettle(a, "R", "y")
	if !slices.Equal(f.reopened, []string{"receipts"}) { t.Fatalf("%v", f.reopened) }
	shows(t, a, "reopened receipts: conversation resumed")
}

func TestCloseNotesSayWhenAProjectClosesOrClosed(t *testing.T) {
	now := clock()
	for _, c := range []struct{ p fleetapi.ProjectSummary; want string }{
		{fleetapi.ProjectSummary{State: "active", CloseAt: now.Add(12 * time.Minute)}, "closes in 12m"},
		{fleetapi.ProjectSummary{State: "closed", ClosedAt: now.Add(-3 * time.Hour)}, "closed 3h ago"},
		{fleetapi.ProjectSummary{State: "active"}, ""},
	} {
		if got := closeNote(c.p, now); got != c.want { t.Errorf("%+v: %q", c.p, got) }
	}
	// archiveApp, then press "p" (back to the project list, app.go:466): the picker shows "receipts" with "closed 3h ago";
	// move to receipts and press enter: the header shows "read-only". On the Archive tab while picking, the picker is drawn.
}

func TestAClosedProjectsLeadIsNoLongerOnTheDesk(t *testing.T) {
	if got := leadsOf([]fleetapi.ProjectSummary{{ID: "shop", Lead: "lead-shop", State: "active"}, {ID: "receipts", Lead: "lead-receipts", State: "closed"}}); len(got) != 1 || got["lead-shop"] != "shop" {
		t.Fatalf("%v", got)
	}
	// archiveApp: open receipts from the picker, press L: the toast says "receipts is closed: its lead's conversation is on the Archive tab".
}
```

- [ ] **Step 2: Run and see them fail**

Run: `cd fleet && go test ./internal/tui -run 'TestTheArchiveTab|TestTheArchiveLists|TestAKeptConversation|TestRReopens|TestCloseNotes|TestAClosedProjectsLead' -count=1`
Expected: FAIL to compile with `undefined: archiveTab` (and `closeNote`).

- [ ] **Step 3: Implement** `archive_desk.go` and the `project.go` and `leads.go` changes.

- [ ] **Step 4: Write the two new goldens, then run everything**

Run: `cd fleet && go test ./internal/tui -run 'TestTheArchiveListsClosedLeadsAndOpensAConversation' -update -count=1`. Check `git status --short fleet/internal/tui/testdata`: it should list only `?? …/archive_list_120x40.golden` and `?? …/archive_conversation_120x40.golden`. Read both and check them against the assertions.
Then: `go test ./internal/tui -count=1`. Expected: `ok`, with no existing golden modified (`git diff --stat fleet/internal/tui/testdata` is empty).

- [ ] **Step 5: Commit**

```bash
git add fleet/internal/tui/archive_desk.go fleet/internal/tui/archive_desk_test.go fleet/internal/tui/project.go fleet/internal/tui/leads.go fleet/internal/tui/testdata/archive_list_120x40.golden fleet/internal/tui/testdata/archive_conversation_120x40.golden
git commit -m "fleetctl tui: an Archive tab of closed projects' leads, each kept conversation read-only and R to reopen; the picker and header say when a project closes

Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

## Whole-branch verification

- [ ] `cd fleet && gofmt -l ./internal ./cmd` prints nothing.
- [ ] `grep -rn "kill-server" fleet/internal fleet/cmd --include=*.go | grep -v _test.go` prints nothing.
- [ ] `grep -rnE '"-L", *"fleet-desk"|New\("fleet-desk"|Socket *[:=] *"fleet-desk"' fleet/internal/desk/*_test.go fleet/internal/daemon/*_test.go` prints nothing, so no test uses the real desk socket. All three greps print nothing at base 09d8a3ea. `desk_test.go:689` has the string `fleet-desk` only inside an error message, so this pattern does not match it.
- [ ] `git diff --name-only main...HEAD` lists only files under the File ownership constraint, and none of the forbidden ones.
- [ ] `git diff main...HEAD -- fleet/go.mod fleet/go.sum` is empty.
- [ ] On the build host, through `kbuild`, run `go vet ./... && go test -race ./...` in `fleet/`. Expected: no vet output, and every package reports `ok` (or `no test files`).

## Needs from the other track

The archive itself needs nothing from the other track's files. It is a project-mode tab, and app.go already delivers a tab's own messages to it (as the current tab, or through `Background`). Three things touch the fleet-switch track's ground:

1. **fleetctl help** (`fleet/cmd/fleetctl/main.go:125-131`, in neither track's list; the fleet-switch track adds `fleets use` there). Add these two lines after `project dispatch <id> <plan-task>   start a plan task now`:

```
  project close <id> [--now]          close a done project after its grace (--now: at once); its lead's conversation is kept
  project reopen <id>                 reopen a closed project: a new lead token, its conversation resumed
```

2. **The TUI's client.** The Archive tab type-asserts `c.Client.(fleetapi.LeadArchiveClient)`. If the fleet-switch track wraps or replaces the `*apiClient` given as `tui.Options.Client` (`cmd/fleetctl/tui.go:74`), the wrapper must still satisfy `fleetapi.LeadArchiveClient`, for example by embedding `*apiClient`. No hunk is needed today.
3. **The fleet-changed reset.** The fleet-switch design says it "clears leads, project and tab state". The Archive tab's state lives in `projState`'s tabs, so rebuilding `projState` (`newProjState()`) resets it too. No hunk is needed if they rebuild it.

## Follow-ups outside both tracks' files (not in this plan)

- `POST /v1/run` with a `project` (`fleet/internal/server/server.go:580-591`, and `daemon/run.go`) can still file an operator's task under a closed project. A one-line guard after `leadProject` fixes it: `if g, err := opsAs[ProjectCloseOps](ops); err == nil && in.Project != "" { if err := g.ProjectWritable(in.Project); err != nil { return nil, err } }`.
- `docs/FLEET-DEPLOY-MAC-GCP.md:335` describes a project's life with no close. One sentence on close and reopen there would help.

## Self-review

- **Spec coverage.** Each part of the spec and where it is covered:
  - the done condition: Task 5, `projectDone`;
  - the grace, its tell, "closes in N m" and the cancel: Tasks 5 and 9;
  - `close [--now]` running the same checks: Tasks 5 and 8;
  - the `closed` state, listed with its time: Tasks 1, 5 and 8;
  - 409 on writes: Tasks 3 and 7, and the route table;
  - skipped by the plans and merges ticks: Task 3;
  - the four closing steps in order: Task 4;
  - the Archive desk (list, read-only conversation, reopen key): Task 9;
  - reopen (new token, `--resume`, fresh fallback with a note): Task 6;
  - lead skill text: Task 5.

  Non-goals: no branch, worktree or task is removed, and `fleetctl archive` and `internal/archive` are untouched (Global Constraints).

  Anti-goals:
  - planning never closes: `TestAProjectStillPlanningNeverCloses`;
  - no return after a reboot: `TestAnEndedLeadIsNotBroughtBackAfterAReboot`;
  - only `lead-<id>` ends: the same test checks `keep` survives, and `TestClosingRunsItsStepsInOrder` checks `d.ended`.
- **Steps.** Every code step names its file, signature and fixed copy. Function bodies appear only for the closing order, the transcript format and the skill text, which the spec or this plan fixes. The test helpers it relies on were checked against 09d8a3ea: `newTestDesk`/`d.tmux`/`d.boot`/`restart`/`Sync`, `projectFleet`/`toldLead`/`fakeRepo.set`/`planTask`, `setup`/`do`/`ado`/`leadHandler`, `fakeFleetd`/`fleetctl`/`mustJSON`, `testApp`/`snap`/`goProjTab`/`pressSettle`/`shows`/`golden`, and `config.Parse`/`example`. The new helpers are defined in the task that first uses them: `closedShop` and `t1` (Task 3), `closeDesk`, `doneShop`, `sid` and `readFile` (Task 4), `closeFake` (Task 7), `archiveFake` and `archiveApp` (Task 9).
- **Type consistency.** Each name is defined once and used with the same name and type later:
  - `ledger.ProjectClosed` and `fleetapi.ProjectClosed` are both `"closed"`.
  - `ErrProjectClosed` wraps `ErrConflict`.
  - `ProjectWritable(id) error` is defined in Task 3 and used by the Task 7 server.
  - `CloseProject(ctx, id, fleetapi.ProjectClose, now)`, `ReopenProject(ctx, id, now)` and `LeadConversation(id)` are daemon methods in Tasks 4–6 and appear the same in `ProjectCloseOps` (Task 7).
  - The client-side `LeadArchiveClient` has `ReopenProject(ctx, id)` and `LeadConversation(ctx, id)`, implemented in Task 8 and used in Task 9.
  - `ProjectSummary.CloseAt/ClosedAt/LastLine` and `LeadArchived = "archived"` are defined in Task 5.
  - `LeadConversation`/`ConversationTurn` and the `Turn*` roles are defined in Task 4.
  - Each of the two optional-interface seams has a compile-time check. `var _ leadCloser = (*desk.Manager)(nil)` is in Task 4. `var _ ProjectCloseOps = (*daemon.Fleet)(nil)` is in Task 7.
- **Review Focus.** Each of the five has a named test in its owning task: 1 in Tasks 3 and 4, 2 in Task 4, 3 in Task 6, 4 in Task 5, 5 in Task 9.
- **Proportion.** The plan is about 15× the spec's words. Almost all of that is test assertions (written as code), the route table and the anchors an agent new to the codebase needs. Product code appears only as signatures and fixed copy, with no function bodies. Do not take it as a transcript: write the bodies yourself.
- **Accepted trade-offs.**
  - While a closed project exists, the Archive tab takes tab number 6 and the project's views move up one, so a ninth view loses its digit key. With nothing closed, the numbers are as today.
  - The busy wait (10m) is fixed, not configurable.
  - The grace re-arms after a reopen while the project is still done; the reopen note says so.
