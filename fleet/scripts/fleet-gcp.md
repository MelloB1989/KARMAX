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

`--ssh-from` takes IPv4 CIDRs only; find yours with `curl -4 ifconfig.me`. Each VM gets a reserved
static external IPv4 (`fleet-ip-NAME`) so fleetd's ssh config survives stop/start; `--ephemeral-ip`
opts out, and `down` releases it. `fleet-gcp net-down` deletes the ssh rule and `fleet-net` once no
fleet VM is left. `fleet-build-1` (the CI box) is refused by every command.

`--ssh-from` is required when `up` has to create the shared ssh rule; there is no default (anywhere
is only ever what you type). An existing rule is never rewritten or widened by `up`: `--ssh-from` is
ignored with a note, and `--ssh-from-add CIDR[,CIDR]` adds ranges to it.

`up` on a VM that exists refreshes its metadata (read again at each boot), starts it if stopped, and
waits for ready like a create (after a restart, for the new boot's ready, not the last one's). `down` asks before deleting unless `--yes`; it refuses a VM fleet-gcp did not make.

## What the VM is

- Debian 12; Docker Engine 28.x (pinned and held, matching the fleet image's docker client major) from Docker's apt repo (daemon: json-file logs 50m x 3, live-restore);
  git, rsync, tmux.
- Account `fleet` (`--user`) with fleet.yaml's `uid`/`gid`, in the `docker` group (that is root on
  the VM: only fleetd's key may log in). `--code` and `--home` exist, owned by it, at the paths
  fleet.yaml says. Build hosts also get `/var/tmp/fleet-jobs` and `/var/cache/fleet-deps`
  (fleet.yaml `job_root`/`cache_dir`; defaults match).
- Project ssh keys are blocked (`block-project-ssh-keys`), the guest agent is configured not to add
  anyone to `google-sudoers`, and the startup script fails if the fleet account has sudo. A
  `google-sudoers` group sitting on the wanted gid is moved to a free gid; any other holder of the
  uid or gid fails the boot, and `up` prints the reason (`fleet/error`).
- sshd: key-only, `GatewayPorts clientspecified`, `ClientAliveInterval 30`. fleetd's public key is in
  `/etc/ssh/authorized_keys.d/fleet`, root-owned and outside `home`, which is mounted into agent
  containers.
- Network `fleet-net` (created if missing) with one inbound rule, tcp:22 on tag `fleet-ssh` from
  `--ssh-from` (no default; give the orchestrator's egress address). No other inbound port.
- No service account or scopes: the VM holds no GCP credentials.
- `--idle-stop 30m`: a systemd timer powers the VM off (state TERMINATED, disks kept) once it has not
  been busy that long; it counts from boot. fleetd starts it again with `fleet-gcp start`. Busy is
  any of: a running container (a buildx builder is one); a `buildctl`, `docker-buildx` or `buildkitd`
  process; `/run/fleet-build.lock` held (`flock /run/fleet-build.lock <build>` on the VM); a session
  of the fleet user over ssh, i.e. any command or shell, which includes the `docker` client of a
  `docker build` or `exec` through the ssh context (fleetd's link master alone, or a port forward, is not one).
  It assumes the VM runs fleet work only.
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
