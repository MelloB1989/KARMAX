# Agent fleet — packaging

Eight standby Claude Code agents in containers on two PCs, each on its own
subscription, orchestrated by KARMAX. The design is
[docs/AGENT-FLEET.md](../../docs/AGENT-FLEET.md). This directory holds the
assets. `fleetd` and `fleetctl` are in [`fleet/`](../../fleet), a Go module of
their own that KARMAX does not link.

**Nothing here changes KARMAX unless you configure it.** The daemon's only
changes are generic harness options (`launch`, `name`, `resident`), which are
off by default, plus a fix that applies to every harness session: a turn the
session runs by itself no longer stalls it or reaches the next caller.

| file | what |
|---|---|
| `spike.sh` | Phase 0: proves the undocumented parts. Run it first |
| `Dockerfile` | the image every agent and `karmax-brain` runs (build from the repo root) |
| `agent-run` | inside each agent: keeps `claude --name agent-NN` alive in tmux |
| `home/settings.json` | fleet-managed Claude Code settings: inbound messages, status line, hooks |
| `skills/<name>/SKILL.md` | skills copied into `~/.claude/skills` by `agent-run` on every start (`fleet-memory` must equal `fleetctl skill install`'s; a test checks) |
| `library/` | general skills fleetd gives by rule, and `rules.example.yaml` (docs/AGENT-FLEET.md, Skills and checks by rule) |
| `home/status.sh`, `home/event.sh` | the status-line and hook taps fleetd reads |
| `host-bootstrap.sh` | Phase 1: `kali` and `pc2` host setup |
| `fleet.yaml.example` | the fleet; copy to `~/.karmax/fleet/fleet.yaml` |
| `fleetd.service` | systemd user unit for fleetd on Kali |

Compose files are not here: `fleetctl render` writes them from `fleet.yaml`,
one per host, so they cannot drift from it.

## Phase 0 — the spike (Kali, ~15 min)

    claude setup-token                        # once per subscription
    export CLAUDE_CODE_OAUTH_TOKEN=…           # a subscription
    export CLAUDE_CODE_OAUTH_TOKEN_2=…         # a second one, to prove cross-account messaging
    sudo apt install jq                        # the spike needs it on the host
    packaging/fleet/spike.sh                   # …and `spike.sh clean` afterwards

What its output decides:

- **S1b relay lockdown.** Must say the relay could not run Bash and still delivered.
- **S1 socket dir.** Set `sock_dir` in `fleet.yaml` to the directory of
  `messagingSocketPath` (default `/run/fleet`, which the containers export as
  `XDG_RUNTIME_DIR`). If S1 fails, fall back to one container per host.
- **S2 background turns.** If the `-p` session took a turn by itself, the
  harness fix handles it. Check that the event shape matches what
  `internal/harness/session.go` (`opensTurn`) treats as a turn.
- **S4 StopFailure.** fleetd looks for the error type under several keys. If
  S4 shows a different one, add it to `observe.Event.ErrorType`.
- **S5 EOF through `docker exec`.** `Close` already closes stdin first and
  waits 5 s before signalling a launched session.
- **S6 quota.** If the status line carries `rate_limits`, quota is proactive;
  if not, it is only reactive, through `StopFailure`.
- **Version.** Pin `CLAUDE_VERSION` in the image build to the version the spike ran.

## Phase 1 — hosts

    sudo packaging/fleet/host-bootstrap.sh kali --pc2-ip <pc2>
    # on PC2 (Debian 13 netinst, SSH server + standard utilities only):
    sudo ./host-bootstrap.sh pc2 --kali-ip <kali> --code $HOME/code --pubkey "$(cat ~/.ssh/id_ed25519.pub)"
    docker context create pc2 --docker host=ssh://fleet@<pc2>
    docker --context pc2 ps

## Phase 2 — agents

    fleetctl image build --tag karmax-fleet:2.1.294   # from the repo root
    fleetctl image ship pc2 --tag karmax-fleet:2.1.294

`image build` takes UID, GID, USER_NAME, HOME_DIR and CLAUDE_VERSION from
fleet.yaml (`uid`, `gid`, `user`, `home`, `claude_version`; uid, gid and user
default to yours) and prints the `docker build` it runs. Do not build by hand:
an image whose home is not fleet.yaml's leaves `~/.claude.json` unwritable and
every agent in Claude Code's first-run wizard. (agent-run now refuses to start
claude then, logs `agent-run.home_unwritable`, and fleetd alerts.)

    (cd fleet && go build -o ~/.local/bin/ ./cmd/fleetd ./cmd/fleetctl)
    mkdir -p ~/.karmax/fleet && chmod 700 ~/.karmax/fleet
    cp packaging/fleet/fleet.yaml.example ~/.karmax/fleet/fleet.yaml   # edit it
    # add the tokens it names to ~/.karmax/.env (see the top of the example)
    fleetctl render          # 0600 env files, compose.<host>.yaml, briefs
    fleetctl up              # docker compose up -d on every host; lists what it recreates, and why
    fleetctl up --when-idle  # …recreating each changed agent alone, only once it is not working

Check: `fleetctl attach agent-01` shows the session (detach with `Ctrl-b d`).
Two agents on one host can message each other. `docker restart agent-01`
brings it back on the same session.

## Phase 3 — KARMAX's orchestrator

The orchestrator is one KARMAX agent's harness session, named so agents can
message it. It runs one of two ways:

- **Native** (`orchestrator.native: true` in `fleet.yaml`): on the host that
  runs fleetd and KARMAX, outside Docker, under that host's own Claude login.
  Use it when no agent runs on that host — every agent then reaches it
  through the relay, and nothing about it lives in a container.
- **In `karmax-brain`**: a container sharing the agents' PID namespace on the
  same host, so agents there message it natively. It needs its own
  subscription token (`orchestrator.token_env`) and a `launch:` prefix.

In `karmax.yaml`, give the one agent that orchestrates its own harness kind.
Every other agent keeps the default `agent` kind and runs as before. Setting
`kinds` replaces the built-in defaults, so keep the kinds you use:

```yaml
agents:
  - id: nexus
    harness_kind: orchestrator   # only this agent thinks in the fleet's kind
    # …the rest of its definition, unchanged

harness:
  enabled: true
  kinds:
    orchestrator:
      model: sonnet
      idle: 45m
      max_turns: 500
      turn_timeout: 3m
      name: karmax          # how agents address it; = fleet.yaml orchestrator.name
      resident: true        # never reaped or evicted, revived if it dies
      # In karmax-brain only:
      # launch: [docker, exec, -i, -w, "{workdir}", karmax-brain]
    agent: {model: sonnet, idle: 45m, max_turns: 500, turn_timeout: 3m}
    # …every other kind you use

webhooks:
  enabled: true
  routes:
    - path: /fleet
      method: POST
      agent_id: nexus                 # the orchestrating agent
      # No bus_event: a custom kind is not routed to any agent, so every
      # fleet event would be dropped. The default, webhook.fired, reaches
      # agent_id's inbox.
      secret: ${FLEET_WEBHOOK_SECRET}
      signature_header: X-Fleet-Signature
```

KARMAX's environment needs:
- `FLEET_WEBHOOK_SECRET`, the route's secret, which is the same value as in
  fleetd's env file;
- `FLEET_NAME=karmax`, so the orchestrator's `fleetctl tell` is signed as
  `karmax` and agents report back to it rather than to "the operator".

A systemd drop-in with an `EnvironmentFile` holding just those two does it.
Give KARMAX's API a token too (`KARMAX_API_TOKEN` in `~/.karmax/.env`), and
put the same value in fleetd's env file: without one the API is open to every
agent on the LAN.

Check: an agent's `fleetctl tell karmax "…"` lands in the orchestrator's
session, which takes a turn by itself — KARMAX logs "a session ran a turn by
itself". Idle for an hour, it is still live, and a KARMAX restart revives it.

Limits:

- With `launch:`, the CLI's environment is the container's, not the daemon's,
  so `Thinking` (`MAX_THINKING_TOKENS`) does not cross the prefix, and the
  operator's browser tools are not offered (they reach `localhost` on the
  host, which the container cannot see).
- `harness.close` on a resident session closes it for good, until someone
  writes to it. Every other close, such as the turn limit or a model change,
  lets it come back.

## Phase 4 — fleetd

    install -D -m 644 packaging/fleet/fleetd.service ~/.config/systemd/user/fleetd.service
    systemctl --user daemon-reload && systemctl --user enable --now fleetd
    fleetctl ls

Make the Fleet dashboard once, with KARMAX's dashboard tool, using id `fleet`.
fleetd rewrites its `data/agents.json`, `quota.json`, `usage.json`,
`events.json` and `orchestrator.json` every tick.

    fleet/scripts/smoke.sh     # fleetd + fleetctl end to end, with a fake docker
    fleet/scripts/smoke-v2.sh  # the same for v2 (models, ask, memory, the gateway,
                               # identity, scopes): PASS/FAIL per check, exit 1 on a FAIL

## Phase 5 — the orchestrator

Set `orchestrator.karmax_agent` in `fleet.yaml`, then run `fleetctl render`.
It writes the fleet's paragraph into the orchestrator session's
`.claude/CLAUDE.md`, beside the `CLAUDE.md` the session owns. The paragraph
covers the roster and how to pick, assign, close and react.

The orchestrator reads that file when its session starts, so restart KARMAX
after a render. Set `orchestrator.report` too. A turn an agent's report
starts has no caller, so its reply reaches nobody unless the orchestrator
sends it somewhere, for example
`karmax tool call comms.send target=<number>@s.whatsapp.net content="<text>"`.

To verify, ask KARMAX on WhatsApp to fix something in a repo, and watch
`fleetctl ls` and `fleetctl events`.

## Putting the fleet to work from any Claude session

Any Claude Code session on the machine running `fleetctl` (and the orchestrator) can hand work to the
fleet and read it back by task id, without knowing which agent is free:

    fleetctl skill install        # writes ~/.claude/skills/fleet/SKILL.md (and fleet-memory, for the operator); `fleetctl guide` prints the same text
    fleetctl run --repo <repo> "<brief>"      # picks a free agent, prints the task id
    fleetctl wait --task <id>                 # blocks until the agent reports
    fleetctl result <id>                      # reports, branch commits, state
    fleetctl followup <id> "<fix this>"       # or: fleetctl cancel <id>
    fleetctl done --task <id>                 # after reviewing and merging

The skill carries the whole loop (briefs, fan-out, review rules, exit codes), so a fresh session that
sees a task it can delegate knows how.

## The fleet console (optional)

A `console:` section in `fleet.yaml` (see `fleet.yaml.example`) makes `fleetctl render`
also write the console host's config, next to the compose files:

    <render dir>/<console.host>/console/console.yaml   # the roster; live = on the console's host
    <render dir>/<console.host>/console/fleetd.token   # 0600: FLEET_CONSOLE_TOKEN's value

Copy that directory's two files to `console.dir` on the console host (default
`~/.config/fleet-console`); `client.token`, the token the panel's browser presents, is
created there by the host install, not by render. With no `console:` section nothing
is written, and the `token_env` variable is required only when the section exists.

## Agents' tools

- **GitHub.** `github.token_env` in `fleet.yaml` names a token in the env
  file (`gh auth token --user <account>`). Every agent gets it as `GH_TOKEN`:
  `gh` uses it, and so does git, through the image's credential helper
  (`git-credential-fleet`). Containers hold no SSH keys, so the image rewrites
  `git@github.com:` remotes to HTTPS. If your clones use `~/.ssh/config`
  aliases for github.com (`git@work-gh:…`), list them in `github.ssh_aliases`
  and they are rewritten too.
- **Another account for some owners.** An org the fleet's account cannot see
  gets its own token: `github.owners: {acme-org: GH_TOKEN_ACME}`. Each agent
  holds it as `GH_TOKEN_OWNER_ACME_ORG` (env file), and git and gh pick it by
  the repository's owner: git from the URL's path, gh from `-R`, a github.com
  URL or `repos/<owner>/…` path among its arguments, `GH_REPO`, or the
  checkout's remotes (the `gh` in `/usr/local/bin` is a wrapper that sets
  `GH_TOKEN` and runs `/usr/bin/gh`). Every other repository keeps
  `token_env`'s account.
- **GitHub Packages.** `github.packages_token_env` is handed to agents as
  `GITHUB_TOKEN`, which is what an `.npmrc` for GitHub Packages reads
  (`//npm.pkg.github.com/:_authToken=${GITHUB_TOKEN}`); `kbuild` passes it to
  the build host. gh prefers `GH_TOKEN`, so this does not change gh's account.
  `yarn` and `pnpm` are corepack's. `/usr/local` is root's alone: an agent's
  `npm install -g` goes to its `~/.local` (`NPM_CONFIG_PREFIX`).
- **Git identity.** `git.name` and `git.email`. Each agent commits as
  `<name> (agent-NN)`.
- **Code intelligence and linters.** The image carries pinned language servers
  and checkers: gopls, golangci-lint, staticcheck, typescript and
  typescript-language-server, pyright, ruff, shellcheck and
  yaml-language-server (versions are the `*_VERSION` ARGs in the Dockerfile).
  Claude Code's `LSP` tool reaches them through `home/plugins/fleet-tools`, a
  local marketplace with one plugin, `fleet-lsp`, whose `.lsp.json` maps file
  extensions to servers. `agent-run` installs it at every start
  (`claude plugin marketplace add`, then `plugin install`, each only when
  missing), offline because the marketplace is a local directory. Check with
  `claude -p hi --output-format stream-json --verbose`: the `init` event lists
  `fleet-lsp` under `plugins` and `LSP` under `tools`. To add a language, add a server to `.lsp.json`
  and install its binary in the Dockerfile.
- **Heavy work.** `build.docker_host` points every agent's Docker at a
  bigger machine over SSH, and `kbuild <cmd>` runs a command there in the
  fleet image, as you, in the same shared-code directory.

## The caveman engine ("Read less")

Every agent's Claude traffic goes through the caveman engine, a loopback
proxy built into `fleetctl` (`fleetctl engine serve`). It trims large tool
output (logs, listings, JSON) before the model reads it. Each trimmed block
carries a recovery handle (`ccr_…`), and Claude reads the original back with
the `mcp__caveman__caveman_retrieve` tool. Requests it cannot transform go
upstream byte for byte, and responses come back unchanged, rate-limit headers
and SSE streams included.

- **How it starts.** `agent-run` starts `fleetctl engine serve` before the
  sessions, under a restart loop with backoff, and waits up to ~10 s for its
  health. A pane gets `ANTHROPIC_BASE_URL=http://127.0.0.1:8787` only while
  the engine is healthy (checked at every pane start). Otherwise the pane
  starts without it (fail open) and `engine.down` is recorded with the
  engine's last error. `agent-run` also registers the recovery MCP server
  (`fleetctl engine mcp`) as `caveman` in `~/.claude.json`.
- **Kill switch.** Set `FLEET_ENGINE=off` in the container env, or create
  `/work/.engine-off`, then restart the agent's panes. The engine is not
  started and the MCP server is unregistered.
- **Version pin.** Caveman is the git submodule `fleet/third_party/caveman`,
  pinned to v5.1.0 (`35c0b3066f039a5e49f07faec2585270da15e37f`) and never
  edited. The fleet's code is the shim module
  `fleet/third_party/caveman-fleetengine`: its module path sits under
  caveman's `proxy/` so it may import `proxy/internal`. To update, run
  `fleet/third_party/caveman-fleetengine/update.sh <tag>`, then fix the shim
  and test (`go test ./app/fleetctl/` from `fleet/`).
- **The submodule must be checked out** wherever fleet is built:
  `git submodule update --init --depth 1 fleet/third_party/caveman`. That
  includes a fresh clone, a new worktree, CI and the tree `fleetctl image
  build` uses. Without it, building fleetctl fails with `reading
  …/third_party/caveman/go.mod: no such file or directory`, and the image
  build stops with the command above. `git archive` leaves submodules out. To
  export the tree for a deploy:

      git archive --prefix=karmax/ -o karmax.tar HEAD
      git -C fleet/third_party/caveman archive --prefix=karmax/fleet/third_party/caveman/ -o "$PWD/caveman.tar" HEAD
      tar --concatenate -f karmax.tar caveman.tar

- **Store and cap.** State lives in `/work/.caveman`, on the agent's volume
  and private to it: `ccr.db` is the recovery store and `caveman.db` the
  local request log. The recovery store is capped at 256 MiB per container
  (`CAVEMAN_CCR_MAX_BYTES`). When full it expires old objects, and while it
  refuses writes, compression passes requests through.
- **Trim level.** Caveman's default (`smart_max` under compress mode).
  Override it with `FLEET_ENGINE_TRIM` (`off`, `conservative`, `balanced`,
  `smart_max`, `aggressive`, `max`).
- **No telemetry, no other hosts.** `DO_NOT_TRACK=1`. The shim leaves out
  caveman's Cloud link, routing, usage upload, learn, cache warming, provider
  logins, framework middleware and native runtime socket. It serves only the
  Anthropic routes (`/v1/messages`, `/v1/models`, `/v1/oauth/token`, health),
  and its upstream client refuses every host but `api.anthropic.com`.
- **OAuth.** The engine forwards each agent's own `Authorization: Bearer`
  (its Claude Pro/Max login) unchanged. That works only because the engine is
  local to the agent and takes no token of its own. Never run it as a shared
  proxy. Agents do not use Remote Control: Claude Code refuses it with a
  custom base URL.
- **Looking at it.** `fleetctl engine status` reports health, version and
  the recovery store's size. `/work/.caveman/engine.log` is the engine's log
  (text, one line per event). It is moved to `engine.log.1` past 4 MiB, so
  two files at most. `engine.err` is the last run's stderr, and
  `engine.exits` has one line per exit: status, then time.
  `fleetctl engine retrieve <ccr_handle>` prints a trimmed original.

## Live check: `fleet-live-check.sh`

`fleet/scripts/fleet-live-check.sh` checks a running fleet. Run it on
fleetd's host, as the operator, after every deploy, every `fleetctl up` and
whenever something looks off. It reads fleet.yaml (`FLEET_CONFIG`), `fleetctl`
and each host's docker the way fleetd reaches it: the host's `exec`, or an
ssh-linked host's link socket. It is read-only: it changes nothing and starts
nothing.

It prints one line per check (PASS, FAIL, WARN or SKIP), then a summary, and
exits 1 on any FAIL. `--host H` checks one runner host (or one build host),
`--since 6h` widens the event window (default 2h), and `--json` prints one
JSON object.

| Check | Means |
|---|---|
| `fleetd` | `fleetctl status --json` answers; the version is from `/healthz`; each status warning is a WARN line |
| `engine <agent>` | `fleetctl engine status` in the container is up, and `/work/.caveman` is mode 0700. SKIP when turned off (`FLEET_ENGINE=off` or `/work/.engine-off`) |
| `pane <agent>/main-k` | each slot's claude has `ANTHROPIC_BASE_URL=http://127.0.0.1:8787` while the engine is up, and none while it is down or off. Only that variable is printed. A FAIL with the engine down means the pane started before it went down: restart the pane |
| `caveman <agent>` | the `caveman@fleet-tools` plugin is installed, the skill of its mode is in `/opt/fleet/plugins`, and the settings env has that mode: `CAVEMAN_DEFAULT_MODE=megacave`, or `caveman` for an agent whose `voice:` in fleet.yaml is `english`. WARN while a changed voice waits for the agent's next new session |
| `slots <agent>` | `fleetctl ls` shows as many workers as the configured slots |
| `memory <agent>` | the container's memory limit. WARN under slots × 1.25 GiB (`fleetctl render` and `up` warn of it too) |
| `plan <host>` | `fleetctl up --plan` would recreate or create nothing |
| `build host <name>` | answers `docker version`. SKIP when it is stopped with a `wake` (fleetd starts it for the next job); FAIL when it is stopped without one |
| `lead <session>` | each project lead's claude runs with `CAVEMAN_DEFAULT_MODE=off` and no `ANTHROPIC_BASE_URL`. SKIP when the desk is off or there are no leads |
| `engine.down events` | no `engine.down` in `fleetctl events` over `--since` |

Its test is `fleet/scripts/fleet-live-check-test.sh` (fake `fleetctl`,
`docker`, `claude`, `tmux` and `curl` on PATH).

## Security

- **Tokens.** Each one lives only in `~/.karmax/.env` and in its container's
  0600 env file. `render` refuses a directory others can read. Tokens are
  never in an image, a compose file, argv or `fleet.yaml`.
- **Two fleet tokens.** `FLEET_TOKEN` (full) is for you and the orchestrator.
  `FLEET_RELAY_TOKEN` (tell and status only) is for every agent, and is also
  what the OTLP receiver accepts.
- **Relay.** A relayed message is untrusted text from another host. The relay
  session gets only `SendMessage` and `ListAgents` (`--tools`), no MCP server
  (`--strict-mcp-config`), and at most 4 turns. It runs in bypass mode like
  every receiver: Claude Code holds a message from a session in another
  permission mode (`peer_message_hold`, `mode-mismatch`), and a `-p`
  receiver such as the orchestrator never reads a held one. Spike S1b checks
  that it cannot run Bash and still delivers.
- **Senders.** A relayed message names its sender (`FLEET_NAME`), and fleetd
  refuses senders that a reply can't reach. Only a full-scope token may send
  as `operator`.
- **Shared PID namespace.** Agents on one host can see and signal each other's
  processes, and read each other's environment. The plan accepts this for a
  home LAN; the anchor keeps the host's own processes out of reach.
  **That includes `karmax-brain`.** Native messaging with the orchestrator
  needs it in the same namespace, so a Kali agent can read its environment:
  the orchestrator's subscription token, the full-scope `FLEET_TOKEN` and
  `KARMAX_API_TOKEN`. The KARMAX daemon itself stays on the host, out of
  reach. If that is too much, run no agents on the orchestrator's host; all
  of them then reach it through the relay.
- **The docker group is root** on PC2. The `fleet` user is key-only.
