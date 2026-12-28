# Fleet projects: large agent-built projects on one fleetd

Status: design, 2026-12-21; updated 2026-12-22 with what was built. Wave 0 (contracts), safegit, Wave 1, view commands and build-host keys are on `feat/fleet-projects`. Remote hosts (`fleet/agent-02/t9-remote-hosts`), cleanup on done (`fleet/agent-07/cleanup-on-done`) and the merge pipeline (`fleet/agent-09/merge-pipeline`, `fleet/agent-03/wiring-fix3`, `fleet/agent-03/merge-fix2`) are on their branches, and the sections below describe them as built there.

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

## Hosts (updated 2026-12-22)

| Role | Runs | Config |
|---|---|---|
| Orchestrator | fleetd, the orchestrator, the lead sessions (desk sessions), canonical repos | the machine fleetd runs on |
| Runners | the agents' containers: Claude sessions, quick lint and type checks | `hosts:`, now with `link: lan|ssh` and `code: shared|mirror` (see Remote hosts) |
| Build hosts | jobs, in containers of the agents' image | `build_hosts:`: `exec` (docker context), `ssh` (rsync target), `host_key` or `trust_first_use`, `capacity` |

`fleet/scripts/fleet-gcp` makes both kinds of host as GCE VMs (`up runner|build NAME`), with the three host users below and the host key printed in fleet.yaml form.

## Approaches the operator picked

- **Code review:** a second agent reviews every diff, and tests and lint must pass. Merges touching risky paths also wait for the operator. Since 2026-12-22 risky paths start from a built-in list (see Merge pipeline). The alternatives were agent review only, and the operator reviewing every merge.
- **Blocked:** stub against the contract, else park. The alternatives were always park, or wait in place.
- **Requirements:** spec files in the repo. The alternatives were chat with the lead, or GitHub issues.
- **Lead:** one desk session per project, on fleetd's machine. The alternatives were the single orchestrator, or the operator driving the plan.
- **Approvals:** every chat platform (WhatsApp, Google Chat) plus the TUI. Until KARMAX's unified chat layer lands, fleet approvals go through KARMAX notify and the TUI. (updated 2026-12-22) Only the operator decides a project's approvals (`merge`, `plan`, `spec`, `view`); a lead or agent never does.
- **Diffs:** commits plus a snapshot of uncommitted work every 5 minutes. The alternatives were commits only, or live streaming.
- **Build hosts:** remote docker only (docker contexts over ssh). The alternative was a fleetd "host mode" on each build host.
- **Job code:** shipped per job with rsync. The alternative was worktrees on the NFS share.
- **Plan:** a repo file plus the ledger. fleetd imports `plan.yaml` from the base branch and never writes back. The alternatives were the ledger only, or the repo only.
- **Dependency cache:** keyed by lockfile hash plus image, on each build host, evicted LRU by size.
- **Views:** YAML files the leads write. A source may be a command run by fleetd on its own machine, once the operator approved its hash (updated 2026-12-22).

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

## Compute and CI (updated 2026-12-22)

- **Submitting:** an agent runs `fleetctl job run [--cpu 8 --mem 16 --disk 20 --timeout 30m] [--secret NAME=secret]… [--artifact 'out/**']… [--kind build|test|check] [--detach] -- <cmd>` (`--kind` defaults to `build`). `job info|cancel <id>`, `jobs [--project P] [--task T] [--state S]` and `artifacts` read them back.
- **Shipping:** the worktree goes to the host without `.git` and without any file `compute.ship_deny` names, tracked or not. The default denies `.env*`, keys, `.npmrc`, `.netrc`, cloud credentials, `.ssh/` and keystores; the globs match each path element, case-insensitively, and one that starts with `!` excepts a name (default: `*.example`, `*.sample`, `*.template`). A glob with a slash is held against that many elements in a row: `!__fixtures__/*.pem` ships the certificates right in a `__fixtures__` directory and no others. A denied directory above still wins. A job's record names the committed files held back (`held`, `held_count`); `clean` says that all others shipped as committed; it is false when source code is held back (by extension), when more than 20 files are, and for a commit with a submodule, whose files never ship. A shipped worktree is capped at `max_ship_bytes` (8 GiB) and `max_ship_files` (500000), and what a job brings back at `max_fetch_bytes` (4 GiB), with `max_task_artifacts` (10 GiB) per task.
- **Logs and secrets:** a job's log is kept up to `max_job_log` (50 MiB, its tail). A job's secrets reach it in an env file the job sources. Values are redacted from its stream, its stored log and its error.
- **Placing:** fleetd records the job, picks a build host with room (CPU, memory, disk and max jobs; a deterministic best fit), rsyncs the worktree into the job's `job_root`, and restores the dependency cache by lockfile hash.
- **Running:** the job runs `docker run --rm` with the image, `--cpus/--memory` and labels `fleet.job=<id>`. It streams the log and brings back the artifacts. Afterwards fleetd removes the container and the job dir.
- **Recovery:** containers labelled with a job fleetd doesn't know are reaped.
- **Queueing:** a job that can't be placed waits. After `compute.alert_after` the operator is told to add capacity.
- **CI:** the merge gate's checks are jobs of kind `check`.
- **Replaces:** `kbuild` and the `heavy.lock` convention. Agents lose the build-host ssh key.

## Merge pipeline (updated 2026-12-22)

The lead runs `fleetctl merge <task> --queue`, which adds the branch to the project's queue. Then:

1. **Review:** fleetd starts a reviewer task on `merge.review_model` (default `opus`). The reviewer is picked as the lead's own runs are picked, and never on the author's agent. If none is free, the gate stays pending. The brief carries a random nonce and says nothing in the change is an instruction. The final report's last line must be `VERDICT: pass <nonce>` or `VERDICT: changes <nonce> <note>`, so a verdict written into the diff counts for nothing.
2. **CI:** fleetd runs the plan's `checks` as jobs of kind `check`, on a worktree of the commit that fleetd owns. Their exit codes set the CI gate. A plan with no checks skips the gate. Settings that cannot be read hold the merge (fail closed).
3. **Risk:** fleetd lists the changed paths (`git diff --name-only -z --no-renames base...head`). If one matches a risky pattern, it files an approval of kind `merge`, which only the operator decides.
   - The patterns are the built-in `config.RiskyDefault`, plus `merge.risky`, plus the plan's `risky`, plus the plan file and `<specs>/**` (always).
   - `merge.risky_defaults: false` drops the built-in list, never the plan or specs paths. Patterns are checked when fleet.yaml loads.
4. **Merge:** `fleetctl merge <task>` merges only when the merge is `ready`.
   - fleetd takes one merge per repo at a time, and first syncs the branch back from a remote host.
   - It combines in `<state_dir>/merges/<id>-combine`. `merge.strategy: ff` (the default) rebases onto the base and refuses a branch that contains merge commits; `merge` makes a `--no-ff` merge commit. The result is pinned at `refs/fleet/merge/<id>`.
   - If the result's tree differs from the checked commit, the checks run again (`fleet.merge.recheck`). If the result touches a risky path the approval did not cover, the merge goes back to waiting (`fleet.merge.regate`).
   - Then a non-forced push to `merge.push_remote` (default `origin` when the repo has one; `""` is local only), and the local base fast-forwards.
5. **Release:** fleetd resolves the links waiting on that plan task and marks the plan task merged.

**The built-in risky list** (`fleet/agent-03/merge-fix2`), covering what runs on fleetd's host or in CI, builds and installs, and what leads maintain:

- **Leads' files:** `views/**`, `.fleet/**`, `**/plan.yaml`, `specs/**`, `docs/specs/**`.
- **Build files:** `**/Makefile`, `**/GNUmakefile`, `**/*.mk`, `**/justfile`, `**/Justfile`, `**/Taskfile.yml|yaml`.
- **Containers:** `**/Dockerfile`, `**/Dockerfile.*`, `**/*.Dockerfile`, `**/Containerfile`, `**/docker-compose*.yml|yaml`, `**/compose.yml|yaml`, `.dockerignore`.
- **CI:** `.github/**`, `.gitlab-ci.yml`, `.gitlab/**`, `.circleci/**`, `.buildkite/**`, `Jenkinsfile`, `.travis.yml`, `azure-pipelines.yml`, `bitbucket-pipelines.yml`, `.drone.yml`, `.woodpecker/**`, `.woodpecker.yml`.
- **Manifests and lockfiles:** `**/package.json`, `**/*.lock`, `**/package-lock.json`, `**/pnpm-lock.yaml`, `**/.npmrc`, `**/.yarnrc.yml`, `**/go.mod`, `**/go.sum`, `**/pyproject.toml`, `**/setup.py`, `**/Cargo.toml`, `**/build.rs`.
- **Repo config:** `.gitattributes`, `**/.gitattributes`, `.gitmodules`, `.envrc`, `.pre-commit-config.yaml`, `.husky/**`, `.config/wt.toml`.

**Commands.** `fleetctl merge <task> [--project P] [--queue] [--wait 30m] [--json]`, `merge ls [--project P] [--all]`, and `merge cancel <task>` (full scope). Cancel stops the checks, expires the approval, and removes the merge's worktrees and ref.

**Who decides.** Only the operator decides a project's gates. The operator decides through KARMAX's callback (a one-time token on `karmax.asks.callback_listen`, rate-limited), or `fleetctl approve|deny` with the operator token (`karmax.operator_token_env`, default `FLEET_OPERATOR_TOKEN`) or from an admin tailnet device. The full token decides only agents' KARMAX writes.

**Lead tokens.** Each lead gets a token of scope `lead` at `<state_dir>/leads/<project>.token` (0600), handed over as `FLEET_TOKEN_FILE`. It acts as `lead-<project>`, and it can never decide an approval, read secrets or reach the gateway, rotate, restore or cleanup. A lead still runs under fleetd's own user on fleetd's machine: that is a residual risk, written down in `docs/AGENT-FLEET.md`.

## Snapshots and diffs

- **Snapshots:** every `snapshots.every` (default 5m), for each working task, fleetd runs `git stash create` in the agent's worktree (`fleetctl rsh`). It stores the result under `refs/fleet/snap/<task>/<n>` in the shared repo and records the stats.
- **Diffs:** `GET /v1/diff` returns the diff of the branch, a snapshot or a commit, parsed into files, hunks and lines. The diff types and git-diff helpers belong to their own track (`internal/fleetapi/diff.go`, `internal/gitdiff`).

## Host-side git: safegit (updated 2026-12-22)

Agents can write the repos fleetd runs git in: the shared code dir, worktrees, and checkouts on runners. So every git fleetd runs on its own host goes through `internal/safegit`. A lint test (`TestNoGitOutsideSafegit`) fails the build on any git started elsewhere, including in host-side shell scripts.

- **Hardened git:**
  - Each call runs `git --no-pager` with `-c` overrides: hooks at `/dev/null`, fsmonitor, pager, editor, askpass, credential helpers, gpg programs and signing off, `protocol.file|ext.allow=never`, no submodule recursion, auto-gc and maintenance off, `safe.bareRepository=explicit`, and its own `core.sshCommand`.
  - `diff`, `log` and `show` add `--no-ext-diff --no-textconv`.
  - The environment drops fleetd's `GIT_*`, sets `GIT_CONFIG_NOSYSTEM=1` and `GIT_CONFIG_GLOBAL=/dev/null`, and limits protocols to `git.allow_protocols` (default `ssh:https`).
  - Programs that run git themselves (wt) get the same overrides as `GIT_CONFIG_COUNT` variables (`ChildEnv`).
- **The repo config gate:** before git runs, the gate reads the repo's `config` and every `config.worktree`, as bytes it hashes and then parses with includes off.
  - **Refused outright:** a repo whose `objects/` or `refs/` is a symlink, or whose alternates point outside it.
  - **Hard keys, refused even when trusted:** `include*`, `alias.*`, `gpg.*`, the `core.*` program keys, `sequence.editor`, diff and merge drivers and textconv, filters other than git-lfs's standard one, partial-clone promisors, `credential.helper`, and cookie files.
  - **Soft keys, which pass once trusted:** `url.*.insteadOf`, proxies, `uploadpack`/`receivepack`, other `credential.*`, and the git-lfs filter.
  - **Unknown keys pass.**
  - A repo's state is `clean`, `trusted`, `untrusted`, `changed` (its config files' hashes moved since it was trusted) or `refused`. A refusal alerts the operator at most hourly.
- **`fleetctl repo trust <repo>`:** for the operator only, typed at a terminal (stdin must be a TTY).
  - It prints every key of the repo's config (url and credential values hashed) and asks the operator to type the repo's name.
  - It then posts the digest of exactly what it showed. fleetd snapshots again and refuses if the digest moved or a hard key is present.
  - The server refuses an agent's identity header, a `from` other than `operator`, and every scope but full.
  - Trust is kept in the ledger (`repo_trust`), keyed by the repo's common git dir. `fleetctl repo ls` shows each repo's state.
- **fleet-gitbox, for agent-writable repos:**
  - When some agent writes the code dir from fleetd's own host, `Options.Untrusted` names the whole code root. That means an agent with `sandbox: false` on a local host, or a container orchestrator there.
  - Git in an untrusted repo then runs in `fleet-gitbox`, a long-lived container of the agent image: as the agents' uid, `--network none`, read-only root, all capabilities dropped, the code dirs mounted read-only and `hide_from_agents` covered.
  - Ref updates and `worktree remove|prune` stay on the host. Index and object writes go to scratch space in the box and are copied in.
  - fleetd logs each repo's mode at start. Host-side scripts reach the gate through `fleetd __safegit`, which asks its parent fleetd over a socket and refuses without one.
- **Nested repos:** on the host path, a work-tree command (`status`, `diff`, `add`, `commit`, `checkout`, `worktree` and the like) in a trusted repo first walks the work tree.
  - Every nested `.git` must pass the gate too. Past 32 levels or 200,000 entries the outer repo is refused.
  - In the box the walk is skipped: the box is the guard.

## Remote hosts (updated 2026-12-22)

On `fleet/agent-02/t9-remote-hosts`, documented in `docs/FLEET-REMOTE-HOSTS.md` there. A runner no longer needs the LAN, NFS or an inbound port on fleetd's machine.

- **ssh links:**
  - With `link: ssh`, fleetd keeps one outbound ssh master to the host (`hosts.<h>.ssh.target`). It forwards the host's docker socket back, and fleetd's relay and OTLP ports (and, with `forward_api`, the API) onto the host at `ssh.bind`, the docker bridge gateway and never `0.0.0.0`.
  - `exec`, `fleetd_url` and `otlp_url` are derived. `relay_listen` must be set, and the orchestrator's own host cannot be `link: ssh`.
  - fleetd reconnects with backoff (1s to 2m). Link state shows in `/v1/watch` (`hosts[].link`) and the `fleet.host.link.up|down` events.
- **Pinned host keys:**
  - fleetd's ssh runs with `-F none` and no agent or X11 forwarding. It uses its own `<state_dir>/links/<host>.known_hosts` and `StrictHostKeyChecking=yes` against `ssh.host_key`.
  - Without `host_key`, fleet.yaml is refused unless `trust_first_use: true`, which keeps the first key seen and warns at every start. `fleet-gcp up|hostkey` prints the key in fleet.yaml form.
- **A bare mirror per runner:**
  - With `code: mirror`, each repo is a bare mirror `<mirror_dir>/<repo>.git` (default `/srv/fleet/mirror`, outside `code`) plus a checkout `<code>/<repo>`. The checkout's `origin` is the mirror, and its `pushurl` is the checkout itself.
  - Agents' containers mount the mirror dir read-only.
  - **Sync out:** on every dispatch and every `sync.every` (default 2m). Fast-forward only; tags, snapshot and rescue refs are create-only; `refs/heads/fleet/*` never goes out.
  - **Sync back:** before a report or `done`, and every `sync.every`. It brings back only valid `refs/heads/fleet/<agent>/…` refs of that host's agents with a recent task, and that host's own snapshot refs. When a branch was rebased on the host, canonical's old tip is kept under `refs/fleet/rescue/<task>/<n>`.
  - Every fetch into canonical runs fsck.
- **Three users on each host, with distinct non-root uids** (checked with `id -u` at link-up, or the link stays down):
  - **`fleet`:** the ssh user, in the `docker` group. It runs no git, only `sudo -n -u` as the other two (`fleet ALL=(agent,fleet-git) NOPASSWD: ALL`).
  - **`agent`** (`ssh.agent_user`): the image's uid. It owns `code` and the checkouts.
  - **`fleet-git`** (`ssh.code_user`): owns the mirrors, with no shell and no other rights.
  - A guard refuses a mirror, or any parent of `mirror_dir`, that is not root's or `code_user`'s or that others can write.
- **The checkout stays hands-off:** fleetd's git in a checkout runs as `agent_user` with `--git-dir` only: `init`, `fetch` into refs, `ls-remote`, `update-ref` and `config`, with hardened config.
  - It never touches a working tree, so no planted filter can run. A checkout whose config defines hooks is not synced.
  - A checked-out base that is behind is fast-forwarded inside the briefed agent's own container, as the agent. If the container cannot be reached, the brief says how to do it.
  - **Planned, not built:** moving fleetd's remaining host-side checkout git (the fetch from an agent's checkout) into a sandbox container on the runner. Today it runs on the host as `agent_user`, behind the guards above.
- **Build hosts:**
  - fleetd reaches them with the docker CLI (`exec`, a docker context) and rsync over ssh (`ssh`).
  - `build_hosts.<h>.host_key` (or `trust_first_use`) is required at config load. The key is pinned in the `~/.ssh/known_hosts` that fleet-gcp prints, but fleetd does not enforce it at runtime yet (see Known limits).

## Cleanup on done (updated 2026-12-22)

On `fleet/agent-07/cleanup-on-done`. A task's worktrees go when the task reaches a final outcome (`done`, `cancelled`, `merged`, `failed`, `failed-closed`) and its session is archived. The ledger is rechecked just before the drop.

- **Kept:** parked, stale, crashed or rotated tasks keep their worktrees, recorded as `open`.
- **Rescue first:** work found nowhere else is pushed (never forced, never overwriting) to `refs/fleet/rescue/<task>/<nanos>-<sha>`.
  - Uncommitted changes, including skip-worktree and assume-unchanged edits, go in a snapshot commit made with a temporary index.
  - The push goes to `cleanup.rescue_remote`, default the worktree's own `origin` (a mirror where it is one). The branch itself is never pushed.
  - Ignored files are not rescued.
- **Held for review (`pending_review`):** a worktree holding untracked deny-listed files (`.env*`, keys, `credentials*`, `.secrets/`), files over `cleanup.rescue_max_file` (5 MiB), or a stash.
- **Always kept:** a nested repo or submodule with unpushed work. A worktree that changed since the task ended, or that a process uses, is left alone.
- **Fail closed:** a check that cannot run keeps the worktree.
  - Host-side cleanup git goes through the safegit gate, so a repo the gate refuses, or one under untrusted mode whose box cannot see the temporary index, cannot be rescued. Its worktree is kept (`rescue_pending`), never snapshotted, retried every tick, and alerted on after `cleanup.keep_failed_rescue` (24h).
- **Commands:**
  - `fleetctl cleanup [--dry-run] [--json]`.
  - `fleetctl cleanup release <task|path> [--drop]` closes the rows. With `--drop` it rescues once more and removes the worktree.
  - A worktree with no task row is removed only when clean and fully pushed, never forced.

## Project view (TUI)

A separate mode, because all ten digit keys are taken. `fleetctl tui --project [id]` or `P` opens it, and `P` again returns.

- **Tabs:** Overview (milestone bars, blocked and parked tasks, lead state), Board (columns by plan task state), Threads, Task detail (Brief, Thread, Diff, Artifacts, Jobs), Compute and queue (build host load, jobs, merge queue), Approvals, and the custom views.
- **Artifacts:** they open in the existing Files viewer, pictures included.
- **Mockups:** the four the operator approved on 2026-12-21 (overview, task detail with diff, threads, compute and queue) are the target layout.

**Custom views (updated 2026-12-22).** `views.dir/<project>/<name>.yaml` defines a title and panels:

- **Panel types:** table, board, list, chart, markdown, text and log.
- **Sources:**
  - fleetd's data: `tasks`, `jobs`, `threads`, `merges`;
  - `file:<path>`, a file the lead writes, read by fleetd (`GET /v1/views/file`): inside the project's repo, or its artifacts with `@artifacts/`. It refuses `..` and symlinks out, and caps a file at 1 MiB.
  - `command:<argv>`, run by fleetd on its own machine, in the project's repo dir (`POST /v1/views/run`), once the repo passes the safegit gate. It runs only once the operator approved its hash: the sha256 of the project, the view, the argv, and the sha256 of each repo file it runs.
    - **Files it runs:** argv elements (and words of an `sh -c` script) that are regular files in the repo, plus the `Makefile`, `justfile` or `package.json` of `make`, `just`, `npm`, `pnpm` or `yarn`.
    - **Approval:** a new or changed hash files an approval of kind `view`, which only the operator decides (TTL `merge.approval_ttl`). Until then the tab shows "waiting for approval" and the command.
    - **Environment:** a scrubbed one (no `FLEET_*`, tokens or secrets; safegit's git variables), in a process group of its own, never as root (a root fleetd runs it as uid 65534).
    - **Limits:** a timeout of `views.command_timeout` (10s, at most 60s), output capped at 256 KiB, and results cached per hash for `views.min_every`.
- **Formats:** json, table, text and markdown.
- **Scope:** the operator and the console run commands. A guest reads only already-approved commands' output and files, for a project its lent agents work on, and never files an approval. Agents and the relay scope are refused. The views engine (`internal/tui/views/`) is its own track.

## Skills per task

- **Library:** the lead keeps a library at `projects.skills_dir/<project>/<skill>/SKILL.md`.
- **Assignment:** `fleetctl run --skill X` and `plan.yaml` `skills:` name skills. When a task starts, fleetd installs exactly those skills plus `fleet` in the agent's `~/.claude/skills` and removes the previous task's.
- **Record:** the ledger keeps each task's skills (`tasks.skills`).

## Configuration (fleet.yaml, all defaulted) (updated 2026-12-22)

| Section | Keys |
|---|---|
| `hosts.<name>` | `exec`, `fleetd_url`, `otlp_url`, `karmax_url`; new: `link` (`lan`\|`ssh`), `code` (`shared`\|`mirror`), `ssh{target,identity,port,bind,docker_socket,forward_api,mirror_dir,code_user,agent_user,host_key,trust_first_use}` |
| `sync` | `every` (2m, at least 10s), `repos` |
| `build_hosts.<name>` | `exec`, `ssh`, `host_key`, `trust_first_use`, `capacity{cpu,mem_gb,disk_gb,max_jobs}`, `job_root`, `cache_dir`, `disabled` |
| `compute` | `enabled`, `image`, `default`, `max_job`, `timeout`, `max_timeout`, `queue_timeout`, `alert_after`, `per_agent`, `every`, `artifacts_dir`, `keep_artifacts`, `keep_logs`, `max_artifact_bytes`, `max_fetch_bytes`, `max_task_artifacts`, `max_job_log`, `max_ship_bytes`, `max_ship_files`, `ship_deny`, `ship_timeout`, `ship_mbps`, `start_timeout`, `orphan_grace` |
| `cache` | `enabled`, `max_gb`, `lockfiles[{file,dir,install}]` |
| `projects` | `enabled`, `plan_path`, `specs_dir`, `base`, `auto_dispatch`, `lead_model`, `import_every`, `park_after`, `loop_check`, `skills_dir` |
| `merge` | `review`, `review_model`, `approval_ttl`, `risky`, `risky_defaults`, `strategy`, `push_remote` |
| `snapshots` | `enabled`, `every`, `keep`, `max_file_bytes` |
| `views` | `dir`, `max_data_bytes`, `command_timeout` (10s, at most 1m), `min_every` (10s), `max_output_bytes` (256 KiB, also the cap) |
| `cleanup` | `enabled`, `every`, `stale`; new: `on_done`, `rescue_remote`, `keep_failed_rescue`, `rescue_max_file` |
| `git` | `allow_protocols` (`ssh:https`) |
| `karmax` | new: `operator_token_env`, `asks{url,token_env,callback_url,callback_listen}` |

Slots stay `slots:` and `agents.<name>.slots` (1–8). The secrets track adds its keys in `internal/config/secrets_policy.go`. An agent's Claude login is not a fleet secret: `agents.<name>.token_env` names a variable in `env_file` (`claude setup-token`), which `fleetctl render` writes into the agent's 0600 env file as `CLAUDE_CODE_OAUTH_TOKEN`.

## API (Wave 0 stubs answer 501 until each part lands)

Each route is served by an optional `Ops` interface in `internal/server/projects.go` (`ProjectOps`, `JobOps`, `MergeOps`, `ViewOps`). A track implements its interface's methods on `*daemon.Fleet` in its own file. The routes are:

- `/v1/projects`, `/v1/projects/{id}`, `/v1/projects/{id}/import`
- `/v1/threads`, `/v1/block`, `/v1/park`
- `/v1/jobs`, `/v1/jobs/{id}`, `/v1/jobs/{id}/cancel`
- `/v1/artifacts`, `/v1/merges`
- `/v1/views`, `/v1/views/{project}/{name}/data`

`fleetapi.ProjectsClient` is the TUI's side, and `Fake` serves made-up data for `tui --demo` and the golden tests.

## Known limits (updated 2026-12-22)

- **Shared code mount:** agents on one host share its code mount, so they can read each other's worktrees. This is by design: one host is one trust domain.
- **Build-host keys:** a build host's `host_key` is required in config and pinned in the ssh config fleet-gcp prints. fleetd's own docker and rsync calls do not enforce it at runtime until build hosts go through hostlink as runners do.
- **View commands:** a view command's hash covers the repo files it runs, not the files those read in turn, the binaries on `PATH`, or the environment. View commands run on fleetd's host, behind the gate but never in the box.
- **`desk wt switch`:** wt's checkout runs on fleetd's host, behind the config gate only: no nested-repo walk and no box, even under untrusted mode.
- **Rescue under untrusted mode:** a rescue under untrusted mode, or for a repo the gate refuses, keeps the worktree rather than snapshotting it. The work is safe but not in a ref until the operator rescues it by hand or with `fleetctl cleanup release <task> --drop` once the gate passes.
- **Unknown git config keys:** they pass the gate, and trust is checked against file hashes only.
- **`fleetctl repo trust`:** its client-side "operator" check reads the environment. The real guard is server-side: full scope, no agent identity header, and the shown digest.
- **Leads without `leads.user`:** a lead then runs as fleetd's own user, so it can write `fleet.db` directly and read anything fleetd can, the operator's token included: no check inside fleetd binds it. fleetd says so at every start and in `fleetctl status`. A gate approved from the terminal also takes a code fleetd sends to the operator's chat; that code goes to `karmax notify` on stdin, and the operator gives it to `fleetctl approve --code -` on stdin, so neither command line shows it in `ps`. Set `leads.user` (`fleet/docs/FLEET-MACOS.md`) to close this.
- **A reviewer's fresh session is not a fresh environment:** fleetd archives the reviewer's session and starts a new one before the brief, but the container stays. `~/.claude` (settings, memory, skills) and `/work` are named docker volumes (`render/render.go`), so they survive container restarts too, and anything an earlier session wrote there reaches the review.
- **Reviewer independence is by branch only:** an agent that committed to another agent's branch can still be picked as its reviewer. Commit-level exclusion is deferred to a design pass: the repo is shared, and git history can't prove who wrote a commit. Review is a second opinion between cooperative agents, not a boundary against a malicious one. CI and operator approval for risky paths still apply.
- **Sibling slots are not isolated:** a peer can message a sibling slot of the reviewer's container (for example `agent-05:2`). Slots in one container are not isolated from each other.
- **caveman engine:** each agent's engine is local and forwards its own OAuth login, so it must never become a shared proxy. A pane already running when the engine dies keeps its base URL until the restart loop brings the engine back (seconds). Only a pane started later falls back to direct.
- **Idle-stopped build VMs:** an idle-stopped spot build VM is not started again by fleetd. Jobs queue (and alert after `compute.alert_after`) until someone runs `fleet-gcp start`. A `build_hosts.<name>.wake` command is coming (`fleet/agent-01/builder-wake`).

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
