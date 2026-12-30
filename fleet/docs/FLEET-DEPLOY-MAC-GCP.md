# Deploy: fleetd on a Mac, runners and a spot builder on GCP

This runbook sets up the target topology end to end.

- **The Mac:** an Intel Mac runs fleetd under launchd. It holds the canonical repos, the ledger and the project leads.
- **Runners:** thin GCE VMs that run the agents' containers.
- **The builder:** a spot GCE VM that runs jobs and stops itself when idle.
- **Links:** fleetd reaches every VM over its own ssh link. Each runner gets a bare mirror of each repo (`link: ssh`, `code: mirror`). Nothing listens on the Mac.

```
 Mac (launchd: fleetd)                    GCP, network fleet-net, tcp:22 from the Mac only
 ├─ ~/code/<repo>  canonical  ── ssh ──►  runner-1  agents' containers, /srv/fleet/mirror/<repo>.git
 ├─ ~/.karmax/fleet  ledger, config  ─►   build-1   job containers (spot, idle-stop)
 └─ desk: lead-<project> sessions
```

Read alongside: `docs/FLEET-MACOS.md` (installer and launchd), `fleet/scripts/fleet-gcp.md` (the VMs), `docs/FLEET-REMOTE-HOSTS.md` (links and mirrors) and `docs/superpowers/specs/2026-12-21-fleet-projects-design.md` (projects, jobs, merges).

> **Where each part lives (2026-12-22).** Some of this runbook needs branches not yet on `feat/fleet-projects` (which already has safegit, view commands and build hosts' `host_key`). Build fleetd from a tree that has all of them:
> - `link: ssh`/`code: mirror`: `fleet/agent-02/t9-remote-hosts`;
> - `fleetctl merge`, `job run` and the operator token: `fleet/agent-03/wiring-fix3` and `fleet/agent-03/merge-fix2`;
> - the sample project: `fleet/agent-13/lead-skill`.
>
> The "Unverified" list at the end names every step not checked against code.

Placeholders used throughout: the operator's Mac user `op` (home `/Users/op`), GCP project `my-gcp-project`, the Mac's public egress `192.0.2.7`, VM addresses `192.0.2.40` (runner) and `192.0.2.41` (builder).

## 0. Before you start

On the Mac:

- **Tools:** the Xcode command line tools (`xcode-select --install`), which bring git and are needed to build tmux. rsync and ssh ship with macOS. Everything fleetd runs on its own machine takes macOS's tools (bsdtar, BSD rm, touch and date, rsync 2.6.9) as well as GNU's; the job tree is packed in Go, not with tar. If a ship still fails on an rsync option (macOS 15's `openrsync`), `brew install rsync` and put Homebrew's `bin` first on the launchd agent's `PATH`.
- **gcloud:** the Google Cloud SDK, logged in, with the Compute API on:

      gcloud auth login
      gcloud config set project my-gcp-project
      gcloud services enable compute.googleapis.com

- **fleetd's ssh key:** unencrypted, so launchd can use it without a prompt:

      ssh-keygen -t ed25519 -N '' -C fleetd -f ~/.ssh/fleetd_ed25519

- **The repos:** a KARMAX checkout at `~/code/KARMAX` (it has `fleet/scripts/` and `packaging/fleet/Dockerfile`).

On a machine with Go 1.26 (the Mac needs none), build a flat dist from the tree above, as `docs/FLEET-MACOS.md` says:

    cd fleet && rm -rf dist && mkdir -p dist/macos
    GOOS=darwin GOARCH=amd64 go build -trimpath -o dist/ ./cmd/fleetd ./cmd/fleetctl
    cp scripts/install-macos dist/ && cp packaging/macos/dev.fleet.fleetd.plist dist/macos/
    cp ../packaging/fleet/fleet.yaml.example dist/
    rsync -a dist/ op@mac.example.com:fleet-dist/

## 1. Install fleetd with `install-macos`

fleet-gcp (step 2) reads `uid`, `gid`, `code` and `home` from fleet.yaml, so start with a minimal one. A native orchestrator and no hosts pass `fleetd -check` with a warning.

    mkdir -p ~/.karmax/fleet && chmod 700 ~/.karmax/fleet
    cat > ~/.karmax/fleet/fleet.yaml <<'EOF'
    home: /Users/op
    code: /Users/op/code
    uid: 1000            # not the Mac's 501/20: fleet-gcp's VMs need uid and gid of at least 1000
    gid: 1000
    image: karmax-fleet:2.1.352
    listen: 127.0.0.1:7878
    relay_listen: 127.0.0.1:7879
    otlp_listen: 127.0.0.1:4318
    orchestrator: {native: true}
    EOF

Then the env file with fleetd's own tokens (values never go in fleet.yaml). The operator token is the exception: fleetd keeps only its sha256, as `FLEET_OPERATOR_TOKEN_SHA256`, and the token itself goes in `~/.karmax/fleet/operator.token` (0600), where only your `fleetctl` reads it:

    umask 077; mkdir -p ~/.karmax/fleet
    { echo "FLEET_TOKEN=$(openssl rand -hex 32)"
      echo "FLEET_RELAY_TOKEN=$(openssl rand -hex 32)"; } >> ~/.karmax/.env
    openssl rand -hex 32 > ~/.karmax/fleet/operator.token
    echo "FLEET_OPERATOR_TOKEN_SHA256=$(tr -d '\n' < ~/.karmax/fleet/operator.token | shasum -a 256 | cut -d' ' -f1)" >> ~/.karmax/.env

Never put the raw `FLEET_OPERATOR_TOKEN` in the env file. fleetd no longer reads it there and warns at start until you remove it.

Install:

    ~/fleet-dist/install-macos                  # add --rebuild-tmux to build tmux again even when 3.8a is there

- **What it installs:** `fleetd`, `fleetctl`, the docker CLI, tmux and `claude` into `~/.local/bin`, and the launchd agent `dev.fleet.fleetd` at `~/Library/LaunchAgents/dev.fleet.fleetd.plist`.
- **How it finishes:** it runs `fleetd -check` in launchd's environment, loads the agent, and ends with `fleetctl whoami`.
- **Flags:** `--no-docker`, `--no-tmux` and `--no-claude` skip those parts. `--fleetd`/`--fleetctl`/`--plist <path>` install from elsewhere.
- **`--rebuild-tmux`:** use it when the installed tmux is broken or was built against an older macOS or toolchain.

Add `~/.local/bin` to `PATH`. On a headless Mac, turn on automatic login for `op`: a LaunchAgent runs only while its user is logged in.

The project leads run plain `claude` on the Mac under the Mac user's own login. Log in once, interactively:

    ~/.local/bin/claude        # then /login, with the operator's own subscription

## 2. `fleet-gcp up`: the runner and the builder

From the KARMAX checkout on the Mac. `--ssh-from` is the Mac's egress; it is required the first time, when the firewall rule is made.

    cd ~/code/KARMAX
    curl -4 ifconfig.me                         # the Mac's egress, e.g. 192.0.2.7

    fleet/scripts/fleet-gcp up runner runner-1 --project my-gcp-project --zone asia-south1-a \
        --type c2d-standard-8 --disk 200 \
        --ssh-key ~/.ssh/fleetd_ed25519.pub --ssh-from 192.0.2.7/32

    fleet/scripts/fleet-gcp up build build-1 --project my-gcp-project --zone asia-south1-a \
        --type c2d-standard-16 --disk 500 --spot --idle-stop 30m \
        --ssh-key ~/.ssh/fleetd_ed25519.pub

Each VM is Debian 12 with Docker Engine 28.x. It has three users, `fleet` (ssh, docker group), `agent` (uid 1000, owns `code` and `home`) and `fleet-git` (owns `/srv/fleet/mirror`, mode 0750 with the agents' group), a reserved static IP (`fleet-ip-<name>`) and no GCP credentials.

- **Defaults:** `--zone asia-south1-a`, `--type c2d-standard-8`, `--disk 200`, `--ssh-user fleet --agent-user agent --code-user fleet-git --mirror-dir /srv/fleet/mirror`.
- **Dry runs:** every command takes `--dry-run`.
- **The builder:** `--spot` makes it SPOT with termination action STOP. `--idle-stop 30m` powers it off after 30 minutes with no container, build or ssh session.
- **Spot stockouts:** a build host keeps a list of machine types (default `c2d-standard-8`, `n2d-standard-8`, `n2-standard-8`, `e2-standard-8`, `t2d-standard-8`, in labels). `fleet-gcp start NAME` tries the preferred one, then the others, and prints where it landed; `--ondemand-fallback` is the opt-in last resort. See `fleet/scripts/fleet-gcp.md`.

`up` ends with `fleet-gcp: <name> is ready. Its host key, for fleet.yaml:` and a `host_key: "ssh-ed25519 AAAA…"` line. `fleet-gcp ls` lists the VMs with their addresses.

## 3. Paste the host keys

**The runner** goes over fleetd's own ssh link and needs no `~/.ssh/config`. Print its stanza:

    fleet/scripts/fleet-gcp ssh-config runner-1 --identity ~/.ssh/fleetd_ed25519

Copy its `host_key:` into `hosts.runner-1.ssh.host_key` (step 4). fleetd pins it in `~/.karmax/fleet/links/runner-1.known_hosts` with `StrictHostKeyChecking=yes`.

**The builder** goes over the docker CLI and rsync, so its key goes into ssh's own files:

    fleet/scripts/fleet-gcp ssh-config build-1 --identity ~/.ssh/fleetd_ed25519

1. Paste the `Host build-1` block into `~/.ssh/config`, and the `192.0.2.41 ssh-ed25519 AAAA…` line into `~/.ssh/known_hosts`.
2. Run the context command it prints, then check the connection:

       docker context create build-1 --docker host=ssh://fleet@build-1
       docker --context build-1 ps

3. Copy its `host_key:` into `build_hosts.build-1.host_key` (step 4). fleet.yaml refuses a build host with neither `host_key` nor `trust_first_use: true`.

`fleet-gcp hostkey <name>` prints a key again.

## 4. Write fleet.yaml

Replace the minimal file with the full one. Placeholders only: put in your own addresses, keys and names.

```yaml
# ~/.karmax/fleet/fleet.yaml: fleetd on the Mac, runner-1 and build-1 on GCP.
# No secret values here: each token is named by its env var, in env_file.
home: /Users/op                 # HOME in every container; fleet-gcp made it on the VMs
code: /Users/op/code            # canonical repos on the Mac; the checkouts' path on runners
uid: 1000                       # the agents' uid and gid: the image's, the VMs' agent user
gid: 1000
user: op                        # the image's user name
image: karmax-fleet:2.1.352     # the tag `fleetctl image build` makes
claude_version: 2.1.352
env_file: ~/.karmax/.env        # the default

listen: 127.0.0.1:7878          # fleetctl on the Mac
relay_listen: 127.0.0.1:7879    # forwarded to each runner over its ssh link
otlp_listen: 127.0.0.1:4318     # forwarded too
token_env: FLEET_TOKEN          # the defaults, shown
relay_token_env: FLEET_RELAY_TOKEN
operator_token_env: FLEET_OPERATOR_TOKEN   # top level, not under karmax:; fleetd reads FLEET_OPERATOR_TOKEN_SHA256

hide_from_agents: [secrets]

hosts:
  mac:                          # fleetd's own machine: the native orchestrator's host, no agents
    exec: [docker]
  runner-1:
    link: ssh
    code: mirror
    ssh:
      target: fleet@192.0.2.40              # fleet-gcp's ssh user @ the VM's static address
      identity: ~/.ssh/fleetd_ed25519
      mirror_dir: /srv/fleet/mirror
      code_user: fleet-git
      agent_user: agent
      host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleRunnerKeyOnlyAPlaceholder0000000"
    # exec, fleetd_url and otlp_url are derived from the link

sync:
  every: 2m
  repos: [KARMAX]               # default: every repo a task to the host names

orchestrator:
  host: mac
  native: true                  # runs on the Mac under its own Claude login: no token_env

slots: 2

agents:                         # one Claude subscription each; token_env names its env var
  agent-01: {host: runner-1, token_env: CLAUDE_TOKEN_AGENT_01, models: [sonnet, opus], cpus: "2", memory: 4g}
  agent-02: {host: runner-1, token_env: CLAUDE_TOKEN_AGENT_02, models: [sonnet], cpus: "2", memory: 4g}

github:
  token_env: GH_TOKEN_FLEET     # gh auth token --user <the fleet's account>
git:
  name: "Example coding agent"
  email: agents@example.com

build_hosts:
  build-1:
    exec: [docker, --context, build-1]
    ssh: fleet@build-1
    host_key: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleBuilderKeyOnlyAPlaceholder000000"
    capacity: {cpu: 14, mem_gb: 56, disk_gb: 400, max_jobs: 0}
    job_root: /var/tmp/fleet-jobs
    cache_dir: /var/cache/fleet-deps

compute:
  default: {cpu: 2, mem_gb: 4}
  timeout: 1h
  alert_after: 10m              # a job that waited this long (e.g. builder stopped): tell the operator
  # public_repos: [wordcount]   # only these repos' jobs, committed and without secrets, may run on a `fleetctl host add` host
                                # whose spec has no `private: true`
  # What a job never gets, by name; a list here replaces the default one, so name all of it. `!` excepts: here the test
  # certificates in a __fixtures__ directory, and one directory deeper; every other *.pem stays back.
  # ship_deny: [".env*", "*.pem", "*.key", "id_rsa*", "id_ed25519*", "id_ecdsa*", "id_dsa*", .secrets, .npmrc, .netrc, .pypirc,
  #   "*.p12", "*.pfx", .aws, "credentials*.json", .dev.vars, "*.tfstate*", .ssh/, "*service-account*.json", "*.keystore",
  #   "*.jks", "!*.example", "!*.sample", "!*.template", "!__fixtures__/*.pem", "!__fixtures__/*/*.pem"]
  # A job's record calls its files `clean` when they were exactly its commit but for what is held back here. In a repository
  # with a submodule they never are: a submodule's files are not shipped.

projects:
  plan_path: .fleet/plan.yaml
  specs_dir: docs/specs
  base: main

merge:
  review: true
  review_model: opus
  strategy: ff
  risky: ["internal/auth/**"]   # on top of the built-in list (risky_defaults: true)
  push_remote: git@github.com:example/all.git      # required: ssh://, user@host:path or https://; never the repo's own remote
  push_remotes: {wordcount: git@github.com:example/wordcount.git}   # per repo (its directory under code)
  # push_token_env: FLEET_PUSH_TOKEN   # an https remote's token, from fleetd's env; never in the URL

leads:
  user: fleetlead               # each lead runs as this OS user (sudo -n -u); unset, a lead can act as the operator
  token_dir: /Users/Shared/fleet-leads   # fleetd writes the leads' tokens here, fleetlead reads them

views:
  command_timeout: 10s

cleanup:
  on_done: true
  every: 24h
  stale: 168h
```

**Claude logins (exactly how).** An agent's Claude login is **not** a `fleetctl secret`, and its value is never in fleet.yaml.

1. `agents.<name>.token_env` names an environment variable. Each agent needs a variable of its own, one subscription per agent.
2. Put the value in `env_file` (`~/.karmax/.env`, mode 0600). Make it with `claude setup-token`, run once while logged into that agent's subscription.
3. `fleetctl render` writes each agent's own 0600 env file with `CLAUDE_CODE_OAUTH_TOKEN=<value>`.
4. `fleetctl up` ships that file with the compose file over the runner's link. The container gets it through compose's `env_file:`. `up` ships what the last `render` wrote, so run `fleetctl render` before every `up`.

fleet-gcp and the VM's startup script never see it. `fleetctl secret put|grant|exec` is for task, project and job secrets (API keys and the like), exec-only.

    umask 077
    cat >> ~/.karmax/.env <<'EOF'
    CLAUDE_TOKEN_AGENT_01=<from claude setup-token, agent-01's subscription>
    CLAUDE_TOKEN_AGENT_02=<from claude setup-token, agent-02's subscription>
    GH_TOKEN_FLEET=<gh auth token --user the-fleet-account>
    EOF

The operator token is the only one that decides project gates. fleetd holds only its hash (`FLEET_OPERATOR_TOKEN_SHA256` in the env file, from step 1). `fleetctl approve|deny` reads the token itself from `FLEET_OPERATOR_TOKEN` in the environment, else from `~/.karmax/fleet/operator.token`, which must be mode 0600. An env file from an older runbook that still holds `FLEET_OPERATOR_TOKEN=` moves over like this:

    umask 077; grep '^FLEET_OPERATOR_TOKEN=' ~/.karmax/.env | cut -d= -f2- | tr -d '\n' > ~/.karmax/fleet/operator.token
    echo "FLEET_OPERATOR_TOKEN_SHA256=$(shasum -a 256 < ~/.karmax/fleet/operator.token | cut -d' ' -f1)" >> ~/.karmax/.env
    sed -i '' '/^FLEET_OPERATOR_TOKEN=/d' ~/.karmax/.env        # macOS sed: -i takes a suffix, here none

**The merge push remote over ssh.** fleetd's git fetches the base from `merge.push_remote` (and `push_remotes`) and pushes merges to it with plain `ssh`, not fleetd's link. It reads `~/.ssh/config` only, so give the push host a `Host` entry with fleetd's key and a pinned host key:

    cat >> ~/.ssh/config <<'EOF'
    Host github.com
      User git
      IdentityFile ~/.ssh/fleetd_ed25519      # a key with push access to the repos (a deploy key, or the fleet account's)
      IdentitiesOnly yes
      StrictHostKeyChecking yes
    EOF
    ssh-keyscan github.com >> ~/.ssh/known_hosts   # then check the fingerprints against the host's published ones
    ssh -T git@github.com                          # must answer without a prompt

With `StrictHostKeyChecking yes` and no known key, a merge fails at the fetch with `Host key verification failed` rather than trusting a new key.

Check the config and restart fleetd:

    ~/.local/bin/fleetd -check          # with FLEET_CONFIG unset it reads ~/.karmax/fleet/fleet.yaml
    launchctl kickstart -k gui/$(id -u)/dev.fleet.fleetd
    tail -f ~/Library/Logs/fleetd/fleetd.log      # want: runner-1's link up, its pinned key's fingerprint

When the link comes up, fleetd checks three things over it:

- the ssh user, `fleet-git` and `agent` are three distinct non-root uids;
- the mirror dir and its parents are root's or `fleet-git`'s, and nobody else can write them;
- the host key matches.

A failure keeps the link down, with the reason in the log and in a `fleet.host.link.down` event.

## 5. `fleetctl repo trust <repo>`: the operator, at a terminal

fleetd runs git on the Mac only after the repo config gate passes.

    fleetctl repo ls                    # REPO STATE TRUSTED WHY
    fleetctl repo trust KARMAX          # only if its state is untrusted or changed

- **What it shows:** `repo trust` prints every key of the repo's git config, with url and credential values hashed, and asks you to type the repo's name.
- **What it trusts:** only what it showed. It refuses any hard key (an `include`, an alias, a `core.*` program, a diff or merge driver, `credential.helper`); remove those from `.git/config` first.
- **Who may run it:** only the operator, in a terminal session on the Mac, not from an agent or a script (stdin must be a TTY, and no `FLEET_AGENT`/`FLEET_SESSION` may be set).
- **When to run it again:** after any change to the repo's config.

A clean repo needs no trust.

## 6. `fleetctl image build`, then ship it

`image build` is a plain `docker build` of `packaging/fleet/Dockerfile` on the current docker context, with fleet.yaml's uid, gid, user, home and claude_version. The Mac has no engine, so build on the builder. The image is then already where jobs run (`compute.image` defaults to `image`).

    cd ~/code/KARMAX
    DOCKER_CONTEXT=build-1 fleetctl image build            # --tag T to override fleet.yaml's image
    DOCKER_CONTEXT=build-1 fleetctl image ship runner-1    # docker save | runner-1's docker load, over the link

Then render and start the agents:

    fleetctl render
    fleetctl up --plan            # what it would recreate and why
    fleetctl up runner-1
    fleetctl status               # agent-01, agent-01:2, agent-02, agent-02:2: idle

## 7. A project: add it from `plan.yaml`, start its lead, run a task

The sample project is `fleet/examples/sample-project` on `fleet/agent-13/lead-skill`. Make it a repo of its own under `code`, with `main` as its base:

    cp -R ~/code/KARMAX/fleet/examples/sample-project ~/code/wordcount
    cd ~/code/wordcount && git init -b main && git add -A && git commit -m "wordcount: sample project"
    git remote add origin git@github.com:example/wordcount.git && git push -u origin main   # and set merge.push_remotes.wordcount to it: no merge without

    fleetctl repo ls                                        # wordcount: clean
    fleetctl skills lib wordcount add skills/go-cli
    mkdir -p ~/.karmax/fleet/views/wordcount && cp views/*.yaml ~/.karmax/fleet/views/wordcount/
    fleetctl project add wordcount --repo wordcount --plan plan.yaml    # imports the plan, starts the lead
    fleetctl project show wordcount

When the desk is on (`desk.enabled`, on unless set false), `project add` starts the lead at once as the desk session `lead-wordcount` on the Mac, with its own lead token (`~/.karmax/fleet/leads/wordcount.token`). There is no separate "start the lead" command; with the desk off, no lead runs. `auto_dispatch` is on by default, so `count-chars` and `stopwords` go to idle slots at once; `fleetctl project dispatch wordcount count-chars` sends one by hand. With `projects.auto_dispatch: false`, nothing starts on its own, a task the merge gate sends back included: it waits as ready with the failure as its handoff, the lead is told, and `project dispatch` runs it.

To follow it end to end:

    fleetctl tui --project wordcount            # board, threads, diffs, jobs, approvals
    fleetctl jobs --project wordcount           # the checks (vet, test) as jobs on build-1
    fleetctl merge ls --project wordcount       # review, ci, risky and approval, per merge
    fleetctl approvals                          # e.g. a merge touching go.mod (risky), a view command
    fleetctl approve <id>                       # the operator's token decides it
    fleetctl result <task>                      # the agent's reports and branch

1. The lead queues a finished task with `fleetctl merge <task> --queue`.
2. fleetd starts a reviewer on another agent and runs the plan's checks on build-1.
3. A risky path waits for your approval.
4. The lead's `fleetctl merge <task>` rebases, pushes and releases `wc-flags`.

The sample project's views include a `command:` source. It runs on the Mac only after you approve its hash: the first time, and again whenever it or the files it runs change.

## 8. Verify, roll back, costs, the spot builder

### Verify

Run `fleet/scripts/fleet-live-check.sh` first: it runs most of these checks, and more, in one go (see `packaging/fleet/README.md`, "Live check").

| Check | Command | Want |
|---|---|---|
| fleetd runs | `launchctl print gui/$(id -u)/dev.fleet.fleetd` | `state = running` |
| API and token | `fleetctl whoami` | the full scope |
| runner link | `fleetctl tui`, Hosts tab (or `fleetctl console watch --json`, `hosts[].link`) | `up`, `synced` recent, no `sync_err` |
| builder | `docker --context build-1 ps` | answers |
| mirror | `fleetctl rsh agent-01 git -C /Users/op/code/KARMAX remote -v` | `origin` is `/srv/fleet/mirror/KARMAX.git` |
| agents | `fleetctl status` | every slot idle or working |
| repos | `fleetctl repo ls` | `clean` or `trusted` |
| a job | `fleetctl run --repo wordcount "run go test ./... as a job and report"` | a job on build-1, in `fleetctl jobs` |
| cleanup | `fleetctl cleanup --dry-run` | no surprises |

### Roll back

There is no built-in rollback, so keep the last good set before every upgrade.

1. **Back up first.** The ledger is SQLite in WAL mode: stop fleetd, then copy the files. `secrets.key` and the ledger are kept apart on purpose.

       launchctl bootout gui/$(id -u)/dev.fleet.fleetd
       mkdir -p ~/fleet-backup/$(date +%F) && cd ~/.karmax/fleet
       cp -p fleet.db fleet.db-wal fleet.db-shm fleet.yaml ~/fleet-backup/$(date +%F)/ 2>/dev/null
       cp -p secrets.key ~/fleet-secrets-backup-$(date +%F).key      # somewhere other than the ledger's backup
       cp -p ~/.local/bin/fleetd ~/.local/bin/fleetctl ~/fleet-backup/$(date +%F)/

2. **Upgrade:** copy the new dist and run `install-macos` again. It restarts fleetd, and desk sessions survive.
3. **Roll back the binaries:** with the backed-up binaries, reinstall from them:

       ~/fleet-dist/install-macos --fleetd ~/fleet-backup/<date>/fleetd --fleetctl ~/fleet-backup/<date>/fleetctl

   If the new fleetd changed the ledger's schema, stop fleetd and put the backed-up `fleet.db*` back first.
4. **Roll back the image:** set `image:` back to the previous tag (still on build-1 and runner-1 unless pruned), then `fleetctl render && fleetctl up runner-1`.
5. **Roll back a host:** set it `disabled` (build hosts) or remove its agents, then `fleetctl render && fleetctl up`. `fleet-gcp down <name>` deletes a VM and releases its IP.

### Costs

The repo states no prices; check the GCP pricing calculator for your region. What is billed:

- **runner-1:** on-demand vCPU and memory for every hour it runs. It stays up while agents are on it.
- **build-1:** spot vCPU and memory, only while running. `--idle-stop 30m` stops it after half an hour idle, and Google may stop it at any time.
- **Disks:** charged whether the VM runs or not (200 GB and 500 GB above).
- **Static IPs:** `fleet-ip-runner-1` and `fleet-ip-build-1` are reserved, and a reserved address costs more while its VM is stopped. `--ephemeral-ip` avoids that, but the address then changes, breaking `ssh.target` and the builder's ssh config.
- **Network:** egress from GCP to the Mac (image ships, sync back, job artifacts and logs).

### The job queue: which job starts next

- **Projects take turns**, the one served longest ago first; a project's own jobs keep their order. A job of a task
  without a project comes after the projects' jobs that have waited as long.
- **A job that fits nowhere now does not hold up the others.** Later ones that fit start before it. Once it has waited 30
  minutes, the host that will be free for it first is kept for it: nothing new starts there unless it usually ends before
  that. A job's usual time is the median of the last runs of the same command in its project that succeeded; a job
  without one does not start on a kept host. One job at a time has a host kept for it, unless another cannot use that host.
- `fleetctl job ls` says why a job waits: `needs 6 of 7 processors, build-1 is kept for it from 18:25`.

### The spot builder: stop and start

    fleet/scripts/fleet-gcp stop build-1      # by hand: jobs on it fail; new ones queue
    fleet/scripts/fleet-gcp start build-1     # same IP and host key; docker --context build-1 ps

- **fleetd never starts the builder itself.** When it is stopped (idle-stop, spot preemption or by hand), jobs wait in the queue, the operator is alerted after `compute.alert_after`, and a job fails after `compute.queue_timeout` (2h). Start it with `fleet-gcp start build-1`. Coming on `fleet/agent-01/builder-wake`: a `build_hosts.<name>.wake` command fleetd runs to start it when a job needs it.
- **Keep it out of placement:** set `build_hosts.build-1.disabled: true` and restart fleetd to keep jobs off it while it is down for long.
- **Re-provision:** `fleet-gcp up build build-1 …` again on an existing VM refreshes its metadata and reruns the startup script. A stopped VM is started; a running one needs `--identity ~/.ssh/fleetd_ed25519` or `--restart`. `fleet-gcp reconfigure build-1 --identity ~/.ssh/fleetd_ed25519` does the same.
- **Host key:** it survives stop/start. After a `down` and `up` it is new: paste it again (step 3).

## Unverified

Checked against the code on the branches named at the top, except:

- **The example fleet.yaml** (and step 1's minimal one) parse cleanly with `config.Parse` on feat (4a2bcc5) merged with t9-remote-hosts and merge-fix2, and were checked on no other tree; a later merge may move keys. `fleetd -check` also checks the tokens in the env file, which was not run.
- **`DOCKER_CONTEXT=build-1 fleetctl image ship runner-1`:** whether the docker CLI lets the derived `-H unix://…/runner-1/docker.sock` of the load side override the `DOCKER_CONTEXT` of the save side, so that it saves from build-1 and loads into runner-1, was not tried. If it refuses, run `docker --context build-1 save <tag> | docker -H unix://$HOME/.karmax/fleet/links/runner-1/docker.sock load` by hand.
- **The `mac` host entry:** `hosts.mac.exec: [docker]` has no local engine behind it. It is believed unused while no agent and no gitbox run on the Mac, but that was not run.
- **fleet-gcp on macOS:** fleet-gcp is bash; running it under the Mac's bash 3.2 was not tested.
- **Leads' Claude login:** that the desk's `claude` uses the Mac user's interactive login, rather than a token, is read from `daemon/lead.go`, not run.
- **gcloud setup:** `gcloud auth login`, `config set project` and `services enable compute.googleapis.com` are standard gcloud steps, not from the repo.
- **Rollback:** whether a newer fleetd's ledger opens under an older fleetd is not documented. Restore the backed-up `fleet.db*` to be safe.
- **The checks in the Verify table:** the `fleetctl rsh … remote -v` and `fleetctl run --repo wordcount` rows were not run end to end.
- **Costs:** no prices are given; none are in the repo.
