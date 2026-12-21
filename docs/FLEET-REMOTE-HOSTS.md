# Remote hosts over fleetd's own ssh

A host with `link: ssh` needs no inbound port on fleetd's machine and no shared filesystem. fleetd keeps one outbound ssh connection to it, and everything else goes over that connection:

- **Docker:** the host's docker socket is forwarded to `<state_dir>/links/<host>/docker.sock`. A host's `exec` defaults to `[docker, -H, unix://…/docker.sock]`.
- **fleetd's ports:** the relay and OTLP listeners (and, with `forward_api`, the API) are forwarded onto the host at `ssh.bind`. `fleetd_url` and `otlp_url` default to those forwards.
- **Code:** with `code: mirror`, each repo lives on the host as a bare mirror `<mirror_dir>/<repo>.git` plus a checkout `<code>/<repo>` whose `origin` is the mirror. Agents use `origin` as on any host. The mirrors sit outside `code`, which every container mounts.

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
      code_user: agent                     # required with code: mirror: owns the checkouts; never the ssh user
    # exec, fleetd_url and otlp_url are derived; set them only to override.

sync:
  every: 2m        # default; at least 10s
  repos: [KARMAX]  # default: every repo a task to the host names
```

## Sync

- **Out (canonical → mirror):** this runs on every dispatch to the host, before the brief goes (a resumed session's too), and every `sync.every`.
  - Each branch goes out as the fresher of `<code>/<repo>`'s local branch and its `origin/` one, along with tags and `refs/fleet/snap/*` and `refs/fleet/rescue/*`.
  - Branches move only by fast-forward. A tag, snapshot or rescue ref is only ever created, never overwritten.
  - `refs/heads/fleet/*` never goes out.
  - It is tried three times. A base branch that cannot fast-forward counts as a failed sync, kept per host and repo.
  - When it still fails, the brief goes with a line: `origin/<base> here is <sha>, canonical is <sha>; fetch, and say so if behind`.
  - After the push, the host checkout's base branch is fast-forwarded, unless it is checked out dirty or elsewhere.
- **Back (mirror → canonical):** this runs before an agent's report or `done` goes on (at most 20s), and every `sync.every`.
  - A host owns the `fleet/<agent>/*` branches of its own agents. One rebased there replaces canonical's. Canonical's old tip is kept first, under `refs/fleet/rescue/<task>/<n>`.
  - Any other `fleet/*` branch comes back by fast-forward only. A diverged branch, one another host's mirror has at another commit, or one checked out in a canonical worktree is left alone.
  - What was left alone is added to the agent's report, and `fleetctl result` shows a branch whose tip on the mirror is not canonical's.
  - Snapshot and rescue refs that canonical lacks are created. One that both sides made differently comes back as `<ref>-<host>`.
  - Questions, progress notes and what fleetd writes itself are never held up by a sync.
- **Staging:** canonical keeps a copy of each mirror's refs under `refs/fleet/mirrors/<host>/`.
- **First use:** an empty host gets its mirror (`git init --bare --shared=group`), the push, the mirror's HEAD and a clone, made as `code_user`.
  - The first push goes in steps along the base branch. A push cut short resumes from the last step that landed.
  - Until it lands, a run for that repo on that host is held: it is placed again with `--queue`, else refused as a conflict.
  - An existing checkout whose `origin` is not the mirror is repointed. A non-empty directory that is no checkout is reported once and then left alone.
- **Link down:** no sync is tried. It is flagged in `sync_err`, and a report says its branches are not in canonical yet.
- **Transport:** everything is git over the link. There is no daemon and no rsync. Nothing runs on the host unless the master is up, and every ssh has `ConnectTimeout`.
- **No hooks:** every git fleetd runs, here and on the host, has `core.hooksPath=/dev/null`, `core.alternateRefsCommand` neutralised and auto-gc off. It pushes with `--receive-pack='git -c core.hooksPath=/dev/null … receive-pack'` and fetches with the matching `--upload-pack`. The mirror's own config keeps `core.hooksPath=/dev/null` too. A hook an agent plants in a mirror never runs as the ssh user.

## Link health

- **Hosts tab:** `/v1/watch` carries `hosts[].link` with `up`, `since`, `err`, `restarts`, `synced` and `sync_err`.
- **Events:** each change emits `fleet.host.link.up` or `fleet.host.link.down`.
- **Reconnect:** fleetd reconnects with backoff from 1s up to 2m. A link that stayed up for a minute starts the backoff over.
- **Up:** a link is up once ssh has confirmed every remote forward, not merely when its control socket answers. Until a host's link has first come up or failed, its agents are not marked unreachable.
- **Leftovers:** before a new master starts, one left by a fleetd that died is sent `-O exit` and its process (from `master.pid`) is stopped.
- **Sockets:** the control and docker sockets live in `<state_dir>/links/<host>/`, which is kept at 0700. If that path is too long for a unix socket (104 bytes on macOS), they move to `/tmp/fleetd-<hash>/`.

## A new host

1. **Account:** create a user for fleetd (e.g. `fleet`) in the `docker` group, with its own uid. It must not be the agents' uid. Put fleetd's public key in its `~/.ssh/authorized_keys`.
2. **Code dir:** create the code dir at the same path as fleetd's `code`, owned by the agents' user (`code_user`, the fleet image's uid). Let the ssh user run git there as that user, and nothing else as root:

   ```
   # /etc/sudoers.d/fleet
   fleet ALL=(agent) NOPASSWD: ALL
   ```
3. **Mirrors:** make a dedicated group (e.g. `fleet-mirror`) with `fleet` and `agent` as members. Then create `mirror_dir` owned `fleet:fleet-mirror`, mode `2775`.
   - Mount it into the agents' containers at the same path, with that group added (`--group-add`), so `origin` works for them.
   - No hooks run from it: fleetd turns them off on every git it runs there.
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
6. **First connection:** the host key is accepted on first connect (`StrictHostKeyChecking=accept-new`). To pin it, add it to fleetd's `known_hosts` beforehand.
