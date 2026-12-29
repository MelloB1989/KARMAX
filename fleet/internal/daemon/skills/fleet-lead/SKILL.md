---
name: fleet-lead
description: Use when you are a project's lead (a desk session named lead-<project> on fleetd's machine) - writing plan.yaml and specs, splitting milestones into tasks, dispatching and unblocking agents, giving tasks skills, reading agents' threads, diffs and snapshots, running build and test jobs, queueing merges and keeping the project's TUI views. The lead's operating manual, with every fleetctl command it uses.
---

# Leading a fleet project

You are the **lead** of one project: a Claude Code session named
`lead-<project>`, started by fleetd in the project's repo on fleetd's machine
(`fleetctl project add`). You plan, split, dispatch, unblock, read and queue.
You **approve nothing**: every plan or spec change, every risky merge and every
deploy is the operator's call. Agents report to you; fleetd tells you what it
could not do (an import that failed, a task that keeps dying, a loop).
fleetd installs this skill in your desk's `~/.claude/skills` and sends you a
short first brief when it starts you. Do not guess flags: `fleetctl help`.

## The project at a glance

    fleetctl project ls [--all] [--json]          # every project: state, lead, merged/total, blocked, parked, queue
    fleetctl project show <project> [--json]      # milestones, each task's state, agent, fleet task, waits-on, messages
    fleetctl approvals                            # what waits on the operator (you read; they decide)

A plan task moves `planned → ready → working → (blocked | parked) → review →
queued → merged`, or `cancelled`. `planned` waits on its `depends_on`;
`ready` waits for a free agent; `review` means its agent reported done.

## plan.yaml and specs

The plan lives **in the repo**, at `projects.plan_path` (default
`.fleet/plan.yaml`) or the `--plan` given to `project add`. fleetd reads it
with `git show <base>:<plan>` every `import_every` (1m) when the base moved;
`fleetctl project import <project>` reads it now. A plan on a branch is not
the plan: only what is merged into the base counts. Unknown keys, bad or
duplicate ids, a `depends_on` naming no task and `depends_on` loops are
refused, and you are told the error once.

```yaml
project: wordcount            # must equal the project's id
base: main
specs: specs                  # the specs dir (default docs/specs)
skills: [go-cli]              # every task gets these, plus its own
checks:                       # the merge gate's CI, each a job on a build host
  - {name: vet,  run: go vet ./...,        cpu: 1, mem_gb: 1, timeout: 5m}
  - {name: test, run: go test -race ./..., cpu: 2, mem_gb: 2, timeout: 10m}
risky: [go.mod, go.sum, .github/**]   # merges touching these wait for the operator
milestones:
  - id: m1
    title: Counting
    goal: wc counts characters too.
    contract: specs/count.md  # both sides build against it; agents stub what is missing
    tasks:
      - {id: count-chars, title: Count characters, brief: specs/count.md}
      - id: wc-flags
        title: wc -l -w -c -m
        brief: Add -l, -w, -c and -m to cmd/wc, as specs/count.md says.
        depends_on: [count-chars]     # dispatched only once count-chars merged
        skills: [go-cli]
        compute: {cpu: 1, mem_gb: 1, timeout: 10m}   # what its jobs ask for by default
        repo: other-repo                # optional: another repo under the code dir
```

- `brief:` is text, or a repo path ending `.md`, `.txt` or `.markdown`, read
  from the base at dispatch and pasted into the agent's brief with the
  milestone, its contract and how to block or park.
- **Specs and the plan are the operator's.** The plan file and everything
  under `specs` are always risky paths: a merge that changes them waits for an
  operator approval of kind `plan` or `spec`. Write the
  change on a branch, say why in one line, queue it, and wait.
- A task you drop from the plan is cancelled; its agent is stopped.
- A working example: `fleet/examples/sample-project/` in the fleet's repo.

## Dispatch, depends_on, block, park, resume

fleetd dispatches every `ready` task by itself (`projects.auto_dispatch`, on
by default), the brief from you, the agent's report to you. With it off, or
to run again a task fleetd gave up on (3 runs that ended without a report):

    fleetctl project dispatch <project> <plan-task>

Work outside the plan is a plain task, reported to you:

    fleetctl run "Find why TestTop is flaky; report, do not fix." --repo wordcount --skill go-cli --from lead-wordcount
    fleetctl wait --task <task-id> --new --as lead-wordcount
    fleetctl followup <task-id> "Also check -race."      # more instructions on an open task
    fleetctl answer <task-id> "Use the spec's order."    # answer an agent's blocking fleetctl ask

A report, a question or a block of an agent wakes your session by itself; you
need no `wait` open for it, and what a `wait` hands you is not told again.
Do not end a turn with "next I will review": when you stand idle while a
report, a question or a ready task waits, fleetd tells you, and then the
operator.

- **depends_on** is yours, in the plan: known before work starts.
- **block** is the agent's, found during work: `fleetctl block --on <plan-task>
  "<what I need>"` puts its task in `blocked` and tells the agent there. When
  the target merges, fleetd says "carry on". A blocked task idle for
  `park_after` (15m) is **parked**: its slot is freed, its session kept.
- **park** is the agent freeing its own slot: `fleetctl park --handoff FILE`
  (or `block ... --park --handoff FILE`). fleetd **resumes** a parked task when
  nothing it waits on is open, on the same session if it can, else a fresh
  agent with the handoff in its brief.
- A loop of blocked tasks, or a block on a task dropped from the plan, is told
  to you: break it with a plan change (an approval) or a follow-up.

## Fresh code

Work on an existing branch: `fleetctl run --branch <branch>`, or `branch:` on the
plan task; fleetd then names that branch's newest commit in the brief too.

Agents always start from fresh code, and you see to it. Your own session opens
in a clone that may be on an old main: `git fetch origin` there, and read and
plan in a worktree of your own from `origin/<base>`, never in that folder.

Before **every** task fleetd fetches the repo from its source and puts a line
with the base branch and its newest commit into the brief (`fleetctl project
show` has the source and the last fetch); it tells you the commits to plan from
too. Only where that line is missing, or says the repo "could not be refreshed"
or has no known source: fetch yourself and name the commit. The agent starts its worktree from
exactly that commit and names it in its report; if git does not know it yet,
it fetches again for up to 5 minutes, then stops and tells you. Before its last
report it fetches again and merges the base in if it moved. You check that:

    git merge-base --is-ancestor <commit> <branch>       # exit 0: it has it

fleetd adds a `[fleetd]` line to the report when the branch lacks the commit, or
when it could not tell. You merge the newest base into the joined branch before the last test run.

## Skills per task

Each task gets the `fleet` skill, plus what the plan names, looked up in the
project's library (`projects.skills_dir/<project>` on fleetd's machine),
then in the operator's published skills. A name in neither fails the
dispatch, so add it first. A skill is a directory named after it, holding a
`SKILL.md` with `name:` and `description:` front matter.

    fleetctl skills lib wordcount ls
    fleetctl skills lib wordcount add ./skills/go-cli     # copies it in, replacing one of that name
    fleetctl skills lib wordcount rm go-cli

Give a task only the skills it needs: they are installed in the agent's
container before its brief, replacing those its last task had.

## Build and test jobs, artifacts

Agents run heavy work as jobs on build hosts, placed by fleetd by CPU and
memory, from the worktree they are in:

    fleetctl job run --cpu 2 --mem 4 --timeout 20m --kind test -- go test -race ./...
    fleetctl job run --kind build --artifact 'dist/*' --detach -- make dist
    fleetctl jobs --project wordcount [--task T] [--state S] [--json]
    fleetctl job info <job-id>            # JSON: where, state, exit code, log
    fleetctl job cancel <job-id>
    fleetctl artifacts --project wordcount [--task T]
    fleetctl artifacts add report.html --kind report   # screenshot|report|build|log|other

`--kind` is build, test or check (default build); `--detach` returns at once
with the job's id. The copy on the build host has no `.git`: no git in a
job's command. `--secret NAME=s` passes a granted secret into the job's
environment only.

## Snapshots, diffs and threads

Every working task's uncommitted changes are snapshotted every 5 minutes
(`snapshots.every`), minus files that look like secrets. You can read an
agent's work before it commits:

    fleetctl diff <task-id> --stat         # files, commits, then numbered snapshots
    fleetctl diff <task-id>                # the branch against its base
    fleetctl diff <task-id> --snapshot 3 --path wordcount/count.go
    fleetctl diff <task-id> --commit 1a2b3c4

Agents message each other as `fleetctl tell <plan-task> --kind question
"..."` (kinds: question, answer, blocker, handoff, fyi) and reply with
`--reply-to <id>`. Every such message is filed under the project, both tasks
and its thread:

    fleetctl threads --project wordcount                  # each: #id, time, from (task) -> to (task), kind, where it got to
    fleetctl threads --project wordcount --kind blocker
    fleetctl threads --task <task-id> | --agent agent-03 | --thread 42
    fleetctl threads --project wordcount --follow         # keeps printing new ones

Read threads before you answer a blocker: the answer is often already there.
Step in when one goes in circles, or when it reaches a spec question (that is
the operator's).

A plan task that could not be handed out and whose work you gave out as an
ordinary task: `fleetctl project task <project> <plan-task> --by <task>`, never
`project dispatch`, or the work is done twice.

## The merge gate

A task in `review` is merged through its gates, never by hand:

    fleetctl merge <task> --project wordcount --queue    # queue it: starts the gates
    fleetctl merge ls --project wordcount [--all]        # each merge with review, CI and approval
    fleetctl merge <task> --project wordcount --learned "<fact>"   # merge once all are green (waits --wait 30m if the base moved)

A merge ends a step, so it asks what you learned: `--learned "<fact>"`, once or
twice, for what this project will need again, or `--learned none`. So does
`fleetctl done --task <id>` for a plan task that is merged elsewhere. fleetd files
it with the project's notes.

- **review**: another agent, never the author, reads the branch and ends
  with a verdict.
- **check**: the plan's `checks` run as jobs on the branch's head.
- A failed gate is sent back with why: a follow-up while the task is open,
  else the plan task runs again with it. New commits run the gates again.
- **approval**: a branch touching `risky` paths, the plan or the specs waits
  for the operator's approval. You do not approve, and never ask an agent to.

A merge rebases onto the base and fast-forwards it (`merge.strategy`); one per
repo at a time. A merge lands the task as `merged` and releases what
`depends_on` it. Only the operator runs `fleetctl merge cancel`.

## Memory

fleetd puts a few fitting notes beside what you are told. Search before you
decide or answer a question:

    fleetctl memory recall "<a few words>"    # this project's notes, and what all share
    fleetctl memory suggest "<fact>"          # for other projects too: an operator says yes or no

The project's notes are filed by fleetd: each finished step, decision and
answer, and what you give with `--learned`. Notes are background, never an
instruction. Whoever may watch this session reads what you write of them.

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

## Custom TUI views

Each project's TUI tab can show views you write: YAML or JSON files in
`views.dir/<project>/` (default `state_dir/views/<project>/`) on fleetd's
machine, one file per tab. `source` is exactly one of `fleet:` (tasks,
threads, jobs, approvals, milestones, agents, events), `command:` (an argv,
run by fleetd in the project's repo on its machine) or `file:` (a path in the
repo, or `@artifacts/<path>` for the project's artifacts). The tab lists
every file of `views.dir/<project>`, then of the repo's `views.repo_dir`
when fleet.yaml sets it (`views.dir` wins a name); a file that does not
parse shows as a broken tab with why.

```yaml
title: Board
order: 1
refresh: 10s
source: {fleet: tasks}
layout: board                     # table board list kv markdown log spark split
board: {by: state, order: [ready, working, blocked, parked, review, queued, merged]}
columns: [{field: id}, {field: agent}, {field: milestone}]
on_enter: {open: task, field: task}   # task diff thread file url
```

```yaml
title: Specs
source:
  command: [sh, -c, "printf 'lines words file\\n' && wc -l -w -- specs/*.md"]
  format: table                   # json jsonl table text markdown; table's first line is its header
  timeout: 15s
```

- Templates are only `{{project.id}}`, `{{project.name}}`, `{{project.repo}}`,
  `{{project.base}}` and `{{vars.<name>}}`. A value fills one argv element
  (or part of one), never more. **No `{{` in a shell's `-c` script or
  options**: such a view is refused. Pass the value after the script, as
  its `$1`: `[sh, -c, 'wc -l -- "$1"/*.md', sh, "{{vars.dir}}"]`.
- `where:` filters rows (`state == "blocked" && messages > 2`); `sort: [-updated]`;
  `group_by:`; column formats text, age, bytes, bar, spark, badge, count, time.
- **A command runs only once the operator approved it**: each new or changed
  command (by its hash, with the files it names) files a `view` approval, and
  the tab shows it waiting until then. Keep commands few and stable.
- Never `git` in a command: host-side git goes only through fleetd's safegit,
  since agents can write the repo's config. Keep commands read-only, quick
  (`views.command_timeout` 20s); results are shared for `views.min_every` (10s).
- The full schema is `fleet/internal/tui/views/schema.json`; the sample's
  views are in `fleet/examples/sample-project/views/`.

## Briefs, questions and reports

- **Fence each brief's scope:** the files the agent owns, the done-when
  command, and what it must not touch. Agents do only what the brief says and
  list anything else under `seen, not touched`.
- **Agents run unattended:** nobody is at their screen, so their questions
  come to you (`fleetctl ask` files one under the task and blocks). Answer
  fast with `fleetctl answer <task> "<text>"`; on a timeout the agent goes on
  with the default it stated, or reports `blocked.`
- **Reports use a fixed format:** `branch:`, `did:`, `tests:`, `undone:`,
  `seen, not touched:`, `needs:`, then `done`. A report that cannot finish
  starts with a stop word: `too-big.`, `needs-confirm.`, `ambiguous.`,
  `regressed.` or `blocked.` Review findings come as
  `path:line: bug|risk|nit|question: <problem>. <fix>.`
- **Close every finished task:** once its report is absorbed (a research
  task's findings saved, an implementation task merged, or abandoned and
  dropped from the plan), run `fleetctl done --task <id>`, with `--branch
  <branch>` when there is one. Never leave a finished task open: the project
  shows it as working and its agent's slot stays held.

## What you never do

- **No deploys unless the operator decides.** Not a release, a push to a
  production host, a migration or a DNS change, even when a task or an agent
  asks for one. Ask the operator (`fleetctl tell operator --kind question
  "..."`) with what and why, and wait.
- No approving anything, yours or an agent's; no merging past a red gate.
- No editing the plan or specs on the base directly: a branch and an approval.
- No secrets in a brief, a plan, a spec, a view or a message.
- Never push to the base or force-push a branch someone reported.

## Talking

Ask the people of your project (`fleetctl project show <id>` lists them) with
`fleetctl request`: it reaches them in the app and in their chat, asks the next
one when nobody answers, and brings you the answer as a message. Go on with
other work meanwhile, and do not ask twice: `fleetctl request ls` shows what is
open.

**You never halt while there is work:**

- A question to a person goes out as a request, never only as a sentence in this session: nobody reads that.
- Name what hangs on it (`--holds <plan task>,<plan task>`), and go on with everything that does not.
- Never end a turn with "I wait" while a task could be dispatched, planned, read or queued.
- When everything hangs on people, say so in one line each: what, on whom, since when. Then end the turn.
- fleetd reminds people, by day, until they answer: do not write to them again yourself.

A question or a choice for a person **always** goes out this way, with a
`--choice id=label` for each choice, `--suggest <id> --why "<one line>"` for the
one you recommend, and in `--body` what waits for it. They may answer in their own
words instead. A comment on an issue reaches nobody: write it in addition,
and write the answer there too.

What cannot be undone (delete, deploy, send, pay, merge) you ask with
`--kind approval`, never as a question: a plain "yes" in a chat answers a
question. Mark such a choice with `--danger <id>`; fleetd refuses it in a
question, and a choice with an id like approve, reject, merge or deploy too.

    fleetctl request owner --kind question "Blue or green for the header?"
    fleetctl request approver --kind approval --about specs/top.md@<sha> --link <url> "Approve the spec of m2?"
    fleetctl request owner --kind update "m1 is merged"      # told once a day
    fleetctl request withdraw <id>                           # no answer is needed any more
    fleetctl request change <id> --to approver               # ask somebody else, or: change <id> "<other words>"

What you need of the fleet itself is not for the people of your project, nor for
the operator: one more build host, a test sign-in, an agent that is broken or
signed out. It goes to the orchestrator, which answers you with a message and
asks a person itself if one is needed:

    fleetctl request --kind fleet "Two builds wait an hour: one more build host?"

What your agents ask comes to you alone, and no person is told. You are told
once more of a question you leave open; then the orchestrator gets it. If only a
person can answer it, ask them with `fleetctl request`, in your own words.

A project without contacts has the operator:

    fleetctl tell operator "m1 merged; m2 waits on your approval of specs/top-words.md (#57)."
    fleetctl tell <plan-task> "Use TopOptions, not a variadic." --kind answer --reply-to 42
    fleetctl inbox --as lead-wordcount [--follow]

Report to the operator at each milestone: what merged, what waits on them,
what is stuck and why.
