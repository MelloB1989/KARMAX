# fleet-gcp

GCE VMs as fleet hosts: a **runner** (agent containers), a **build** host (job
containers) or a **devpods** host (chats in containers of their own, see "A devpods host"). `fleet-gcp --help` lists the commands; every one takes `--dry-run`.

## Bring one up

    # runner (uid, gid, code, home come from fleet.yaml unless given)
    fleet/scripts/fleet-gcp up runner runner-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub \
        --ssh-from <orchestrator egress>/32
    # build host: spot, stops itself after 30 minutes with no container
    fleet/scripts/fleet-gcp up build build-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub \
        --ssh-from <orchestrator egress>/32 --spot --idle-stop 30m --type c2d-standard-16 --disk 500
    fleet/scripts/fleet-gcp ssh-config runner-1     # the fleet.yaml stanza (link: ssh), with the host key
    fleet/scripts/fleet-gcp ssh-config build-1      # the ~/.ssh/config Host, known_hosts line and build_hosts stanza
    fleet/scripts/fleet-gcp hostkey runner-1        # host_key: "ssh-ed25519 AAAA…" again

`up` ends by printing the VM's ed25519 host key in fleet.yaml form (`host_key: "ssh-ed25519 AAAA…"`),
read from the guest attributes the guest agent publishes (`enable-guest-attributes=TRUE`). A runner
uses fleetd's own ssh link and needs no ssh config or docker context:

```yaml
hosts:
  runner-1:
    link: ssh
    code: mirror
    ssh:
      target: fleet@192.0.2.40              # --ssh-user @ the VM's static address
      identity: ~/.ssh/fleetd_ed25519
      mirror_dir: /srv/fleet/mirror         # --mirror-dir
      code_user: fleet-git                  # --code-user
      agent_user: agent                     # --agent-user
      host_key: "ssh-ed25519 AAAA…"         # as up prints it
```

For a build host, paste the Host block and known_hosts line into the ssh config of the user fleetd
runs as, run the `docker context create` it prints, add the stanza (its `host_key` pins the VM; a
build host with neither `host_key` nor `trust_first_use: true` is refused at config load), and check with
`docker --context build-1 ps`.

`--ssh-from` takes IPv4 CIDRs only; find yours with `curl -4 ifconfig.me`. Each VM gets a reserved
static external IPv4 (`fleet-ip-NAME`) so fleetd's ssh config survives stop/start; `--ephemeral-ip`
opts out, and `down` releases it. `fleet-gcp net-down` deletes the ssh rule and `fleet-net` once no
fleet VM is left. `fleet-build-1` (the CI box) is refused by every command.

`--ssh-from` is required when `up` has to create the shared ssh rule; there is no default (anywhere
is only ever what you type). An existing rule is never rewritten or widened by `up`: `--ssh-from` is
ignored with a note, and `--ssh-from-add CIDR[,CIDR]` adds ranges to it.

`up` on a VM that exists refreshes its metadata and reruns the startup script: a stopped VM is
started; a running one needs `--identity FILE` (fleetd's ssh private key) to rerun it over ssh, or
`--restart` to stop and start it. `fleet-gcp reconfigure NAME --identity FILE | --restart` does the same
with the metadata `up` last set and the newest startup script. Over ssh, root comes from the ssh
user's docker group (a privileged container starts the script as a systemd unit on the host), since
the VM allows no other ssh login and gives no one sudo to root; the host key is pinned from the guest
attributes. Each run gets a new `fleet-config-id`, and `up` waits for that run's ready, never an
earlier one's. Users and dirs are made idempotently.

**A VM made before the three users** had the ssh user on the containers' uid. Rerunning the startup
script renames that account (and its group) to `agent`, so running containers and the files under
`code` and `home` keep their owner, ends its ssh sessions, and makes a new `fleet` on a uid of its
own; fleetd's ssh reconnects as it. `down` asks before deleting unless `--yes`; it refuses a VM
fleet-gcp did not make.

## Spot stockouts: machine-type fallback

A spot type can be out of capacity in a zone for hours (`ZONE_RESOURCE_POOL_EXHAUSTED`). Build hosts
therefore carry a list of types, and `start` walks it:

    fleet-gcp start build-1 [--types T1,T2,…] [--ondemand-fallback]
    fleet-gcp up build build-1 --spot --types c2d-standard-8,n2d-standard-8 …

- **Order:** the preferred type first, every time (so a host that fell back goes home once capacity
  returns), then the rest in list order. The VM is stopped, so each switch is `set-machine-type`
  then `start`. It prints the type it landed on.
- **Default list** for a build host (8 vCPU, all x86-64, 32 GB): `c2d-standard-8`, `n2d-standard-8`,
  `n2-standard-8`, `e2-standard-8`, `t2d-standard-8`. `up build` without `--type` or `--types` uses it;
  `--type T` alone means just that type, and a runner has one type. A type the zone does not offer, or
  with under 32 GB (`FLEET_GCP_MIN_MEM_MB`, in MB), is skipped with a note.
- **What counts as out of capacity:** `ZONE_RESOURCE_POOL_EXHAUSTED` (also `_WITH_DETAILS`),
  `STOCKOUT`, "does not have enough resources available", "currently unavailable". Any other error
  stops at once and is printed; nothing else is tried.
- **Labels** on the instance, set by `up`: `fleet-types` (the list, `_`-separated, and
  `c2d-standard-8` written `c2d-8` so five fit in a label) and `fleet-preferred`. `start` with no flag
  reads them; `--types` overrides them for that start (its first type is preferred). Edit them with
  `gcloud compute instances update NAME --zone Z --update-labels fleet-types=c2d-8_e2-8,fleet-preferred=c2d-8`.
  A build host made before this has no labels: it gets the default list, and its current type is
  preferred only if that is not in the list.
- **`--ondemand-fallback`** (off unless passed; spot VMs only): when every type is out, the stopped VM
  is switched to STANDARD provisioning (billed at the full price), the list is walked again, and a
  loud notice says so. It is labelled `fleet-ondemand=true`, and the next `start` puts it back to SPOT
  first. Stop it yourself when the rush is over; `--idle-stop` does so after 30 idle minutes.
- fleetd's `build_hosts.<name>.wake` is `[fleet-gcp, start, NAME, --zone, Z, --project, P]` (what
  `ssh-config` prints), so a wake gets the fallback too; `fleet-gcp` must be on fleetd's PATH, with gcloud auth.

**If all types are out:** `start` exits non-zero naming the types tried. Retry later (the next
`start` begins at the preferred type again), add types (`--types`, or the label; keep 8 vCPUs and 32 GB),
pass `--ondemand-fallback` for a spot host you need now, or `up` a host in another `--zone`.

## What the VM is

- Debian 12; Docker Engine 28.x (a fresh install is pinned and held, matching the fleet image's docker client major; a docker already on the VM is left as it is, with a note if it is not 28.x) from Docker's apt repo (daemon: json-file logs 50m x 3, live-restore);
  git, rsync, tmux.
- Three users, three distinct non-root uids:
  - `fleet` (`--ssh-user`): fleetd's ssh login, in the `docker` group (that is root on the VM: only
    fleetd's key may log in), on a uid of its own (never `--uid`), home `/home/fleet`.
  - `agent` (`--agent-user`): fleet.yaml's `uid`/`gid`, the containers' uid. It owns `--code` and
    `--home` (at the paths fleet.yaml says) and, on build hosts, `/var/tmp/fleet-jobs` and
    `/var/cache/fleet-deps` (fleet.yaml `job_root`/`cache_dir`; defaults match). No sudo, no docker
    group, no login shell, no ssh.
  - `fleet-git` (`--code-user`): a system user with no shell and no groups beyond its own; it owns the
    mirrors.
- `/etc/sudoers.d/fleet` (root, 0440, checked with `visudo -cf`), `env_reset` kept:

      fleet ALL=(fleet-git) NOPASSWD: ALL

  The ssh user stays in the `docker` group (checkout syncs run in a one-shot docker sandbox as the agents' uid), so the agents' image must be on the VM before the first sync. A rerun replaces an older, wider line. The startup script fails unless that is the ssh user's only sudo and the other two have none: a
  `google-sudoers` (or `sudo`, `admin`, `wheel`) membership, or any other grant, fails the boot.
- `/srv/fleet` (root, 0755) and `--mirror-dir` (default `/srv/fleet/mirror`; `fleet-git`, the agents' group, 0750), which
  must be outside `--code` and `--home`. Mirrors from the earlier group-shared layout are removed only
  if empty; any others are left, and `up` prints a note (`fleet/note`) to remove them by hand.
- Project ssh keys are blocked (`block-project-ssh-keys`) and the guest agent is configured not to add
  anyone to `google-sudoers`. A `google-sudoers` group sitting on the wanted gid is moved to a free
  gid; any other holder of the uid or gid fails the boot, and `up` prints the reason (`fleet/error`).
- sshd: key-only, `AllowUsers fleet`, `PermitUserRC no`, `PermitRootLogin no`,
  `GatewayPorts clientspecified`, `ClientAliveInterval 15`, `ClientAliveCountMax 4` (a drop-in read before the main file, so a dead client frees its forwards in about a minute). fleetd's public key is in
  `/etc/ssh/authorized_keys/fleet` (`AuthorizedKeysFile /etc/ssh/authorized_keys/%u`), root:root 0644,
  in no one's home. `gcloud compute ssh` does not get in; use `reconfigure`.
- Network `fleet-net` (created if missing) with one inbound rule, tcp:22 on tag `fleet-ssh` from
  `--ssh-from` (no default; give the orchestrator's egress address). No other inbound port.
- No service account or scopes: the VM holds no GCP credentials.
- `--idle-stop 30m`: a systemd timer powers the VM off (state TERMINATED, disks kept) once it has not
  been busy that long; it counts from boot. fleetd does not start it again: jobs wait in the queue
  (the operator is alerted after `compute.alert_after`, and a job fails after `compute.queue_timeout`)
  until someone runs `fleet-gcp start NAME` (or the wake command below does). Coming (`fleet/agent-01/builder-wake`): a
  `build_hosts.<name>.wake` command fleetd runs to start a stopped build host when a job needs it. Busy is
  any of: a running container (a buildx builder is one); a `buildctl`, `docker-buildx` or `buildkitd`
  process; `/run/fleet-build.lock` held (`flock /run/fleet-build.lock <build>` on the VM); a session
  of the fleet user over ssh, i.e. any command or shell, which includes the `docker` client of a
  `docker build` or `exec` through the ssh context (fleetd's link master alone, or a port forward, is not one).
  It assumes the VM runs fleet work only.
- `--spot`: SPOT provisioning, termination action STOP. Google can stop it at any time.

## A devpods host

    # for 25 devpods at once
    fleet/scripts/fleet-gcp up devpods devpods-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub \
        --ssh-from <orchestrator egress>/32 --types n2d-highmem-8,e2-highmem-8 --devpods 25 --disk 170 --idle-stop 30m
    fleet/scripts/fleet-gcp ssh-config devpods-1    # name, ssh, host_key and wake for fleetd's settings

A VM as above for containers that hold people's own access, with no agents and no jobs: list it under neither `hosts` nor
`build_hosts`. Give it fleetd's key alone. Not spot: a chat is not taken away in the middle. What is different:

- **Network:** a container reaches the internet and nothing else: not the metadata server, no private address, no other
  container, nothing on the host, and no IPv6. The rules (`fleet-devpod-net.service`) hold for every bridge, and docker
  does not start without them. Condition: start every container with `--cap-drop ALL`. They are rules for IP: with
  `NET_RAW` (docker's default) a container can still send its neighbours other frames, such as false ARP. A container on the host's own network (`--network host`) is not held by them: never start one. DNS is
  8.8.8.8 and 1.1.1.1, as a GCE VM's own resolver is the metadata server.
- **Disk:** docker's data is on an xfs file with project quotas (`/var/lib/docker.xfs`, the disk but 20 GB), and every
  container is held to 5 GB. A volume, a bind mount and the container's log are not in that limit. The file does not grow
  with the disk: make the host new for a larger one (below). `--devpods N` says how many devpods the host is for: `up`
  then refuses a `--disk` under 5 GB for each and 45 GB more (the image, its build, the image that devpods still run on,
  the system and the 20 GB beside the file), so `--disk 170` for 25, and the startup script says at every start, as a
  note of `up` and `start`, when docker's file has less than 5 GB for each and 15 GB more.
- **ssh:** each docker command of fleetd is an ssh connection of its own, and after a restart of fleetd all of them come
  at once (about 60 for 25 devpods). sshd's `MaxStartups` is 100:30:200 here, not 10:30:100, which drops a third of
  those past 10 while they sign in.
- **Updates:** Debian's and Docker's containerd and runc by themselves; docker-ce is held; a kernel from the next start.
  So docker-ce gets no security fix until someone lifts the hold, and containerd may come in a new major under it. The
  package lists are renewed at a random time within 12 hours, counted anew at each start, and an idle stop does not wait
  for an update: a host that is up for a few hours at a time can stay behind. Update it by hand now and then.
- **No swap and no service account.** The startup script checks all of this at every start, the 5 GB with
  a container it makes and removes. If any of it does not hold, it stops the containers and docker. A step that fails before
  that check leaves docker as it is, behind the network rules, without which it does not run. In both cases `up` and `start`
  (the wake command) fail with the reason: both wait until the host is ready.
  With `--wake`, as `ssh-config` prints it, `start` ends with "still starting", a success, once 100 seconds from its own
  start have passed, or the start of the VM has ended if that was later, and one more look at the host (3 s and two
  calls of gcloud): when the first type has no room, the start is a failed start, a change of type and a start, each a call
  of gcloud that waits for Google, and fleet-gcp sets no limit of its own on them. Then
  fleetd gives the command 2 minutes, and then asks docker until `wake_timeout`. The account that wakes it needs
  `compute.instances.getGuestAttributes` for that, besides the permissions in `fleet/docs/build-host-wake.md`. Never give it
  `compute.instances.setMetadata`: who may set the startup script is root on the host.
- **Types:** `start` tries the types of the label `fleet-types`, the one of `fleet-preferred` first, every time: a stopped
  host on its second type (n2d-highmem-8 and e2-highmem-8, say) goes back to the first at a start once it has room, with
  `--wake` as without. `start --types` holds for that start only; the next wake reads the labels again. Prefer n2d and
  keep e2 for when n2d has no room: all devpods together use far less memory than their limits, but an e2 machine has a
  balloon driver by which Google takes back part of its memory for a while (`balloon_inflate` in `/proc/vmstat`). A
  type under 32 GB is never chosen, by `up` or `start`: it is skipped with "fleet-gcp: <type> has <n> MB, under 32768 MB
  (FLEET_GCP_MIN_MEM_MB); skipping it", and when no type is left, the command ends with "no capacity in <zone> for any of:
  <types>".
- **`--idle-stop`** counts from the last container's end, so it comes on top of the time after which fleetd ends one.
  A docker that runs and does not answer counts as busy, as nobody sees then what runs in it. After 6 hours of that the
  host stops all the same, and the next `start` says why.

### A larger devpods host

A larger disk alone does not help: `gcloud compute disks resize` grows the disk, Debian grows its root file system at the
next boot, and docker's file stays as it was, so the room goes to the system, not to the devpods. A disk does not shrink
again. A devpods host keeps nothing (a chat's backup goes to its person's machine after each turn), so it is made new
under the same name and address. First set `max` in fleetd's `devpods` settings to what the host is for, and give each devpod `cpu` and `mem_gb` that fit.

Before either way:

- Confirm the host: `fleet-gcp ls --project <project>` shows its name, role and zone. Give that zone as `--zone` to
  every command below (fleet-gcp's own default is asia-south1-a) and that name, so that no other machine is touched.
- Keep fleetd from starting new devpods while the host is away: take `host:` out of `devpods:` in fleet.yaml and restart
  fleetd, which reads it at its start. A chat of a devpod profile then waits, paused, with "this fleet has no devpods now
  (fleet.yaml devpods)". Put `host:` back, and restart fleetd, once the host is ready again.

A larger disk, or another type at the same time (a new host, same name, same address):

1. `fleetctl devpods ls` (an admin) until no devpod runs, or `fleetctl devpods end <login>` for each; then take `host:`
   out of `devpods:` as above.
2. `fleet-gcp stop devpods-1 --zone <zone>`, so that no wake starts it again meanwhile.
3. `gcloud compute instances delete devpods-1 --zone <zone> --project <project> --delete-disks all`. Not `fleet-gcp down`:
   that also gives up the reserved address `fleet-ip-devpods-1`.
4. `fleet-gcp up devpods devpods-1 --project <project> --ssh-key ~/.ssh/fleetd_ed25519.pub --types <types> --disk 170
   --devpods 25 --idle-stop 30m --zone <zone>`: the same address, a new host key.
5. Put the new `host_key` (from `up`, or `fleet-gcp ssh-config devpods-1`) in fleetd's settings, and build the image there
   again: `packaging/fleet/devpod-image --host <user>@<address>`. Then put `host:` back.

Another type alone (the same host, stopped):

1. As 1 and 2 above.
2. `gcloud compute instances update devpods-1 --zone <zone> --project <project> --update-labels
   fleet-types=n2d-highmem-16_e2-highmem-16,fleet-preferred=n2d-highmem-16` (a `-standard-` type is written without
   `standard`, `c2d-8`). Without that a wake puts the old type back.
3. `fleet-gcp start devpods-1 --zone <zone>`: it sets the new type and waits for the check. Then put `host:` back.

The way back is the same steps with the old values: the old `--disk`, `--types` and `--devpods`, or the old labels, and the
old `max`. A disk is never made smaller in place.

## Secrets: what a new runner needs for its agents (no values here)

fleet-gcp passes no Claude token, GitHub token or key, and the startup script reads none. Agents on
a runner get theirs the way every agent does: `fleetctl render` writes each agent's 0600 env file
from `~/.karmax/.env` (the variables named by `agents.<name>.token_env`, `github.token_env`,
`orchestrator`/`karmax` entries and so on) and `fleetctl up` ships it with the compose file over
the host's docker (for `link: ssh`, the socket forwarded over fleetd's link). For a new runner:

1. `hosts.<runner>` in fleet.yaml, as `ssh-config` prints it (`link: ssh`). fleetd's link forwards
   `relay_listen` and `otlp_listen` onto the VM, and derives `exec`, `fleetd_url` and `otlp_url` from
   it: set them only to override. `relay_listen` must be set.
2. Each agent's `host:` set to it, and its `token_env` present in `~/.karmax/.env`.
3. The fleet image on the VM: `fleetctl image ship <runner> --tag <tag>`.
4. `fleetctl render && fleetctl up`.

For a build host the container image is `compute.image` (default the agents' image). `image ship`
takes `hosts` only, so build it there (`DOCKER_CONTEXT=build-1 fleetctl image build`) or copy it with
`docker save <tag> | docker --context build-1 load`; jobs carry no agent token.
