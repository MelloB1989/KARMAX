# Custom views

A view is a tab in the project view, defined by a YAML or JSON file in a
project's views dir (`schema.json` is its schema). It names one source,
says how to lay its rows out, and refreshes every `refresh`.

## Where each source runs

| Source | Runs or reads on | Notes |
|---|---|---|
| `fleet: <kind>` | fleetd | Tasks, agents, events and fleetd's records, over the API. |
| `file: <path>` | fleetd's machine | Always read through fleetd (`GET /v1/views/file`), so a TUI on a laptop sees the file on fleetd's host. |
| `command: [...]` | fleetd's machine, in the project's repo dir | Run by fleetd (`POST /v1/views/run`) once the operator approved it; the TUI only shows its output. |

### `file:` sources

- The path is relative to the project's repo dir on fleetd's host. A path
  starting `@artifacts/` is relative to the project's artifacts
  (`compute.artifacts_dir/<project>`).
- fleetd refuses an absolute path, `..`, a symlink that leads out, anything
  but a regular file, and a file over 1 MiB.
- The operator and the console may read any project's files. A guest may read
  only a project that one of its lent agents is working on. An agent may read
  none.
- The TUI always reads `file:` sources through fleetd, even on fleetd's own
  host, so a view behaves the same everywhere. Reading `Env.Dir` from the local
  disk is only for tests and tools that run without fleetd.

### `command:` sources

- fleetd runs a view's commands on its own machine, in the project's repo
  dir. The lead that maintains the views lives there, and a TUI on a laptop
  has no repo. The TUI expands the spec's templates and sends the argv
  (`views.FleetdRunner`). `LocalRunner` runs commands on the TUI's machine,
  for the demo and tests only.
- **Approval:** fleetd runs a command only once the operator has approved its
  hash: `fleetapi.ViewCommandHash`, which covers the project, the view's name,
  the argv, and the sha256 of each repo file the command runs. Those files
  are:
  - every argv element, or word of one (an `sh -c` script), that is a regular
    file inside the repo (read through `os.Root`, so no `..` and no symlinks
    out);
  - the `Makefile`, `justfile` or `package.json` when it starts `make`,
    `just`, `npm`, `pnpm` or `yarn`.

  A new or changed command, or a change to one of those files, files an
  approval of kind `view`.
  - The operator is alerted, and the approval shows in the TUI's approvals
    with the command's text.
  - Until it is decided, the tab shows "waiting for approval" and the
    command. Once denied, it shows the reason; changing the command asks
    again.
  - Only the operator decides it. fleetd refuses a decision by the
    orchestrator, an agent or a lead.
- **How it runs:**
  - The environment is scrubbed: no `FLEET_*`, tokens or secrets. It keeps
    only `PATH`, `HOME`, `USER`, `TZ` and the locale, plus safegit's
    variables, so any git the command runs is hardened.
  - The repo must pass safegit's config gate.
  - The timeout is `source.timeout`, else `views.command_timeout` (10s),
    and never more than 60s. It kills the whole process group.
  - Output is capped at 256 KiB, and the result is marked truncated past
    that.
  - Never as root: a root fleetd runs commands as `nobody`.
  - One run per `views.min_every` is shared by every viewer.
- **Who may call it:** the operator and the console run commands and may ask
  for approvals. A guest may read the output of a command the operator
  already approved, on a project one of its lent agents works on, and never
  files an approval. Agents may do neither.
- **Not done:**
  - `views/**` and the views dir are not yet among the merge pipeline's
    risky paths, because no default risky list exists yet.
  - Commands run on the host, not in safegit's git sandbox container. A
    view may legitimately need the network (`gh` and the like), so a box
    for them needs its own design. Files a hashed file reads in turn (a
    script's own includes) are not covered.
