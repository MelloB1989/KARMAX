# Remote hosts over fleetd's own ssh

A host with `link: ssh` needs no inbound port on fleetd's machine and no shared filesystem. fleetd keeps one outbound ssh connection to it, and everything else goes over that connection:

- **Docker:** the host's docker socket is forwarded to `<state_dir>/links/<host>/docker.sock`. A host's `exec` defaults to `[docker, -H, unix://…/docker.sock]`.
- **fleetd's ports:** the relay and OTLP listeners (and, with `forward_api`, the API) are forwarded onto the host at `ssh.bind`. `fleetd_url` and `otlp_url` default to those forwards.
- **Code:** with `code: mirror`, each repo lives on the host as a bare mirror `<mirror_dir>/<repo>.git` plus a checkout `<code>/<repo>` whose `origin` is the mirror. Agents fetch from `origin` as on any host. A push lands in the checkout itself, and fleetd takes it from there. The mirrors sit outside `code`, which every container mounts.

Hosts without `link` keep working as before (`link: lan`, `code: shared`).

## fleet.yaml

```yaml
relay_listen: 127.0.0.1:7879   # forwarded to every ssh host; required with link: ssh
otlp_listen: 127.0.0.1:4318    # forwarded when set

hosts:
  orch: {exec: [docker]}                   # fleetd's own machine
  lan-1:                                   # today's shape: NFS and the LAN
    exec: [docker, --context, lan-1]
    fleetd_url: http://192.0.2.10:7879
  runner-1:
    link: ssh                              # lan (default) | ssh
    code: mirror                           # shared (default) | mirror; mirror needs link: ssh
    ssh:
      target: fleet@runner-1.example.com   # user@host
      identity: ~/.ssh/fleet_runner        # optional
      port: 22                             # default 22
      bind: 172.17.0.1                     # default: the docker bridge gateway; never 0.0.0.0
      docker_socket: /var/run/docker.sock  # default
      forward_api: false                   # default: only the relay and OTLP go over
      mirror_dir: /srv/fleet/mirror        # default; must be outside code
      code_user: fleet-git                 # required with code: mirror: owns the mirrors
      agent_user: agent                    # required with code: mirror: the agents' uid, owns the checkouts
      host_key: ssh-ed25519 AAAAC3Nza…     # required, unless trust_first_use: true
      trust_first_use: false               # default; true keeps the first key seen when host_key is unset
    karmax: false                          # default true; false: its agents get no memory and no KARMAX tools
    # exec, fleetd_url and otlp_url are derived; set them only to override.

sync:
  every: 2m        # default; at least 10s
  repos: [KARMAX]  # default: every repo a task to the host names; set, the only repos a mirror host ever gets
  branches: [main, release-*, team/**]   # default: every branch of origin's; the base and tasks' branches go anyway
  source: git@github.com:example-org/{repo}.git   # where every repo is fetched from before a task
  sources: {wordcount: https://github.com/example/wordcount.git}   # the exceptions
  fresh: true      # default; false hands tasks out without fetching
```

## What a mirror host gets

A host with `code: mirror` holds copies of the code outside fleetd's machine, so it gets only what fleet.yaml lets go:

- **Repos:** only a repo directly in the code directory. A run, follow-up or plan task on a nested name (`team/app`) for an agent there is refused, and the refusal names the flat repo (`name it app`) when one exists. A task without a repo is not affected.
- **`sync.repos`**, when set, is an allow-list for every mirror host: a repo it does not list never goes there, whoever names it (a run, a follow-up, a plan task, a resumed session, the sync round, a repo remembered from before a restart). The refusal names `sync.repos`. When fleetd picks the agent itself, agents on such a host are passed over and `fleetctl pick` says why. Unset, every repo a task names goes, as before. Hosts that share fleetd's code are not affected.
- **Branches, by default:** every branch of origin's (`refs/remotes/origin/*` in the shared clone), and every local branch some remote has, as the fresher of the two; tags; fleetd's own refs of the host's tasks. In the host's checkout a plain `git fetch` shows them as `origin/<branch>`; a local branch of the same name there is never touched. A local branch of the shared clone that is on no remote does not go. fleetd says so once per host, repo and branch in its log, and the host's link view (`held`, at most 20, `held_more` counts the rest) lists them. Agents' `fleet/<agent>/…` branches never go to another host.
- **`sync.branches`:** patterns on the branch name (`release-*`, as `path.Match`, or `team/**` for everything under `team/`). Set, only branches they match go, origin's or local; it is how a local branch on no remote goes. A pattern never sends an agent's `fleet/…` branch.
- **The base always goes:** the repo's base, and each branch an open task starts from (`fleetctl run --branch B`, `branch: B` on a plan task), whatever `sync.branches` says, and also when it is a local branch on no remote or a `fleet/…` branch that is no agent's (`fleet/session/release-25`).
- **A named base that diverged:** when the shared clone's local `B` and `origin/B` each have commits the other lacks, the mirror's `B` is origin's and the local one goes beside it as `base/B` (the agent sees `origin/base/B`), unless a branch `base/B` already goes. The brief says so: `origin/B is the remote's, and origin/base/B is <host>'s own (<commit>)`.

## Fresh code before a task

This holds for every host, with a mirror or without. Before fleetd hands out a task with a repo (a run, a plan task, a resumed session, a follow-up that opens a task again), and before a lead starts or is told to plan again, it fetches the repo's base from its source.

- **Source:** `sync.sources.<repo>`, else `sync.source`; else `merge.push_remotes.<repo>` (or `merge.push_remote` when its address ends in the repo's name) unless it is on this machine; else the shared clone's `origin`, read only as an ssh or https address. ssh uses fleetd's user's own key. A token goes only to the address that `chat_fetch.url` or `merge.push_remote` gives.
- **What moves:** only `refs/remotes/origin/<base>` of `<code>/<repo>`. No branch, no checkout, no prune, no hooks.
- **An existing branch:** `fleetctl run --branch B`, or `branch: B` on a plan task, has B fetched and named like the base, and the task starts from B. A new task on a branch the source does not have is refused. Work that was begun before (a follow-up, a parked plan task) then goes on from the base, and its brief says so. B is asked for each time, never taken from a fetch a moment ago, so it can be pushed right before.
  - An agent's `fleet/<agent>/…` branch does not go to other hosts: a run on one is refused there. Other `fleet/…` branches (`fleet/session/…`) go. Name an agent on fleetd's own machine, or push the branch under another name.
  - An old branch in the way of the name (`feature` and `feature/x`): the shared clone is not pruned, so the brief gives the commit's id, which is there. An agent on another host cannot get it: the run is refused until the old branch is removed from the shared clone.
- **All other branches** (never `fleet/…`) are fetched in the background, for at most 10 minutes; no task waits for them. Before a brief a host's mirror gets only the base and the branches that open tasks name; the others follow with `sync.every`, 200 a round.
- **Force-pushed branches:** a host's mirror takes the source's commit when all commits it had were once on the source, by the reflog of the shared clone's `origin/<branch>`. Else the branch stays, and the brief says which commit it is on and how many commits were never on the remote.
- **Limits:** a fetch takes at most 60s, tasks at once share it, and one younger than 60s serves again. The host's mirror then has 60s to get the commit; if it does not, the brief says so.
- **A dispatch's time:** a plan task's dispatch has 2 minutes for all its steps, and each step gets a share of what is left, so the brief still goes out when git, the source and the host all hang. Reading the shared clone takes at most 20s.
- **The brief** names the repo, the base, its full commit and when it was fetched.
- **No answer:** the task waits and is tried again for up to 10 minutes. Then it goes out with `could not be refreshed, this copy is N hours old`, and its giver is told.
  - A source that did not work the last time either is tried once more, not waited for again.
  - `fleetctl cancel <task>` ends the wait, and so does ending the `fleetctl run` that waits. When fleetd stops, the run is answered `run it again` (503), and `fleetctl run` sends it again by itself.
- **The base** is that of an active project on the repo, else the shared clone's own default branch (its `origin/HEAD`). When a source changed its default branch, run `git remote set-head origin -a` in the shared clone.
- **No source known:** said once in fleetd's log and in each brief; nothing waits.
- **Always a line:** whatever keeps fleetd from knowing the base (git fails in the shared clone, the git sandbox is down, a reading hangs) counts as a source that does not answer: the task waits, then goes out with the line, fleetd logs it and its giver is told. A repo that is no git repo directly in the code directory is not waited for, and its brief says so.
- **The report:** fleetd adds a line when the branch lacks the commit the brief named. It refuses nothing.
- fleetd's own reviews and guests' sandboxes are left as they are.

`fleetctl project show <project>` has the source and the last fetch; fleetd logs them for each repo at its start.

## Sync

- **Out (canonical → mirror):** this runs on every dispatch to the host, before the brief goes (a resumed session's too), and every `sync.every`.
  - Each branch goes out as the fresher of `<code>/<repo>`'s local branch and its `origin/` one, along with tags and `refs/fleet/snap/*` and `refs/fleet/rescue/*`.
  - Branches move only by fast-forward. A tag, snapshot or rescue ref is only ever created, never overwritten.
  - `refs/heads/fleet/*` never goes out.
  - It is tried three times. A base branch that cannot fast-forward counts as a failed sync, kept per host and repo.
  - When it still fails, the brief goes with a line: `origin/<base> here is <sha>, canonical is <sha>; fetch, and say so if behind`.
  - After the push, the git sandbox (see Permissions) fetches the mirror's branches into the host checkout's `refs/remotes/origin/*`. A checked-out base that is clean and behind is fast-forwarded there (`git merge --ff-only`, or a first checkout). One not checked out moves by fetch alone (git refuses one checked out anywhere).
  - A checked-out base that is dirty or has commits origin lacks is left alone, and the brief says so: `run git merge --ff-only origin/<base> when it is clean`.
- **Back (checkout → canonical):** this runs before an agent's report or `done` goes on (at most 20s), and every `sync.every`.
  - It reads the host's checkout `<code>/<repo>`, where agents' commits and pushes land, never the mirror.
  - fleetd lists the checkout's refs first. Only valid ref names (git's `check-ref-format` rules, checked in fleetd) of the form `refs/heads/fleet/<agent>/…`, or `refs/fleet/snap/<task>/…` of the host's own tasks, are fetched, each by name. Nothing else is written anywhere.
  - Only `fleet/<agent>/*` branches come back, and only those of an agent on this host whose newest task is open or closed within the last hour. Any other branch there is left alone.
  - One rebased there replaces canonical's. Canonical's old tip is kept first, under `refs/fleet/rescue/<task>/<n>`, numbered after the highest there.
  - A branch another host's checkout has at another commit, or one checked out in a canonical worktree, is left alone.
  - What was left alone of its own branches is added to the agent's report, and `fleetctl result` shows a branch whose tip in the checkout is not canonical's.
  - Snapshot refs of this host's own tasks that canonical lacks are created. One that both sides made differently comes back as `<ref>-<host>`. Rescue refs never come back: fleetd makes them in canonical only.
  - Questions, progress notes and what fleetd writes itself are never held up by a sync.
- **Own refs only:** snapshot and rescue refs go out only to the host whose agent has that task, so one host's never reach another's mirror.
- **Staging:** canonical keeps a copy of each mirror's refs under `refs/fleet/mirrors/<host>/`, and of each checkout's under `refs/fleet/checkouts/<host>/`.
- **First use:** an empty host gets its mirror (`git init --bare`, as `code_user`), the push, the mirror's HEAD, and the checkout (`git init` and a first checkout of the base branch, in the git sandbox). No agent's container needs to be up.
  - The first push goes in steps along the base branch. A push cut short resumes from the last step that landed.
  - Until it lands, a run for that repo on that host is held: it is placed again with `--queue`, else refused as a conflict.
  - An existing checkout whose `origin` is not the mirror is repointed. A non-empty directory that is no checkout is reported once and then left alone.
- **Link down:** no sync is tried. It is flagged in `sync_err`, and a report says its branches are not in canonical yet.
- **Transport:** everything is git over the link. There is no daemon and no rsync. Nothing runs on the host unless the master is up, and every ssh has `ConnectTimeout`.
- **No hooks:** every git fleetd runs, here, on a mirror and in the git sandbox, has `core.hooksPath=/dev/null`, `core.fsmonitor=false`, `core.alternateRefsCommand` neutralised and auto-gc off. Its fetches and pushes skip submodules and allow no transport but ssh (`protocol.allow=never`, `protocol.ssh.allow=always`).
- **fsck:** every fetch into canonical has `transfer.fsckObjects=true`, and every push into a mirror `receive.fsckObjects=true`.

## Permissions

Three users on the host, and agents can write nothing that a git running as fleetd's users reads config from:

1. **`fleet` (the ssh user)** runs no git itself. It runs `sudo -n -u code_user`, `id`, and `docker` (through `docker_socket`) for the git sandbox.
2. **`code_user`** owns `mirror_dir` and every mirror. No group or other write is allowed, and agents only read them. Every git that touches a mirror runs as `code_user`: init, `symbolic-ref`, and the receive-pack and upload-pack ends of fleetd's push and fetch.
3. **The guard:** before any of these, a guard refuses the mirror if `<repo>.git` is a symlink, holds a `commondir`, or has anything (`mirror_dir` included) not `code_user`'s or writable by others.
   - It also walks every parent of `mirror_dir` up to `/`, both as named and as resolved. Each must be root's or `code_user`'s, and writable by neither group nor others, sticky or not: a `mirror_dir` under `/tmp` is refused (tests alone may allow it).
4. **`agent_user`** (the agents' uid) owns the checkouts. Agents can rewrite a checkout's config at any moment, and git reads it: a repo's `protocol.ext.allow=always` beats a command line's `protocol.allow=never`, so an `ext::` `insteadOf` rewrite of the mirror's path would run a command. So no git ever runs on the host against a checkout. Every one (init, the fetch from the mirror, the fast-forward, and the upload-pack end of fleetd's fetch back) runs in **the git sandbox**, a throwaway container:
   - `docker run --rm --network none --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges --pids-limit 256 --memory 1g`, in the agents' image (`--pull never`), as `agent_user`'s uid and gid.
   - The image is resolved to its ID once per sync (`docker image inspect`), and every run of that sync uses the ID, never the tag.
   - Each run has its own name, `fleet-sync-<repo>-<token>-<n>`. It is ended 10 seconds before the sync's own deadline (10 minutes at most). If the sync is cancelled or times out first, fleetd stops it with `docker kill <name>` over the link.
   - It mounts only the code dir read-write and `mirror_dir` read-only, each at its own path, with `hide_from_agents` hidden as in the agents' containers. It gets no environment from fleetd.
   - `hide_from_agents` takes single names at the top of the code dir (`secrets`), and fleet.yaml refuses nested ones: an agent who renamed the parent would move the hidden child out from under its cover. If a hidden name is a file or a symlink on the host, that sync leaves it unhidden and logs a warning, rather than failing every sandbox.
   - **Its output is not trusted.** A filter the agent plants can write to the sandbox's stdout. The checkout script prints only `fleet-sync: <code> <sha or ->` lines, with codes from a closed set, and fleetd writes every word of a brief or note itself. Output with any other line fails that sync as a sandbox error (logged, never put in a brief) and the next sync runs as usual. Errors from a sandbox run carry none of its output, which goes to fleetd's log alone.
   - `not-a-checkout` is checked again by a second run with no git in it before fleetd believes it, and it is checked on every sync: once the directory is moved away, the checkout is made.
   - So whatever an agent plants (a filter, a hook, `ext::`) runs only there, with no network, touching only what the agent's own container could touch. The host itself only checks that the code dir exists.
   - Defence in depth: `protocol.allow=never` with only `protocol.file.allow=always`, every other transport (`ext`, `fd`, `http`, `https`, `ftp`, `ftps`, `ssh`, `git`) set to `never` by name, and `GIT_ALLOW_PROTOCOL=file`. The mirror is fetched by its path with `--upload-pack=git-upload-pack`. `gpg.program` (and its variants) is `/bin/false`; hooks path, fsmonitor, auto-gc, maintenance, submodules and the pager are off; `GIT_CONFIG_GLOBAL=/dev/null` and `GIT_CONFIG_NOSYSTEM=1`.
   - A checkout that is a symlink, or a non-empty directory with no `.git`, is no checkout.
5. **Agents push into their own checkout:** `origin`'s `pushurl` is the checkout itself. fleetd fetches from it with upload-pack in the git sandbox, so only objects and refs cross, and it takes only the refs this host owns.

`code_user` must have no other rights on the host: no login, no sudo, no docker group, and owning nothing beyond `mirror_dir`.

**Checked at link-up:** once the master answers, fleetd runs `id -u` over the link for the ssh user, `code_user` and `agent_user`. Unless they are three distinct uids, none of them 0, the master is stopped and the link stays down with the reason (`fleet.host.link.down`, and a warning in fleetd's log). fleet.yaml's own check compares names only.

## Link health

- **Hosts tab:** `/v1/watch` carries `hosts[].link` with `up`, `since`, `err`, `restarts`, `synced` and `sync_err`.
- **Events:** each change emits `fleet.host.link.up` or `fleet.host.link.down`.
- **Reconnect:** fleetd reconnects with backoff from 1s up to 2m. A link that stayed up for a minute starts the backoff over.
- **Up:** a link is up once ssh has confirmed every remote forward, not merely when its control socket answers. Until a host's link has first come up or failed, its agents are not marked unreachable.
- **Leftovers:** before a new master starts, one left by a fleetd that died is sent `-O exit` and its process (from `master.pid`) is stopped.
- **Sockets:** the control and docker sockets live in `<state_dir>/links/<host>/`, which is kept at 0700. If that path is too long for a unix socket (104 bytes on macOS), they move to `/tmp/fleetd-<hash>/`.

## A new host

1. **Accounts:** you need three distinct uids, none of them root.
   - **`fleet`** is fleetd's ssh user, in the `docker` group. Put fleetd's public key in its `~/.ssh/authorized_keys`.
   - **`agent`** (`agent_user`) is the fleet image's uid.
   - **`fleet-git`** (`code_user`) is a system user with no shell, no password and no groups beyond its own.
2. **Code dir:** create the code dir at the same path as fleetd's `code`, owned by `agent`. Let the ssh user act as `fleet-git`, and nothing else as root. The checkouts' git runs in the git sandbox as `agent`'s uid, so the ssh user needs no sudo to `agent`; the agents' image must be on the host (`--pull never`), as it is wherever agents run:

   ```
   # /etc/sudoers.d/fleet
   fleet ALL=(fleet-git) NOPASSWD: ALL
   ```

   The ssh user must be in the `docker` group (or otherwise able to use `docker_socket`): the git sandbox and its `docker image inspect` and `docker kill` run as it. The docker group is root on the host, so this account is for fleetd and nothing else.
3. **Mirrors:** create `mirror_dir` owned by `fleet-git`, its group the fleet image's gid (`gid` in fleet.yaml), mode `0750`: the agents read it, and nobody else gets in. An open one (`0755`) works for the agents, but no [chat of a pool](FLEET-ACCESS.md) runs on that host. To close it, change the group before the mode, so that running agents never lose it: `chown fleet-git:<gid> <mirror_dir>`, then `chmod 0750 <mirror_dir>`. The `.git` dirs inside stay as they are. Nobody else may write to it or to its parents, which stay root's, `0755`.
   - `fleetctl render` mounts it into that host's agent containers at the same path, read-only (`:ro`), so `origin` works for them, and sets `FLEET_MIRROR_DIR`.
   - The mirrors are another uid's. At container start, agent-run adds `safe.directory = $FLEET_MIRROR_DIR/*` to the agent's global gitconfig. This is not in the image's `/etc/gitconfig`, because `mirror_dir` can differ per host.
   - **Upgrading from group-shared mirrors:** remove the old `<repo>.git` dirs, which an agent could have written. fleetd refuses them and makes them again on the next sync.
4. **sshd:** in `/etc/ssh/sshd_config` (or a file in `sshd_config.d`), then reload sshd:

   ```
   Match User fleet
       AllowTcpForwarding yes
       AllowStreamLocalForwarding yes
       GatewayPorts clientspecified
       ClientAliveInterval 15
       ClientAliveCountMax 3
   ```

   - `GatewayPorts clientspecified` lets the forwards bind to `ssh.bind` (the bridge gateway) rather than only loopback.
   - `AllowStreamLocalForwarding` carries the docker socket.
5. **Firewall:** the bridge address is reachable from the host's containers only. Keep the host's firewall closed to fleetd's ports on public interfaces.
6. **Host key:** set `ssh.host_key`, and fleetd checks it strictly (`StrictHostKeyChecking=yes`). fleetd logs the pinned key's fingerprint at start.
   - **Where to get it:** `fleet-gcp up` will print `host_key:` lines read from the VM's GCE guest attributes (`hostkeys/`). That change is separate and not in yet. Until it is, read the key from the host's console, or run `ssh-keyscan` over a path you trust.
   - **Unset:** fleet.yaml is refused unless `ssh.trust_first_use: true` is set. With it, fleetd logs a warning at every start and keeps the first key it sees (`accept-new`).
   - **ssh options:** fleetd's ssh reads no ssh config (`-F none`) and forwards no agent or X11. It uses its own `<state_dir>/links/<host>.known_hosts`, never `~/.ssh/known_hosts`.

## Required of fleet-gcp

`fleet/scripts/fleet-gcp-startup.sh` still grants the ssh user sudo to the agents' account. fleetd no longer uses that grant: every git in a checkout runs in the git sandbox. The script needs these changes:

1. **`sudoers()`:** write `"$user ALL=($git_user) NOPASSWD: ALL"`, dropping `$agent`:

   ```
   printf '%s ALL=(%s) NOPASSWD: ALL\n' "$user" "$git_user" >"$tmp"
   ```
2. **`sudo_final_check()`:** expect the same line: `want="$user ALL=($git_user) NOPASSWD: ALL"`.
3. **Keep `ssh_user()` putting the ssh user in `docker`** (`-G docker`), and keep `sudo_final_check()` failing when `$agent` or `$git_user` is in `docker`.
4. **The agents' image must be on the VM before the first sync.** The sandbox runs with `--pull never`, and fleetd fails the sync if `docker image inspect` finds no image.
