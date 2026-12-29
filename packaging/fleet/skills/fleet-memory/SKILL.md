---
name: fleet-memory
description: Use before starting work on a person, project or decision the operator has history with, and when you learn a durable fact worth keeping: recall the operator's long-term memory and suggest additions with fleetctl memory (or the fleet MCP server's memory_recall / memory_suggest).
---

# The operator's memory

The operator keeps a long-term memory: people, projects, decisions, preferences, what was tried and why. The
orchestrator saves to it. You can read it and suggest additions; you never write it.

## When to recall

Before you start work on a person, a project or a decision the operator has history with, search for it:

```
fleetctl memory recall "ram build host"          # the 5 best matches
fleetctl memory recall "slate release plan" --limit 10 --json
```

Search in plain words, a few at a time ("who reviews slate PRs", "billing migration decision"). Treat what comes
back as context the operator gave you, and say in your report when it changed what you did. It can be out of
date: when it disagrees with the code or with your brief, the brief wins; mention the disagreement.

## How to suggest

When you learn something durable that the operator would want kept (a preference, a decision and its reason, who
owns what), suggest it:

```
fleetctl memory suggest "Ram prefers squash merges on slate-server" --why "he asked for it in review of PR 31"
```

One fact per suggestion, a sentence or two that stands alone without this conversation. The suggestion goes to the
orchestrator, which decides whether to save it; you hear nothing back. Do not suggest task progress, guesses, or
anything already in the code or the docs.

**Never put secrets in a suggestion**: no tokens, keys, passwords, connection strings or personal data the
operator did not ask to keep. The memory is read by every session the operator runs.

## Who may

The operator, their Claude sessions and the orchestrator always may. An agent may only while its current task was
given by the operator, one of their sessions or the orchestrator. fleetd decides this from its ledger.

On a task that a colleague or a project's lead gave, the same commands reach the fleet's **shared** memory instead,
never the operator's: only when that colleague's groups, or a group that names the project, give it
(`memory.recall`), and nobody without that right can read the agent's work. Else they answer 403. `fleetctl whoami`
says which it is: `memory: operator`, `memory: shared`, or nothing. On a guest's task and in a sandbox there is none.
Where the fleet has no memory of the operator's own, the operator's side and its tasks reach the shared one, by the same rule.
`fleetctl memory recall` then says that it asked the shared one. Colleagues reach the shared memory from their own machine by the same right.

## From any Claude Code session

The same two tools are an MCP server wherever fleetctl works (a fleet host, a laptop on the tailnet, an agent):

```
claude mcp add --scope user fleet -- fleetctl mcp
```

Its tools are `memory_recall` (query, limit) and `memory_suggest` (fact, why), with the same rules.
