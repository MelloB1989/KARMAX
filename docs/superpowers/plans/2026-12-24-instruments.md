# Track A: instruments that tell the truth

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md`, section 7 "Instruments first" and section 9
row A. These are bug fixes, so there is no switch. Nothing here acts on its own, and there is no migration.

## Tasks

Each task starts with a failing test.

1. **Harness errors.** `internal/harness/session.go`: a failed result reports the API status and `ev.Result`. The
   subtype is used only when it says something other than "success".
2. **Recipe runs.** `internal/tools/builtin/recipe.go`, new `internal/runtime/recipetest.go`.
   - `test` runs an installed recipe for real, waits, and returns its status, error, output and steps. A failure is a
     tool error. `timeout_seconds` bounds it; at the limit the run is cancelled and reported as timed out.
   - `run` says the recipe was started and that its result is not known.
   - Neither run dies with the turn that asked for it because of a borrowed context; a test is cancelled if its
     caller goes away.
3. **Request titles.** `internal/runtime/requests.go`: the person's words on one line, secrets masked before the cut.
   With no words, the workflow's name, never the prompt.
4. **`proposal.list`.** `internal/runtime/proposaltool.go`: read only, filtered by status and age, oldest first.
5. **`karmax status`.** Recipes are listed with the loops, broken files included. New counts for the last 24 h: failed
   runs, failed turns, dead letters, and error log lines by source file. "N loops, all healthy" is printed only when
   all of those are zero. The table and both summary lines keep their format, and the API keeps its `loops` key.
   - Log lines are counted in memory, so the count says since when it has been counting.
6. **One-shot jobs.** `scheduler.add` with `delay_minutes` arms a durable timer that publishes the same
   `scheduler.job` event, so nothing recurring is stored. Old rows that ran and are pinned to one date are logged at
   start and listed by `karmax status`. They are not changed.

## Names other tracks can call

| Name | Where |
|---|---|
| `type RecipeRun struct{Status, Output, Error string; Steps []RecipeStep; Took time.Duration}` | `internal/tools/builtin` |
| `RecipeTool.Test func(ctx context.Context, name string, timeout time.Duration) (RecipeRun, bool, error)` | `internal/tools/builtin` |
| `(*KarmaxRuntime).SystemHealthReport() (SystemHealth, error)` | `internal/runtime/health.go` |
| `(*Store).LoopFailuresSince(time.Time) ([]FailureCount, error)` | `internal/store/health_store.go` |
| `(*Store).TurnFailuresSince(time.Time) ([]FailureCount, error)` | `internal/store/health_store.go` |
| `(*Store).DeadLettersSince(time.Time) ([]FailureCount, error)` | `internal/store/health_store.go` |
| `logtally.Attach(*zap.Logger) *zap.Logger`, `logtally.Since(time.Time) ([]FileCount, time.Time)` | `internal/logtally` |
| `(*Scheduler).FinishedOneShots() []ScheduledJob` | `internal/scheduler/oneshot.go` |

## Hooks in files this track does not own

- `internal/runtime/runtime.go`: wire `Run` and `Test`, give `scheduler.add` the clock, register `proposal.list`, wire
  the health report.
- `internal/runtime/looprun.go`: `LoopHealthReport` appends the recipes.
- `internal/api/server.go`: `GET /api/loops/health` gains a `system` key.

## Tests

`go test -race` on each package while building, then `go vet ./...` and `go test -race ./...` from the root.
