---
name: build-hosts
description: Use before running anything heavier than one small test - full suites, builds, browsers, image builds - to run it as a fleet job on a build host and quote it as proof.
---

# Heavy work runs as a job

Your container is small and shared. One test file or a lint may run in it. Everything else is a job:

    git status --porcelain        # must print nothing: commit first
    fleetctl job run --kind test --cpu 4 --mem 8 --timeout 30m -- '<the command CI runs>'

The job gets a copy of your worktree, runs on a build host, streams its log and ends with the command's exit code.

- `--kind build|test|check`; `--cpu`, `--mem` and `--disk` in GB; `--timeout 30m`
- `--artifact GLOB` (repeat it) brings files back
- `--secret NAME=<secret>` for a secret you were granted. Never write a value into the command.
- `--detach` returns at once with the id
- `fleetctl jobs --task <id>`, `fleetctl job info <id>`, `fleetctl job log <id> --follow`, `fleetctl artifacts`

## Rules

- **Commit before you run.** fleetd compares the files it ships with the commit's own, whatever `git status` says: with one changed, extra or missing file the job proves nothing.
- **Test on the newest base.** Before the last full run fetch, and merge the base in if it moved past the commit your brief names: a pass on old code proves little.
- **No git in a job's command.** The copy has no `.git`: `git status` there exits 128, and the job is failed however many tests passed.
- Files with a secret's name (`.env`, `*.pem`) are held back. A test must not have such a name: a job that ran without a test proves nothing.
- **A fleetd restart does not end a job.** `job run` says so, waits and goes on to the job's own exit code. Exit 75 means that fleetd was away and the result is not known, not that the job failed: read what it printed, look at `fleetctl jobs`, and do not start the job again before that.
- **Queued is not hung.** One waits behind others. Never start the same job twice, and never cancel one you did not start.
- Ask for what it needs. Too much waits longer; too little is killed (often exit 137: out of memory).
- One full run at the end, targeted runs while you work.
- Install dependencies from the lock file (`npm ci`, `pnpm install --frozen-lockfile`), so the job tests what was committed.
- Never point a job at production, at real customers' data, or at anything that sends real messages.

## When it fails

Read the end of the log, then the first error. Decide which it is:

- your change: fix it, commit, run again
- the base was already red: show it with a job on the base commit, and say so in the report
- the machine (no space, no network, host lost): run it once more; the second time, report it with the job's id

Never answer a failure with only a retry until it is green.

## How it is checked

The tests line of your report names the job:

    tests: `<command>` → 214 passed, 0 failed, j-20260102-101112-a1b2c3

When your brief says which command counts, run exactly that one, with nothing before or after it (`|| true`, `; echo`, a narrower path): another command is no proof.

fleetd looks the job up: it must be one of your task, have ended 0, and have run on exactly the commit you report. A commit after it, even a small one, needs a new run.
