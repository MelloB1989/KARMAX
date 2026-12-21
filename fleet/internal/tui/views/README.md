# Custom views

A view is a tab in the project view, defined by a YAML or JSON file in a
project's views dir (`schema.json` is its schema). It names one source,
says how to lay its rows out, and refreshes every `refresh`.

## Where each source runs

| Source | Runs or reads on | Notes |
|---|---|---|
| `fleet: <kind>` | fleetd | Tasks, agents, events and fleetd's records, over the API. |
| `file: <path>` | fleetd's machine | Always read through fleetd (`GET /v1/views/file`), so a TUI on a laptop sees the file on fleetd's host. |
| `command: [...]` | **the machine running the TUI** | Run by `LocalRunner`, as the operator on that machine, never by fleetd. |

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

- Commands run on the machine running the TUI, as whoever runs it. The command
  starts in that machine's checkout of the project if the TUI has one, and in
  the current dir otherwise. That is deliberate: leads maintain views with
  shell commands, and the operator runs them.
- A view's commands are untrusted until the operator has seen them. This
  matters most for a view from a project's repo, which any agent with a branch
  merged can change. Before a new or changed command runs, the tab shows the
  command and waits:
  - `y` runs it, now and on every refresh;
  - any other key leaves it off.
- The trust is keyed by `CommandHash`: the project, the view's name and the
  command's argv after template expansion. Changing the command, its `vars`, or
  a project field it uses asks again. Allowed hashes are kept one per line in
  the TUI's trust file (`Env.Trust`).
- Output is capped at `MaxOutput`, and the command is killed at
  `source.timeout`.
