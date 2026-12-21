# Remote hosts over fleetd's own ssh

A host with `link: ssh` needs no inbound port on fleetd's machine and no shared filesystem. fleetd keeps one outbound ssh connection to it, and everything else goes over that connection:

- **Docker:** the host's docker socket is forwarded to `<state_dir>/links/<host>/docker.sock`. A host's `exec` defaults to `[docker, -H, unix://…/docker.sock]`.
- **fleetd's ports:** the relay and OTLP listeners (and, with `forward_api`, the API) are forwarded onto the host at `ssh.bind`. `fleetd_url` and `otlp_url` default to those forwards.
- **Code:** with `code: mirror`, each repo lives on the host as a bare mirror `<code>/.mirror/<repo>.git` plus a checkout `<code>/<repo>` whose `origin` is the mirror. Agents use `origin` as on any host.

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
    # exec, fleetd_url and otlp_url are derived; set them only to override.

sync:
  every: 2m        # default; at least 10s
  repos: [KARMAX]  # default: every repo a task to the host names
```

## Sync

- **Out (canonical → mirror):** this runs on every dispatch to the host, before the brief goes, and every `sync.every`.
  - Each branch goes out as the fresher of `<code>/<repo>`'s local branch and its `origin/` one, along with tags and `refs/fleet/snap/*` and `refs/fleet/rescue/*`.
  - Branches move only by fast-forward, and a tag is only ever created.
  - `refs/heads/fleet/*` never goes out.
- **Back (mirror → canonical):** this runs before an agent's report or `done` reaches anyone, and every `sync.every`.
  - `refs/heads/fleet/*` comes back by fast-forward only. A branch that has diverged, or is checked out in a canonical worktree, is left alone and logged.
  - Snapshot and rescue refs that canonical lacks are created.
- **Staging:** canonical keeps a copy of each mirror's refs under `refs/fleet/mirrors/<host>/`.
- **First use:** an empty host gets its mirror (`git init --bare`), the push, the mirror's HEAD and a clone.
- **Transport:** everything is git over the link. There is no daemon and no rsync.

## Link health

- **Hosts tab:** `/v1/watch` carries `hosts[].link` with `up`, `since`, `err`, `restarts`, `synced` and `sync_err`.
- **Events:** each change emits `fleet.host.link.up` or `fleet.host.link.down`.
- **Reconnect:** fleetd reconnects with backoff from 1s up to 2m. A link that stayed up for a minute starts the backoff over.

## A new host

1. **Account:** create a user for fleetd (e.g. `fleet`) in the `docker` group, with the same uid as the fleet image's user so the checkouts are the agents' own. Put fleetd's public key in its `~/.ssh/authorized_keys`.
2. **Code dir:** create the code dir at the same path as fleetd's `code`, owned by that user.
3. **sshd:** in `/etc/ssh/sshd_config` (or a file in `sshd_config.d`), then reload sshd:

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
4. **Firewall:** the bridge address is reachable from the host's containers only. Keep the host's firewall closed to fleetd's ports on public interfaces.
5. **First connection:** the host key is accepted on first connect (`StrictHostKeyChecking=accept-new`). To pin it, add it to fleetd's `known_hosts` beforehand.
