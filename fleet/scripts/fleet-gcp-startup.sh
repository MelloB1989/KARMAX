#!/usr/bin/env bash
# fleet-gcp-startup.sh — the GCE startup script fleet-gcp installs. It runs as root at every
# boot (and on `fleet-gcp reconfigure`) and is idempotent. Its parameters are instance metadata
# (fleet-role, fleet-uid, fleet-gid, fleet-ssh-user, fleet-agent-user, fleet-code-user,
# fleet-mirror-dir, fleet-code, fleet-home, fleet-cache-dir, fleet-job-root, fleet-idle-stop,
# fleet-ssh-key, fleet-config-id; the user and mirror keys default, fleet-user being the old name of
# fleet-ssh-user); it reads no secrets and writes none. It reports
# fleet/at=<when this run began, UTC> and fleet/config=<fleet-config-id>, then fleet/ready=ok|failed, as guest attributes, which `fleet-gcp up`
# waits for; on failure fleet/error holds the reason, and fleet/note anything left for a person.
set -eEuo pipefail

md_url=http://metadata.google.internal/computeMetadata/v1
md() { curl -fsS -H 'Metadata-Flavor: Google' "$md_url/instance/attributes/$1" 2>/dev/null || true; }
report_to() { curl -fsS -X PUT --data "${2:0:1000}" -H 'Metadata-Flavor: Google' "$md_url/instance/guest-attributes/fleet/$1" >/dev/null 2>&1 || true; }
report() { report_to ready "$1"; }
log() { echo "fleet-gcp-startup: $*"; }
on_fail=: # what a failure does before it is reported: a devpods host's check sets it
failed_line=''
die() { log "$*" >&2; trap - ERR; "$on_fail"; report_to error "$*"; report failed; exit 1; }
trap 'failed_line=$LINENO; "$on_fail"; report_to error "a command failed in line $failed_line of the startup script"; report failed' ERR
report_to boot "$(cat /proc/sys/kernel/random/boot_id 2>/dev/null || true)"
report provisioning
report_to at "$(date -u +%Y-%m-%dT%H:%M:%S)" # after provisioning: who sees it does not see an older ready
report_to config "$(md fleet-config-id)"
report_to stopped "" # why the VM stopped itself last time: start has shown it
notes=''
note() { log "note: $*"; notes+="$*; "; }

role=$(md fleet-role)
uid=$(md fleet-uid)
gid=$(md fleet-gid)
# A VM made before the three users has fleet-user (the ssh login) and none of the rest.
user=$(md fleet-ssh-user); [ -n "$user" ] || user=$(md fleet-user); : "${user:=fleet}"
agent=$(md fleet-agent-user); : "${agent:=agent}"
git_user=$(md fleet-code-user); : "${git_user:=fleet-git}"
mirror_dir=$(md fleet-mirror-dir); : "${mirror_dir:=/srv/fleet/mirror}"
code=$(md fleet-code)
home=$(md fleet-home)
cache_dir=$(md fleet-cache-dir)
job_root=$(md fleet-job-root)
idle_stop=$(md fleet-idle-stop)
ssh_key=$(md fleet-ssh-key)
devpods=$(md fleet-devpods) # how many devpods this host is for; none: not checked

case $role in runner | build | devpods) ;; *) die "fleet-role is runner, build or devpods, not '$role'" ;; esac
[[ $devpods =~ ^([1-9][0-9]{0,2})?$ ]] || die "fleet-devpods is a number from 1 to 999, not '$devpods'"
[[ $uid =~ ^[0-9]+$ && $uid -ge 1000 ]] || die "fleet-uid must be a number of 1000 or more"
[[ $gid =~ ^[0-9]+$ && $gid -ge 1000 ]] || die "fleet-gid must be a number of 1000 or more"
for u in "$user" "$agent" "$git_user"; do
  [[ $u =~ ^[a-z_][a-z0-9_-]{0,30}$ ]] || die "'$u' is not a valid account name"
done
[[ $user != "$agent" && $user != "$git_user" && $agent != "$git_user" ]] || die "the ssh, agent and code users must differ"
for p in "$code" "$home" "$mirror_dir"; do [[ $p =~ ^/[A-Za-z0-9._/-]+$ && $p != *..* ]] || die "fleet-code, fleet-home and fleet-mirror-dir are absolute paths"; done
for p in "$code" "$home"; do
  [[ $mirror_dir/ != "$p"/* && $p/ != "$mirror_dir"/* ]] || die "fleet-mirror-dir must be outside fleet-code and fleet-home"
done
ssh_home=/home/$user
for p in "$code" "$home"; do [[ $ssh_home/ != "$p"/* && $p/ != "$ssh_home"/* ]] || die "$ssh_home (the ssh user's home) must be outside fleet-code and fleet-home"; done
[[ ${idle_stop:-0} =~ ^[0-9]+$ ]] || die "fleet-idle-stop is a number of seconds"
case $ssh_key in ssh-* | ecdsa-* | sk-*) ;; *) die "fleet-ssh-key is not an ssh public key" ;; esac

export DEBIAN_FRONTEND=noninteractive
docker_major=28

# A devpods host: docker's data on an xfs file with project quotas, the one way docker holds a
# container to a size. The file takes the disk but 20 GB, at once, so neither side fills the other.
# Docker does not start without the mount.
devpod_disk() {
  local img=/var/lib/docker.xfs dir=/var/lib/docker drop=/etc/systemd/system/docker.service.d gb
  if [ ! -e "$img" ]; then
    [ ! -d "$dir/overlay2" ] || die "docker has data in $dir already: a devpods host is made new"
    apt-get update -qq
    apt-get install -y -qq --no-install-recommends xfsprogs
    rm -f "$img.new" # first: one that a restart left takes the space counted next
    gb=$(($(df --output=avail -BG /var/lib | tail -n 1 | tr -dc 0-9) - 20))
    [ "$gb" -ge 20 ] || die "the disk is too small for a devpods host"
    fallocate -l "${gb}G" "$img.new"
    chmod 0600 "$img.new"
    mkfs.xfs -q "$img.new"
    mv "$img.new" "$img"
  fi
  grep -q "^$img " /etc/fstab || echo "$img $dir xfs loop,pquota,nofail 0 0" >>/etc/fstab
  install -d -o root -g root -m 0755 "$drop"
  printf '[Unit]\nRequiresMountsFor=%s\n' "$dir" >"$drop/10-fleet-disk.conf"
  systemctl daemon-reload
  install -d -o root -g root -m 0710 "$dir"
  # By its unit: with nofail nothing waits for it at boot, and a second mount beside that one fails.
  systemctl start var-lib-docker.mount
  # At every start: the file was made once, as large as the disk was then, and does not grow with it.
  gb=$(df --output=size -BG "$dir" | tail -n 1 | tr -dc 0-9)
  [ -z "$devpods" ] || [ "${gb:-0}" -ge $((devpods * 5 + 15)) ] ||
    note "docker's disk has ${gb} GB, and $devpods devpods of 5 GB with the image and its build need $((devpods * 5 + 15)) GB: a devpod that cannot write fails; a larger disk alone does not help, see fleet-gcp.md, A larger devpods host"
}

# What a restart in the middle of an install left half done is finished first: apt does nothing
# before that. Updates that run at boot hold dpkg's lock, so it is tried for two minutes.
dpkg_mend() {
  local i
  for ((i = 0; i < 12; i++)); do
    [ -n "$(dpkg --audit 2>&1 || true)" ] || [ -n "$(ls -A /var/lib/dpkg/updates)" ] || return 0
    ! dpkg --configure -a </dev/null || return 0
    sleep "${FLEET_MEND_POLL:-10}"
  done
  log "dpkg --configure -a fails: going on, apt says what is wrong"
}

# Docker Engine from Docker's own apt repo, plus the tools fleetd's ssh side uses.
install_packages() {
  local missing=() have part=/var/lib/fleet-docker-install # there while docker's install is not over
  for p in ca-certificates curl gnupg git rsync sudo tmux; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
  if [ ${#missing[@]} -gt 0 ]; then
    apt-get update -qq
    apt-get install -y -qq "${missing[@]}"
  fi
  if [ -e "$part" ] || ! command -v docker >/dev/null 2>&1; then
    : >"$part"
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
    # shellcheck disable=SC1091
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
      >/etc/apt/sources.list.d/docker.list
    apt-get update -qq
    # Pinned to the fleet image's docker client major (28.x): a newer daemon than the client
    # is supported, but the pair is what was tested. Held, so unattended upgrades keep it.
    # Only a fresh install is pinned: a docker already there is left as it is.
    # awk reads to the end (no exit): an early exit would SIGPIPE apt-cache and fail the pipeline under pipefail.
    ver=$(apt-cache madison docker-ce | awk -v m="$docker_major" '!v && $3 ~ "^5:"m"\\." {v = $3} END {if (v) print v}')
    [ -n "$ver" ] || die "no docker-ce $docker_major.x in Docker's apt repo"
    apt-get install -y -qq "docker-ce=$ver" "docker-ce-cli=$ver" containerd.io docker-buildx-plugin docker-compose-plugin
    apt-mark hold docker-ce docker-ce-cli >/dev/null
    rm -f "$part"
  fi
  have=$(dpkg-query -W -f '${Version}' docker-ce 2>/dev/null || true)
  [ -z "$have" ] || [[ $have == 5:$docker_major.* ]] || note "docker-ce is ${have#5:}, not $docker_major.x: it was installed before the pin and is left as it is"
}

# The daemon: rotated logs, and containers that outlive a daemon restart.
docker_daemon() {
  local want cur=/etc/docker/daemon.json
  want=$(cat <<'JSON'
{
  "log-driver": "json-file",
  "log-opts": { "max-size": "50m", "max-file": "3" },
  "live-restore": true
}
JSON
)
  # A devpod may not reach the metadata server, which is also a GCE VM's resolver: public ones
  # instead. Every container is held to 5 GB.
  [ "$role" != devpods ] || want=${want/'"live-restore": true'/'"live-restore": true,
  "dns": ["8.8.8.8", "1.1.1.1"],
  "storage-driver": "overlay2",
  "storage-opts": ["overlay2.size=5G"]'}
  install -m 0755 -d /etc/docker
  if [ "$(cat "$cur" 2>/dev/null || true)" != "$want" ]; then
    printf '%s\n' "$want" >"$cur"
    systemctl restart docker
  fi
  systemctl enable --now docker >/dev/null 2>&1
}

guest_agent_config() {
  local cfg=/etc/default/instance_configs.cfg want
  want=$(cat <<'CFG'
[Accounts]
gpasswd_add_cmd = /bin/true
CFG
)
  if [ "$(cat "$cfg" 2>/dev/null || true)" != "$want" ]; then
    printf '%s\n' "$want" >"$cfg"
    systemctl try-restart google-guest-agent >/dev/null 2>&1 || true
  fi
}

# The Google guest agent grants sudo through the google-sudoers group; none of the three users may
# be in it, or in any other sudo group.
no_sudo_groups() {
  local g u
  for g in google-sudoers sudo admin wheel; do
    for u in "$user" "$agent" "$git_user"; do
      if [[ ,$(getent group "$g" | cut -d: -f4), == *",$u,"* ]]; then gpasswd -d "$u" "$g" >/dev/null; fi
    done
  done
}

# The agents' account: the containers' uid and gid, owning code and home. No sudo, no docker
# group, no login. A host set up before the three users had the ssh user on this uid: it is
# renamed (running containers keep their uid), and its ssh sessions are ended.
agent_user() {
  local g members owner
  if ! id "$agent" >/dev/null 2>&1 && id "$user" >/dev/null 2>&1 && [ "$(id -u "$user")" = "$uid" ]; then
    log "renaming $user (uid $uid, the containers' uid) to $agent; $user gets a uid of its own"
    usermod -l "$agent" "$user"
    if [ "$(getent group "$gid" | cut -d: -f1)" = "$user" ]; then groupmod -n "$agent" "$user"; fi
    pkill -x -u "$uid" sshd || true
  fi
  g=$(getent group "$gid" | cut -d: -f1 || true)
  if [ "$g" = google-sudoers ]; then
    members=$(getent group "$g" | cut -d: -f4)
    [ -z "$members" ] || die "gid $gid is google-sudoers, which has members ($members); give fleet.yaml another gid"
    local free=60000
    while getent group "$free" >/dev/null; do free=$((free + 1)); done
    groupmod -g "$free" google-sudoers
    g=''
  fi
  if [ -n "$g" ] && [ "$g" != "$agent" ]; then die "gid $gid belongs to group $g; give fleet.yaml another gid"; fi
  [ -n "$g" ] || groupadd -g "$gid" "$agent"
  if id "$agent" >/dev/null 2>&1; then
    [ "$(id -u "$agent")" = "$uid" ] || die "$agent exists with uid $(id -u "$agent"), not $uid"
    usermod -g "$gid" -G '' -d "$home" -s /usr/sbin/nologin "$agent"
  else
    owner=$(getent passwd "$uid" | cut -d: -f1 || true)
    [ -z "$owner" ] || die "uid $uid belongs to another account ($owner)"
    useradd -u "$uid" -g "$gid" -d "$home" -M -s /usr/sbin/nologin "$agent"
  fi
  install -d -o "$uid" -g "$gid" -m 0755 "$code"
  install -d -o "$uid" -g "$gid" -m 0755 "$home"
  if [ "$role" = build ]; then
    install -d -o "$uid" -g "$gid" -m 0755 "${job_root:-/var/tmp/fleet-jobs}"
    install -d -o "$uid" -g "$gid" -m 0755 "${cache_dir:-/var/cache/fleet-deps}"
  fi
}

# The account fleetd logs in as, on a uid of its own. The docker group is root on this machine,
# so this account is for fleetd and nothing else.
ssh_user() {
  getent group "$user" >/dev/null || groupadd "$user"
  if id "$user" >/dev/null 2>&1; then
    usermod -g "$user" -G docker -d "$ssh_home" -s /bin/bash "$user"
  else
    useradd -g "$user" -G docker -d "$ssh_home" -M -s /bin/bash "$user"
  fi
  [ "$(id -u "$user")" != "$uid" ] || die "$user has the containers' uid $uid"
  install -d -o "$user" -g "$user" -m 0700 "$ssh_home"
}

# The mirrors' owner: a system account with no shell and no groups beyond its own.
code_user() {
  if id "$git_user" >/dev/null 2>&1; then
    usermod -G '' -s /usr/sbin/nologin "$git_user"
  else
    useradd --system --user-group -M -d /nonexistent -s /usr/sbin/nologin "$git_user"
  fi
  [[ ! $(id -u "$git_user") =~ ^(0|$uid)$ ]] || die "$git_user must have a uid of its own"
}

# The ssh user may act as the code user only (the agents' uid runs in docker sandboxes), nothing as root.
sudoers() {
  local f=/etc/sudoers.d/fleet tmp
  tmp=$(mktemp)
  printf '%s ALL=(%s) NOPASSWD: ALL\n' "$user" "$git_user" >"$tmp"
  visudo -cqf "$tmp" || { rm -f "$tmp"; die "visudo rejected $f"; }
  cmp -s "$tmp" "$f" || install -o root -g root -m 0440 "$tmp" "$f"
  chmod 0440 "$f"
  rm -f "$tmp"
}

# /srv/fleet and the mirrors' dir, which only the code user writes and, besides it, only the agents'
# group enters: a chat with an agent runs on no host whose mirrors its own user can open. Mirrors left by the earlier
# group-shared layout are removed when empty and otherwise reported, never deleted.
mirror_dirs() {
  local d parent
  parent=$(dirname "$mirror_dir")
  install -d -o root -g root -m 0755 /srv/fleet
  [ -d "$parent" ] || install -d -o root -g root -m 0755 "$parent"
  [[ $(stat -c %U "$parent") = root && -z $(find "$parent" -maxdepth 0 -perm /022) ]] ||
    die "$parent (above fleet-mirror-dir) must be root's and not writable by others"
  if [ -d "$mirror_dir" ] && [ "$(stat -c %U "$mirror_dir")" != "$git_user" ]; then
    for d in "$mirror_dir"/*.git; do
      [ -d "$d" ] || continue
      rmdir "$d" 2>/dev/null || note "$d is left from the group-shared mirrors; fleetd refuses it: remove it by hand"
    done
  fi
  [ -d "$mirror_dir" ] || mkdir -m 0700 "$mirror_dir"
  chown "$git_user:$gid" "$mirror_dir" # before the mode: running agents keep their way in
  chmod g-s "$mirror_dir"
  chmod 0750 "$mirror_dir"
}

# sshd keeps the first value it reads of a setting: the main config's Include of the drop-ins goes
# before any setting, or the image's own (ClientAliveInterval 420 on GCE) beat fleet's.
sshd_include_first() {
  local main=$1 inc='Include /etc/ssh/sshd_config.d/*.conf' first tmp
  first=$(grep -m1 -Ev '^[[:space:]]*(#|$)' "$main" || true)
  [ "$first" != "$inc" ] || return 0
  tmp=$(mktemp)
  { printf '%s\n' "$inc"; awk -v inc="$inc" '$0 == inc { $0 = "# moved to the top by fleet-gcp-startup.sh: " $0 } 1' "$main"; } >"$tmp"
  cat "$tmp" >"$main"
  rm -f "$tmp"
}

devpods_starts=100:30:200 # sshd's MaxStartups on a devpods host; see sshd_config

# Key-only ssh, for the ssh user only. The key lives in a root-owned file, not in a home: no
# account may add a key that reaches the docker group. A client gone without closing (fleetd's
# link master) is dropped within a minute, freeing the ports it forwarded.
sshd_config() {
  local keys=/etc/ssh/authorized_keys drop=/etc/ssh/sshd_config.d/00-fleet.conf tmp got
  install -d -o root -g root -m 0755 "$keys"
  printf '%s\n' "$ssh_key" >"$keys/$user"
  chown root:root "$keys/$user"
  chmod 0644 "$keys/$user"
  rm -rf /etc/ssh/authorized_keys.d
  tmp=$(mktemp)
  cat >"$tmp" <<CONF
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
PermitRootLogin no
PermitUserRC no
AllowUsers $user
AuthorizedKeysFile $keys/%u
GatewayPorts clientspecified
ClientAliveInterval 15
ClientAliveCountMax 4
CONF
  # A devpods host: every docker command of fleetd is an ssh connection of its own (docker's ssh
  # link shares none), and after a restart of fleetd 25 devpods' links and their execs come at one
  # moment, some 60. sshd's default MaxStartups 10:30:100 drops 30% of those past 10 while they
  # sign in. MaxSessions counts within one connection, so it stays.
  [ "$role" != devpods ] || echo "MaxStartups $devpods_starts" >>"$tmp"
  rm -f /etc/ssh/sshd_config.d/10-fleet.conf # its old name, which sorted after the image's drop-ins
  cp /etc/ssh/sshd_config "$tmp.main"
  sshd_include_first /etc/ssh/sshd_config
  if ! cmp -s "$tmp" "$drop" || ! cmp -s "$tmp.main" /etc/ssh/sshd_config; then
    install -d -m 0755 /etc/ssh/sshd_config.d
    install -m 0644 "$tmp" "$drop"
    if ! sshd -t; then
      cat "$tmp.main" >/etc/ssh/sshd_config
      rm -f "$drop" "$tmp" "$tmp.main"
      die "sshd rejected its config; removed $drop"
    fi
    systemctl reload ssh
  fi
  rm -f "$tmp" "$tmp.main"
  got=$(sshd -T 2>&1 | grep -E '^clientalive(interval|countmax) ' | sort | tr '\n' ' ' || true)
  [ "$got" = "clientalivecountmax 4 clientaliveinterval 15 " ] || die "sshd does not use fleet's ClientAlive settings: ${got:-none}"
  if [ "$role" = devpods ]; then
    got=$(sshd -T 2>&1 | grep -E '^maxstartups ' || true)
    [ "$got" = "maxstartups $devpods_starts" ] || die "sshd does not use fleet's MaxStartups: ${got:-none}"
  fi
}

# Stops the VM (a guest shutdown leaves it TERMINATED, disks kept) once it has not been busy
# for fleet-idle-stop seconds. Busy is any of: a running container (a buildx builder is one);
# on a devpods host a docker that runs and does not answer, for 6 hours at most: then fleet/stopped
# says so, which the next start shows, and the VM stops;
# a build process (buildctl, docker-buildx, buildkitd); the lock /run/fleet-build.lock held
# (flock it around a build); a session of the fleet user over ssh (a command, such as docker's
# dial-stdio for a `docker build` or exec, or a shell; a bare link master or port forward is not
# one). The timer starts at boot, so a VM fleetd just started gets the whole interval.
idle_stop_timer() {
  local bin=/usr/local/sbin/fleet-idle-stop unit=/etc/systemd/system/fleet-idle-stop
  if [ "${idle_stop:-0}" -eq 0 ]; then
    systemctl disable --now fleet-idle-stop.timer >/dev/null 2>&1 || true
    rm -f "$bin" "$unit.service" "$unit.timer"
    return
  fi
  cat >"$bin" <<SCRIPT
#!/bin/sh
# installed by fleet-gcp-startup.sh
stamp=/run/fleet-idle-stop.busy
now=\$(date +%s)
failing=/run/fleet-idle-stop.failing # since when docker does not answer
[ -e "\$stamp" ] || echo "\$now" >"\$stamp"
stop() {
  logger -t fleet-idle-stop "\$1; stopping"
  systemctl poweroff
  exit 0
}
busy() {
  if ids=\$(timeout -k 5 30 docker ps -q 2>/dev/null); then
    rm -f "\$failing"
    [ -z "\$ids" ] || return 0
  # Nobody knows what runs in a devpods host's docker that fails, unless it is stopped and no container outlived it.
  elif [ $role = devpods ] && { systemctl is-active --quiet docker || pgrep -x containerd-shim >/dev/null; }; then
    [ -e "\$failing" ] || echo "\$now" >"\$failing"
    [ \$((now - \$(cat "\$failing"))) -ge 21600 ] || return 0
    curl -fsS -m 10 -X PUT --data "\$(date -u +%Y-%m-%dT%H:%M:%SZ): docker had not answered for 6 hours" -H 'Metadata-Flavor: Google' \
      $md_url/instance/guest-attributes/fleet/stopped >/dev/null 2>&1 || true
    stop "docker has not answered for 6 hours"
  else rm -f "\$failing"; fi
  ! pgrep -x 'buildctl|docker-buildx|buildkitd' >/dev/null || return 0
  [ ! -e /run/fleet-build.lock ] || flock -n /run/fleet-build.lock true || return 0
  ! pgrep -f '^sshd: $user@' >/dev/null || return 0
  return 1
}
if busy; then echo "\$now" >"\$stamp"; exit 0; fi
[ \$((now - \$(cat "\$stamp"))) -ge $idle_stop ] || exit 0
stop "not busy for $idle_stop s"
SCRIPT
  chmod 0755 "$bin"
  cat >"$unit.service" <<UNIT
[Unit]
Description=Stop this VM when no fleet container has run for a while
[Service]
Type=oneshot
ExecStart=$bin
UNIT
  cat >"$unit.timer" <<UNIT
[Unit]
Description=fleet idle-stop check
[Timer]
OnBootSec=2min
OnUnitActiveSec=1min
[Install]
WantedBy=timers.target
UNIT
  systemctl daemon-reload
  systemctl enable --now fleet-idle-stop.timer >/dev/null 2>&1
}

# A devpods host: what comes from a container (from any interface but lo and the VM's own) reaches
# the internet and nothing else: not the metadata server, no private address, no other container,
# nothing on this host. docker.service requires the unit, so no devpod runs without the rules.
# IPv6 is closed to them altogether. What one bridge passes between its own ports is dropped whatever
# its address (a broadcast, a neighbour's MAC), in mangle: docker puts its own accepts first in filter.
devpod_net() {
  local bin=/usr/local/sbin/fleet-devpod-net unit=/etc/systemd/system/fleet-devpod-net.service tmp
  tmp=$(mktemp -d)
  cat >"$tmp/bin" <<SCRIPT
#!/bin/sh
# installed by fleet-gcp-startup.sh; running it twice changes nothing
set -eu
nic=\$(ip -4 route show default | awk '{for (i = 1; i < NF; i++) if (\$i == "dev") {print \$(i + 1); exit}}')
[ -n "\$nic" ]
# Traffic between containers of one bridge passes these rules too.
modprobe br_netfilter
echo 1 >/proc/sys/net/bridge/bridge-nf-call-iptables
echo 1 >/proc/sys/net/bridge/bridge-nf-call-ip6tables
# Each table is loaded in one step: a chain that is in use is never empty or half full.
iptables-restore -w --noflush <<RULES
*raw
:FLEET-DEVPODS-RAW - [0:0]
-A FLEET-DEVPODS-RAW -i lo -j RETURN
-A FLEET-DEVPODS-RAW -i \$nic -j RETURN
-A FLEET-DEVPODS-RAW -m addrtype --dst-type LOCAL -j RETURN
-A FLEET-DEVPODS-RAW -d 0.0.0.0/8 -j DROP
-A FLEET-DEVPODS-RAW -d 10.0.0.0/8 -j DROP
-A FLEET-DEVPODS-RAW -d 100.64.0.0/10 -j DROP
-A FLEET-DEVPODS-RAW -d 169.254.0.0/16 -j DROP
-A FLEET-DEVPODS-RAW -d 172.16.0.0/12 -j DROP
-A FLEET-DEVPODS-RAW -d 192.168.0.0/16 -j DROP
COMMIT
*mangle
:FLEET-DEVPODS-BRIDGE - [0:0]
-A FLEET-DEVPODS-BRIDGE -m physdev --physdev-is-bridged -j DROP
COMMIT
*filter
:FLEET-DEVPODS-IN - [0:0]
-A FLEET-DEVPODS-IN -i lo -j RETURN
-A FLEET-DEVPODS-IN -i \$nic -j RETURN
-A FLEET-DEVPODS-IN -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
-A FLEET-DEVPODS-IN -j DROP
COMMIT
RULES
ip6tables-restore -w --noflush <<RULES
*raw
:FLEET-DEVPODS-RAW - [0:0]
-A FLEET-DEVPODS-RAW -i lo -j RETURN
-A FLEET-DEVPODS-RAW -i \$nic -j RETURN
-A FLEET-DEVPODS-RAW -j DROP
COMMIT
RULES
jump() { "\$1" -w -t "\$2" -C "\$3" -j "\$4" 2>/dev/null || "\$1" -w -t "\$2" -I "\$3" 1 -j "\$4"; }
jump iptables raw PREROUTING FLEET-DEVPODS-RAW
jump iptables mangle FORWARD FLEET-DEVPODS-BRIDGE
jump iptables filter INPUT FLEET-DEVPODS-IN
jump ip6tables raw PREROUTING FLEET-DEVPODS-RAW
SCRIPT
  cat >"$tmp/unit" <<UNIT
[Unit]
Description=What this host's devpods may reach
Wants=network-online.target
After=network-online.target
Before=docker.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=$bin
[Install]
RequiredBy=docker.service
UNIT
  # only when something changed: a restart of the unit restarts docker with it
  if ! cmp -s "$tmp/bin" "$bin" || ! cmp -s "$tmp/unit" "$unit" || ! systemctl is-active --quiet fleet-devpod-net; then
    install -m 0755 "$tmp/bin" "$bin"
    install -m 0644 "$tmp/unit" "$unit"
    systemctl daemon-reload
    systemctl enable fleet-devpod-net >/dev/null 2>&1
    systemctl restart fleet-devpod-net
    systemctl start docker
  fi
  rm -rf "$tmp"
}

# A devpods host: Debian's security updates and Docker's containerd and runc by themselves
# (docker-ce is held); a new kernel is used from the next start. No swap: what a devpod has in
# memory never gets to the disk.
devpod_host() {
  # At every start, and before the updates may touch Docker's packages: a restart in the middle of
  # the install leaves docker there and not held.
  apt-mark hold docker-ce docker-ce-cli >/dev/null
  dpkg -s unattended-upgrades >/dev/null 2>&1 || apt-get -o DPkg::Lock::Timeout=120 install -y -qq --no-install-recommends unattended-upgrades
  cat >/etc/apt/apt.conf.d/52fleet <<'CONF'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
Unattended-Upgrade::Origins-Pattern { "origin=Docker"; };
CONF
  systemctl enable --now apt-daily.timer apt-daily-upgrade.timer >/dev/null 2>&1
  swapoff -a
  sed -i -E '/^[^#]\S*\s+\S+\s+swap\s/d' /etc/fstab
}

# A devpods host that fails its check runs no devpod: the containers are stopped first, as they
# would outlive docker (live-restore).
devpod_close() {
  local ids
  ids=$(timeout 30 docker ps -q 2>/dev/null) || true
  # shellcheck disable=SC2086 # one word an id
  [ -z "$ids" ] || timeout 90 docker stop -t 10 $ids >/dev/null 2>&1 || true
  systemctl stop docker.socket docker.service >/dev/null 2>&1 || true
}

# The 5 GB in force, not only asked for: a container that is made, never started, and filled from here.
devpod_quota_check() {
  local n=fleet-quota-check dir size filled=no
  docker rm -f "$n" >/dev/null 2>&1 || true # one that a restart left
  tar -cf - -T /dev/null | docker import - "$n" >/dev/null || die "docker cannot make the image of the quota check"
  docker create --name "$n" --network none "$n" /none >/dev/null || die "docker cannot make the container of the quota check"
  dir=$(docker inspect -f '{{.GraphDriver.Data.UpperDir}}' "$n")
  [ -d "$dir" ] || die "the quota check's container has no directory"
  # On a directory with a project quota in force, df shows the quota as the size.
  size=$(df --output=size -B1 "$dir" | tail -n 1 | tr -dc 0-9)
  if fallocate -l 6G "$dir/fill" 2>/dev/null; then filled=yes; fi
  docker rm -f "$n" >/dev/null
  docker rmi "$n" >/dev/null
  [ "${size:-0}" -gt 0 ] && [ "$size" -le $((5 << 30)) ] && [ "$filled" = no ] || die "a container is not held to 5 GB"
}

# Fails the boot of a devpods host that is not closed: fleet/ready is ok only when all of it holds.
devpod_final_check() {
  local got p
  [ -z "$(swapon --show --noheadings)" ] || die "swap is on"
  [[ $(findmnt -no FSTYPE,OPTIONS /var/lib/docker) == xfs*prjquota* ]] || die "docker's data is not on xfs with project quotas"
  systemctl is-active --quiet fleet-devpod-net || die "fleet-devpod-net is not active"
  got=$(systemctl show -p Requires --value docker)
  [[ $got == *fleet-devpod-net.service* && $got == *var-lib-docker.mount* ]] || die "docker would start without the devpods' rules or disk"
  iptables -w -t raw -C PREROUTING -j FLEET-DEVPODS-RAW || die "the devpods' rules are not in use"
  iptables -w -t raw -C FLEET-DEVPODS-RAW -d 169.254.0.0/16 -j DROP || die "the metadata server is not closed to devpods"
  iptables -w -t mangle -C FORWARD -j FLEET-DEVPODS-BRIDGE || die "devpods of one bridge are not closed to each other"
  iptables -w -t mangle -C FLEET-DEVPODS-BRIDGE -m physdev --physdev-is-bridged -j DROP || die "devpods of one bridge are not closed to each other"
  iptables -w -C INPUT -j FLEET-DEVPODS-IN || die "this host is not closed to devpods"
  ip6tables -w -t raw -C PREROUTING -j FLEET-DEVPODS-RAW || die "IPv6 is not closed to devpods"
  ip6tables -w -t raw -C FLEET-DEVPODS-RAW -j DROP || die "IPv6 is not closed to devpods"
  for p in iptables ip6tables; do
    [ "$(cat "/proc/sys/net/bridge/bridge-nf-call-$p")" = 1 ] || die "bridged traffic does not pass $p"
  done
  systemctl is-active --quiet docker || die "docker does not run"
  devpod_quota_check
  got=$(apt-mark showhold)
  for p in docker-ce docker-ce-cli; do grep -qx "$p" <<<"$got" || die "$p is not held"; done
  systemctl is-enabled --quiet apt-daily-upgrade.timer || die "automatic updates are off"
  got=$(curl -fsS -H 'Metadata-Flavor: Google' "$md_url/instance/service-accounts/" 2>/dev/null || true)
  [ -z "$got" ] || die "this VM has a service account; a devpods host has none"
}

# Fails the boot unless the ssh user's only sudo is the sudoers line above, and the other two
# have none: no sudo group, no other grant, env_reset kept.
sudo_final_check() {
  local g u want got
  for u in "$user" "$agent" "$git_user"; do
    for g in google-sudoers sudo admin wheel; do
      [[ " $(id -nG "$u") " != *" $g "* ]] || die "$u is in group $g"
    done
  done
  for u in "$agent" "$git_user"; do
    [[ " $(id -nG "$u") " != *" docker "* ]] || die "$u is in group docker"
    [[ $(sudo -n -l -U "$u" 2>&1 || true) != *"may run the following"* ]] || die "$u has sudo"
  done
  want="$user ALL=($git_user) NOPASSWD: ALL"
  [ "$(cat /etc/sudoers.d/fleet)" = "$want" ] || die "/etc/sudoers.d/fleet is not: $want"
  [ "$(stat -c '%U:%G %a' /etc/sudoers.d/fleet)" = "root:root 440" ] || die "/etc/sudoers.d/fleet is not root:root 0440"
  visudo -cq >/dev/null || die "visudo -c fails"
  got=$(sudo -n -l -U "$user" 2>&1 || true)
  [[ $got == *env_reset* && $got != *'!env_reset'* ]] || die "sudo for $user lacks env_reset"
  got=$(sed -n '/may run the following/,$p' <<<"$got" | sed '1d; /^[[:space:]]*$/d; s/^[[:space:]]*//')
  [ "$got" = "($git_user) NOPASSWD: ALL" ] || die "$user has sudo beyond ($git_user): ${got//$'\n'/; }"
}

idle_stop_timer # first: a VM whose setup fails below stops too
dpkg_mend
if [ "$role" = devpods ]; then devpod_disk; fi
install_packages
docker_daemon
if [ "$role" = devpods ]; then devpod_net; devpod_host; fi
guest_agent_config
agent_user
ssh_user
code_user
no_sudo_groups
sudoers
mirror_dirs
sshd_config
sudo_final_check
if [ "$role" = devpods ]; then on_fail=devpod_close; devpod_final_check; on_fail=:; fi
trap - ERR
report_to note "${notes%; }"
report ok
log "ready ($role)"
