# Fleet projects: large agent-built projects on one fleetd

Status: design, 2026-12-21. Wave 0 (contracts) is on `feat/fleet-projects`.

## Intent

The fleet today hands out single tasks. This design lets one fleetd run several large projects at once, built end to end by agents. Agents write code, test, build and produce artifacts. A lead session per project merges and decides on deploys. The operator only settles requirements and approves gates.

## Goals

- **Projects:** project → milestone → task, with the plan in the project's repo (`plan.yaml`) and specs beside it. The operator approves both as diffs.
- **Task links:** dependencies are known up front (`depends_on`, released when the dependency merges) or found mid-task (`blocked_on`). A blocked agent builds against a stub of the milestone's contract, or parks and frees its slot. fleetd resumes the same session when the blocker lands, and it detects loops.
- **Agent-to-agent threads:** every message between agents is recorded with its project, both tasks, its kind, sent/delivered/read times and what it replies to, so the orchestrator and leads can read any conversation.
- **Compute:** agents ask for compute, and fleetd places jobs on build hosts. That covers builds, tests, lint and CI checks. fleetd queues a job when no host has room, alerts the operator to add capacity, and cleans up after every job. All of this is plain code, with no LLM in the loop.
- **Merge pipeline:** fleetd holds each gate's state (agent review, CI job, risky-path approval). The lead runs `fleetctl merge`, which fleetd refuses until every gate is green. Nothing depends on GitHub Actions.
- **Project view:** a separate mode in `fleetctl tui` with overview, board, threads, task detail (diff, artifacts, jobs), compute and queue, approvals, and custom views the leads write.
- **Skills library:** each project's lead keeps a library of skills. A task or job gets the skills its lead names, plus `fleet`, which always stays. Each new task clears the previous task's skills.
- **Secrets:** exec-only, granted per project, with per-job secrets on build hosts and alerts on unusual reads. This is its own track.
- **Image:** language servers and linters in the agent image. This is its own track.
- **Configuration:** every number this work adds lives in `fleet.yaml`.

## Non-goals

- Deploys. Agents stop at tested artifacts, and the lead decides.
- New services or a third binary. Everything lives in fleetd and fleetctl.
- External sync servers (Delta or Zed), and hosted CI.

## Anti-goals

- Gates an agent enforces on itself. Agents run with permissions bypassed, so every gate is enforced in fleetd.
- Projects owning agents. One container per agent stays, with configurable slots, and any idle slot takes any task from any project.

## Hosts

| Role | Runs | Config |
|---|---|---|
| Orchestrator | fleetd, the orchestrator, the lead sessions (desk sessions) | the machine fleetd runs on |
| Runners | the agents' containers: Claude sessions, quick lint and type checks | `hosts:` (unchanged) |
| Build hosts | jobs, in containers of the agents' image | `build_hosts:` (new): `exec` (docker context), `ssh` (rsync target), `capacity` |

## Approaches the operator picked

- **Code review:** a second agent reviews every diff, and tests and lint must pass. Merges touching risky paths also wait for the operator. The alternatives were agent review only, and the operator reviewing every merge.
- **Blocked:** stub against the contract, else park. The alternatives were always park, or wait in place.
- **Requirements:** spec files in the repo. The alternatives were chat with the lead, or GitHub issues.
- **Lead:** one desk session per project, on fleetd's machine. The alternatives were the single orchestrator, or the operator driving the plan.
- **Approvals:** every chat platform (WhatsApp, Google Chat) plus the TUI. Until KARMAX's unified chat layer lands, fleet approvals go through KARMAX notify and the TUI.
- **Diffs:** commits plus a snapshot of uncommitted work every 5 minutes. The alternatives were commits only, or live streaming.
- **Build hosts:** remote docker only (docker contexts over ssh). The alternative was a fleetd "host mode" on each build host.
- **Job code:** shipped per job with rsync. The alternative was worktrees on the NFS share.
- **Plan:** a repo file plus the ledger. fleetd imports `plan.yaml` from the base branch and never writes back. The alternatives were the ledger only, or the repo only.
- **Dependency cache:** keyed by lockfile hash plus image, on each build host, evicted LRU by size.
- **Views:** YAML files the leads write. A source may be a shell command run by fleetd on its own machine.

## Plan file

`plan.yaml` sits at `.fleet/plan.yaml` (`projects.plan_path`) on the base branch:

```yaml
project: shop
base: main
specs: docs/specs
checks:                        # CI: each runs as a scheduler job on a build host
  - {name: test, run: "go test ./...", cpu: 8, mem_gb: 16}
  - {name: lint, run: "golangci-lint run"}
risky: ["migrations/**", "internal/auth/**"]
skills: [go-service]           # the default for every task, from the lead's library
milestones:
  - id: m2
    title: Cart and checkout
    contract: docs/contracts/cart.md
    tasks:
      - {id: m2-cart, title: Cart service, brief: docs/tasks/m2-cart.md, skills: [postgres]}
      - {id: m2-checkout, title: Checkout flow, depends_on: [m2-cart], compute: {cpu: 8}}
```

- fleetd re-reads the file every `projects.import_every` once it changes on the base branch.
- A task that drops out of the plan is cancelled. A live task keeps its state.
- A change to the plan or the specs needs the operator's approval (kinds `plan` and `spec`). The lead files that approval before merging the change.

## Ledger (Wave 0)

- **New tables:**
  - `projects`, `milestones`, `plan_tasks` (live state: task, session, handoff, skills), `task_links` (`depends_on` | `blocked_on`, resolved);
  - `jobs`, `artifacts`, `dep_cache`, `snapshots`;
  - `merges` (review, ci, risky, approval, state).
- **New columns:**
  - `tasks.project/milestone/item/skills`;
  - `relays.project/to_task/reply_to/thread/read_at`;
  - `approvals.kind/project/ref`.

## Agent-to-agent threads

- **Sending:** `POST /v1/threads` takes `{to, kind, text, reply_to}`, and the sender is the verified agent. Kinds are question, answer, blocker, handoff, fyi and progress. fleetd fills in the project, both tasks and the thread.
- **Reading:** the orchestrator and the leads read with `GET /v1/threads` or `fleetctl threads`.
- **Blocking:** `fleetctl block --on <task> "<need>"` records the link and messages the other agent as a `blocker`.
- **Parking:** `fleetctl park --handoff <file>` frees the slot. When every link of a parked task resolves, fleetd gives the task to any idle slot and resumes the archived session.
- **Loops:** a loop of `blocked_on` links alerts the lead.

## Compute and CI

- **Submitting:** an agent runs `fleetctl job run [--cpu 8 --mem 16 --disk 20 --timeout 30m] [--secret NAME=secret] [--artifact 'out/**'] -- <cmd>`.
- **Placing:** fleetd records the job, picks a build host with room (CPU, memory, disk and max jobs; a deterministic best fit), rsyncs the worktree into the job's `job_root`, and restores the dependency cache by lockfile hash.
- **Running:** the job runs `docker run --rm` with the image, `--cpus/--memory` and labels `fleet.job=<id>`. It streams the log and brings back the artifacts. Afterwards fleetd removes the container and the job dir.
- **Recovery:** containers labelled with a job fleetd doesn't know are reaped.
- **Queueing:** a job that can't be placed waits. After `compute.alert_after` the operator is told to add capacity.
- **CI:** the merge gate's checks are jobs of kind `check`.
- **Replaces:** `kbuild` and the `heavy.lock` convention. Agents lose the build-host ssh key.

## Merge pipeline

The lead runs `fleetctl merge <task> --queue`, which adds the branch to the project's queue. Then:

1. **Review:** fleetd starts a reviewer task (`merge.review_model`). Its verdict sets the review gate.
2. **CI:** fleetd runs the checks as jobs. Their exit codes set the CI gate.
3. **Risk:** if the branch touches a risky path, fleetd files an approval of kind `merge` with the operator.
4. **Merge:** `fleetctl merge <task>` merges only when the merge is `ready`. fleetd rebases onto the base, runs the checks again if the base moved, fast-forwards (`merge.strategy`) and pushes.
5. **Release:** fleetd resolves the links waiting on that plan task and marks the plan task merged.

## Snapshots and diffs

- **Snapshots:** every `snapshots.every` (default 5m), for each working task, fleetd runs `git stash create` in the agent's worktree (`fleetctl rsh`). It stores the result under `refs/fleet/snap/<task>/<n>` in the shared repo and records the stats.
- **Diffs:** `GET /v1/diff` returns the diff of the branch, a snapshot or a commit, parsed into files, hunks and lines. The diff types and git-diff helpers belong to their own track (`internal/fleetapi/diff.go`, `internal/gitdiff`).

## Project view (TUI)

A separate mode, because all ten digit keys are taken. `fleetctl tui --project [id]` or `P` opens it, and `P` again returns.

- **Tabs:** Overview (milestone bars, blocked and parked tasks, lead state), Board (columns by plan task state), Threads, Task detail (Brief, Thread, Diff, Artifacts, Jobs), Compute and queue (build host load, jobs, merge queue), Approvals, and the custom views.
- **Artifacts:** they open in the existing Files viewer, pictures included.
- **Mockups:** the four the operator approved on 2026-12-21 (overview, task detail with diff, threads, compute and queue) are the target layout.

**Custom views.** `views.dir/<project>/<name>.yaml` defines a title and panels:

- **Panel types:** table, board, list, chart, markdown, text and log.
- **Sources:**
  - fleetd's data: `tasks`, `jobs`, `threads`, `merges`;
  - `file:<path>`, a file the lead writes, read by fleetd (`GET /v1/views/file`): inside the project's repo, or its artifacts with `@artifacts/`. It refuses `..` and symlinks out, and caps a file at 1 MiB.
  - `command:<argv>`, run by fleetd on its own machine, in the project's repo dir (`POST /v1/views/run`). It runs only once the operator approved its hash (project, view, argv, and the sha256 of the repo files it runs: argv elements that are files, and the Makefile, justfile or package.json of make, just, npm, pnpm or yarn): a new or changed command files an approval of kind `view`, which only the operator decides. Until then the tab shows "waiting for approval" and the command. It runs with a scrubbed environment (no `FLEET_*`, tokens or secrets; safegit's git variables) and never as root. Its timeout is `views.command_timeout` (10s, at most 60s) and its output is capped at 256 KiB. Results are cached for `views.min_every`.
- **Formats:** json, table, text and markdown.
- **Scope:** the operator and the console run commands. A guest reads only already-approved commands' output and files, for a project its lent agents work on, and never files an approval. The views engine (`internal/tui/views/`) is its own track.

## Skills per task

- **Library:** the lead keeps a library at `projects.skills_dir/<project>/<skill>/SKILL.md`.
- **Assignment:** `fleetctl run --skill X` and `plan.yaml` `skills:` name skills. When a task starts, fleetd installs exactly those skills plus `fleet` in the agent's `~/.claude/skills` and removes the previous task's.
- **Record:** the ledger keeps each task's skills (`tasks.skills`).

## Configuration (fleet.yaml, all defaulted)

| Section | Keys |
|---|---|
| `build_hosts.<name>` | `exec`, `ssh`, `capacity{cpu,mem_gb,disk_gb,max_jobs}`, `job_root`, `cache_dir`, `disabled` |
| `compute` | `enabled`, `image`, `default`, `max_job`, `timeout`, `max_timeout`, `queue_timeout`, `alert_after`, `per_agent`, `every`, `artifacts_dir`, `keep_artifacts`, `keep_logs`, `max_artifact_bytes` |
| `cache` | `enabled`, `max_gb`, `lockfiles[{file,dir,install}]` |
| `projects` | `enabled`, `plan_path`, `specs_dir`, `base`, `auto_dispatch`, `lead_model`, `import_every`, `park_after`, `loop_check`, `skills_dir` |
| `merge` | `review`, `review_model`, `approval_ttl`, `risky`, `strategy` |
| `snapshots` | `enabled`, `every`, `keep`, `max_file_bytes` |
| `views` | `dir`, `max_data_bytes`, `command_timeout`, `min_every`, `max_output_bytes` |

Slots stay `slots:` and `agents.<name>.slots` (1–8). The secrets track adds its keys in `internal/config/secrets_policy.go`.

## API (Wave 0 stubs answer 501 until each part lands)

Each route is served by an optional `Ops` interface in `internal/server/projects.go` (`ProjectOps`, `JobOps`, `MergeOps`, `ViewOps`). A track implements its interface's methods on `*daemon.Fleet` in its own file. The routes are:

- `/v1/projects`, `/v1/projects/{id}`, `/v1/projects/{id}/import`
- `/v1/threads`, `/v1/block`, `/v1/park`
- `/v1/jobs`, `/v1/jobs/{id}`, `/v1/jobs/{id}/cancel`
- `/v1/artifacts`, `/v1/merges`
- `/v1/views`, `/v1/views/{project}/{name}/data`

`fleetapi.ProjectsClient` is the TUI's side, and `Fake` serves made-up data for `tui --demo` and the golden tests.

## Waves

- **Wave 0, contracts:** the ledger, config, fleetapi types and client, route stubs, daemon tick hooks (`daemon/big.go` calling one stub per part) and fake data.
- **Wave 1, in parallel:**
  - projects core and threads;
  - scheduler core (`internal/sched`) and its fleetd wiring;
  - snapshots and diff routes, with `internal/gitdiff` and the diff renderer;
  - skills per task;
  - secrets;
  - image language servers and linters;
  - KARMAX unified chat layer, its own track in KARMAX.
- **Wave 2:**
  - merge pipeline;
  - project view UI;
  - custom views engine;
  - artifacts in the viewer;
  - fleet-agent skill and brief updates (block, park, threads, jobs, exec-only secrets).
- **Wave 3:** integrate, then deploy fleetd, fleetctl and the image with `up --when-idle` after backing up `fleet.db`.
