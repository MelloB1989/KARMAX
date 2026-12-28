---
name: repo-map
description: Use at the start of any task in a repository you have not worked in during this session, before the first edit - finds the repo's own rules, its real build and test commands, and where the change belongs.
---

# Know the repository before you change it

The repository's own rules come first. Where this skill and the repo disagree, the repo is right.

## Do this, in this order

1. Read the rules: `CLAUDE.md`, `AGENTS.md`, `CONTRIBUTING.md`, `README.md`, at the root and in the directory you will change. A nested file adds to the one above it.
2. Read what CI runs: `.github/workflows/`, `.gitlab-ci.yml`, or what the repo has instead. **The commands CI runs are the build and test commands.** Follow a script to what it really does (`package.json` scripts, `Makefile`, `turbo.json`).
3. Read the versions: `.nvmrc`, `engines`, `packageManager`, `go.mod`, `.tool-versions`. The lock file says which package manager to use. Never use a second one.
4. Find the nearest thing that already does what you need: `git grep -n <word>`, then read one whole example with its test. Copy its shape: names, folders, error handling, test style.
5. Look at how the area moves: `git log --oneline -15 -- <dir>`.
6. Find who else depends on what you change: `git grep` for the function, route, event, table or package name, in this repo and in the others you were given.

## Write down, for yourself

- the command that builds, the one that tests one file, the one CI runs in full
- the directory the change belongs in, and the example you follow
- generated files (never edit them by hand: find their generator)
- what a change here can break elsewhere

## Rules

- Never guess a command, a path or a flag. Look it up, or run it with `--help`.
- Do not add a dependency, a tool, a folder layout or a pattern the repo does not have, unless the task says so.
- A setup step that fails is a finding: say so in the report, with the command and its error. Do not work around it silently.
- Notes in a README may be old. When it and CI disagree, CI is what runs.

## How it is checked

The test command in your report must be one that CI or the plan's `checks` run, or a narrower form of it. The reviewer compares them.
