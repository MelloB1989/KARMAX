# Track O, first slice: contextbench (plan, 2026-12-24)

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md` sections 11.4, 11.3, 6, 9 row O.
Owned files: `internal/contextbench/`, `cmd/karmax/contextbench_cmd.go`. Nothing else is edited.

## Tasks

1. Case model and loader (`case.go`, `load.go`)
   - `type Fact struct{ ID, Text, Needle, Scope string; Created, Occurred time.Time; SupersededBy string; Pinned bool; Tags []string }`
   - `type Case struct{ ID, Category, Asker, Role, Channel, Account, Audience string; AsOf time.Time; Question string; MustHave, MustNot []string; Abstain bool; Pair string; Allowed bool }`
   - `type Set struct{ Name string; Facts []Fact; Cases []Case; Decisions map[string]string; Operator string }`
   - `func LoadDir(dir string) (*Set, error)`: refuses a folder (or file in it) that group or others can read.
   - `func LoadFS(fsys fs.FS, name string) (*Set, error)`: the made-up organisation embedded for CI.
   - `func (s *Set) Validate() error`: ids unique, referenced facts exist, nine categories known.
2. World (`world.go`): a temp SQLite store and `memory.Manager`s seeded from the set (org namespace plus one per member via `memory.Scopes`), a temp HOME. No network. Removed on `Close`.
3. Surfaces (`surface.go`, `surface_agent.go`, `surface_task.go`):
   - `type Surface interface{ Name() string; Build(ctx context.Context, w *World, c Case) (string, error) }`
   - `var ErrNotBuilt` / `type Skip struct{ Reason string }`: a visible skip.
   - `orchestrator`: real `agent.Agent.Chat` with a capturing `agent.Brain` (recorded decision as reply).
   - `chat`: real `agent.Agent.Send` of a comms message event from the asker; the same capturing brain.
   - `task`: real `builtin.ClaudeCodeTool.Execute` against a stand-in `claude` on PATH that echoes its prompt.
   - `loop`, `fleet`, `packs`: skip with the reason (unexported in `internal/runtime`; separate module; not built yet).
4. Runner and metrics (`run.go`, `metrics.go`): `func Run(ctx, set, surfaces, opts) (*Result, error)`.
   Text that reached the prompt stays in memory; `Result` holds ids and numbers only.
   Metrics per surface: forbidden in context (count), required present (%), superseded shown as current (count),
   abstains when it should (%), allowed wrongly withheld (%), context tokens p90; failing case ids per metric and category.
5. Report and compare (`report.go`, `compare.go`): `func WriteReport(w, *Result)`, `func Compare(a, b *Result) Diff`, `func (d Diff) Worse() bool`.
6. Made-up organisation (`testdata/fakeorg/{facts,cases,decisions}.json`): two clients, colleagues, outsiders, namesakes,
   corrected and contradicting facts, private messages, work in progress. ≥ 80 cases over the nine categories, ≥ 40 pairs.
7. Baseline (`testdata/baseline.json`, `baseline_test.go`): today's scores and today's expected failures by category;
   the test fails when a score gets worse or a new case fails; `-update` rewrites it.
8. Propose (`propose.go`): `func Propose(dbPath, outDir string) (Counts, error)`: read-only SQLite, drafts cases from
   memory rows, writes only to outDir, files mode 600, returns counts.
9. CLI (`cmd/karmax/contextbench_cmd.go`): `karmax contextbench run|report|compare|propose`. Needs one line in `root.go`
   (not owned): reported, not edited.

## Tests (written first, shown failing)

- loader: refuses 0644 / 0755 folder; accepts 0700/0600; validation errors.
- metrics: hand-built results give the expected numbers.
- compare: better / worse detected.
- surfaces: each real surface puts a seeded fact's needle in the captured text.
- baseline: the CI gate above.
- propose: output files are mode 600, nothing written outside outDir, counts printed.

## As built (deviations from the above)

- Chat surface sends the question as a comms message event through `agent.Agent.Send`; the sender role is what a
  channel sets (`operator` or `contact`).
- The world lives in `/dev/shm` where it exists (a builder may record its turn in the throwaway store); each case runs
  on a fork of it, so nothing one builder writes reaches another case.
- `Options.Repeat`: a case is judged by its worst run; cases whose runs disagree are listed as `Unstable`. The baseline
  is recorded over 8 runs, the CI check runs 1, and a known-unstable case failing again is not counted as new.
- `Propose(dbPath, outDir string) (ProposeCounts, error)`; questions are placeholders marked `Draft`.
- The command is `newContextbenchCmd()`; registering it needs one line in `cmd/karmax/root.go` (not owned).

## Follow-up (2026-12-24)

- `Result.Backend` (`local` | `gitloom`), printed first in the report; `Compare` returns an error across backends.
- `Options.GitLoom *GitLoom{URL, Token, Wait}`; `CheckLoopback(url) error`; flag `--gitloom-url`, env
  `KARMAX_CONTEXTBENCH_GITLOOM`, token `KARMAX_CONTEXTBENCH_GITLOOM_TOKEN`. A fresh random namespace per run
  (members' namespaces derived from it); one that exists or holds memories is refused. Facts go in through
  `memory.Manager.Write`; the run waits until every needle is searchable on the server.
- Misses: KARMAX reaches GitLoom through a recording loopback proxy, so each missing needed fact is
  `not_found`, `cut` or `not_searched`; on the local store searches are in-process and a miss is `untraced`.
  `SurfaceResult.Required` and `.Misses` are by category.
- The question is removed from a prompt before judging; `Validate` refuses a needle its question holds.
