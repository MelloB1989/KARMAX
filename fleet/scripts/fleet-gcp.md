# fleet-gcp

GCE VMs as fleet hosts: a **runner** (agent containers) or a **build** host (job
containers). `fleet-gcp --help` lists the commands; every one takes `--dry-run`.

## Bring one up

    # runner (uid, gid, code, home come from fleet.yaml unless given)
    fleet/scripts/fleet-gcp up runner runner-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub \
        --ssh-from <orchestrator egress>/32
    # build host: spot, stops itself after 30 minutes with no container
    fleet/scripts/fleet-gcp up build build-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub \
        --ssh-from <orchestrator egress>/32 --spot --idle-stop 30m --type c2d-standard-16 --disk 500
    fleet/scripts/fleet-gcp ssh-config runner-1     # the ~/.ssh/config Host and the fleet.yaml stanza
    fleet/scripts/fleet-gcp ssh-config build-1

Then paste the Host block into the ssh config of the user fleetd runs as, run the
`docker context create` it prints, and add the fleet.yaml stanza. Check with
`docker --context runner-1 ps`.

`up` on a VM that exists only refreshes its metadata (read again at each boot) and starts it
if stopped. `down` asks before deleting unless `--yes`; it refuses a VM fleet-gcp did not make.

## What the VM is

- Debian 12; Docker Engine from Docker's apt repo (daemon: json-file logs 50m x 3, live-restore);
  git, rsync, tmux.
- Account `fleet` (`--user`) with fleet.yaml's `uid`/`gid`, in the `docker` group (that is root on
  the VM: only fleetd's key may log in). `--code` and `--home` exist, owned by it, at the paths
  fleet.yaml says. Build hosts also get `/var/tmp/fleet-jobs` and `/var/cache/fleet-deps`
  (fleet.yaml `job_root`/`cache_dir`; defaults match).
- sshd: key-only, `GatewayPorts clientspecified`, `ClientAliveInterval 30`. fleetd's public key is in
  `/etc/ssh/authorized_keys.d/fleet`, root-owned and outside `home`, which is mounted into agent
  containers.
- Network `fleet-net` (created if missing) with one inbound rule, tcp:22 on tag `fleet-ssh` from
  `--ssh-from` (default anywhere; give the orchestrator's egress address). No other inbound port.
- No service account or scopes: the VM holds no GCP credentials.
- `--idle-stop 30m`: a systemd timer powers the VM off (state TERMINATED, disks kept) when `docker
  ps` has been empty that long; it counts from boot. fleetd starts it again with `fleet-gcp start`.
  It assumes the VM runs fleet containers only.
- `--spot`: SPOT provisioning, termination action STOP. Google can stop it at any time.

## Secrets: what a new runner needs for its agents (no values here)

fleet-gcp passes no Claude token, GitHub token or key, and the startup script reads none. Agents on
a runner get theirs the way every agent does: `fleetctl render` writes each agent's 0600 env file
from `~/.karmax/.env` (the variables named by `agents.<name>.token_env`, `github.token_env`,
`orchestrator`/`karmax` entries and so on) and `fleetctl up` ships it with the compose file over
the docker context. For a new runner:

1. `hosts.<runner>` in fleet.yaml, with `fleetd_url` (and `otlp_url`, `karmax_url`) addresses the
   VM can reach fleetd at; the relay listener (`relay_listen`) must be reachable from the VM, which
   is not on the LAN: use the T9 ssh RemoteForwards or a tunnel.
2. Each agent's `host:` set to it, and its `token_env` present in `~/.karmax/.env`.
3. The fleet image on the VM: `fleetctl image ship <runner> --tag <tag>`.
4. `fleetctl render && fleetctl up`.

For a build host the container image is `compute.image` (default the agents' image), shipped the
same way; jobs carry no agent token.
