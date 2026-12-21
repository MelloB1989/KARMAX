#!/usr/bin/env bash
# fleet-gcp-startup.sh — the GCE startup script fleet-gcp installs. It runs as root at every
# boot and is idempotent. Its parameters are instance metadata (fleet-role, fleet-uid, fleet-gid,
# fleet-user, fleet-code, fleet-home, fleet-cache-dir, fleet-job-root, fleet-idle-stop,
# fleet-ssh-key); it reads no secrets and writes none. It reports fleet/ready=ok|failed as a
# guest attribute, which `fleet-gcp up` waits for; on failure fleet/error holds the reason.
set -euo pipefail

md_url=http://metadata.google.internal/computeMetadata/v1
md() { curl -fsS -H 'Metadata-Flavor: Google' "$md_url/instance/attributes/$1" 2>/dev/null || true; }
report_to() { curl -fsS -X PUT --data "${2:0:1000}" -H 'Metadata-Flavor: Google' "$md_url/instance/guest-attributes/fleet/$1" >/dev/null 2>&1 || true; }
report() { report_to ready "$1"; }
log() { echo "fleet-gcp-startup: $*"; }
die() { log "$*" >&2; trap - ERR; report_to error "$*"; report failed; exit 1; }
trap 'report failed' ERR
report_to boot "$(cat /proc/sys/kernel/random/boot_id 2>/dev/null || true)"
report provisioning

role=$(md fleet-role)
uid=$(md fleet-uid)
gid=$(md fleet-gid)
user=$(md fleet-user)
code=$(md fleet-code)
home=$(md fleet-home)
cache_dir=$(md fleet-cache-dir)
job_root=$(md fleet-job-root)
idle_stop=$(md fleet-idle-stop)
ssh_key=$(md fleet-ssh-key)

case $role in runner | build) ;; *) die "fleet-role is runner or build, not '$role'" ;; esac
[[ $uid =~ ^[0-9]+$ ]] && [ "$uid" -ge 1000 ] || die "fleet-uid must be a number of 1000 or more"
[[ $gid =~ ^[0-9]+$ ]] && [ "$gid" -ge 1000 ] || die "fleet-gid must be a number of 1000 or more"
[[ $user =~ ^[a-z_][a-z0-9_-]{0,30}$ ]] || die "fleet-user is not a valid account name"
for p in "$code" "$home"; do [[ $p =~ ^/[A-Za-z0-9._/-]+$ ]] || die "fleet-code and fleet-home are absolute paths"; done
[[ ${idle_stop:-0} =~ ^[0-9]+$ ]] || die "fleet-idle-stop is a number of seconds"
case $ssh_key in ssh-* | ecdsa-* | sk-*) ;; *) die "fleet-ssh-key is not an ssh public key" ;; esac

export DEBIAN_FRONTEND=noninteractive
docker_major=28

# Docker Engine from Docker's own apt repo, plus the tools fleetd's ssh side uses.
install_packages() {
  local missing=()
  for p in ca-certificates curl gnupg git rsync tmux; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
  if [ ${#missing[@]} -gt 0 ]; then
    apt-get update -qq
    apt-get install -y -qq "${missing[@]}"
  fi
  if ! command -v docker >/dev/null 2>&1; then
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
    # shellcheck disable=SC1091
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
      >/etc/apt/sources.list.d/docker.list
    apt-get update -qq
    # Pinned to the fleet image's docker client major (28.x): a newer daemon than the client
    # is supported, but the pair is what was tested. Held, so unattended upgrades keep it.
    ver=$(apt-cache madison docker-ce | awk -v m="$docker_major" '$3 ~ "^5:"m"\\." {print $3; exit}')
    [ -n "$ver" ] || die "no docker-ce $docker_major.x in Docker's apt repo"
    apt-get install -y -qq "docker-ce=$ver" "docker-ce-cli=$ver" containerd.io docker-buildx-plugin docker-compose-plugin
    apt-mark hold docker-ce docker-ce-cli >/dev/null
  fi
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
  install -m 0755 -d /etc/docker
  if [ "$(cat "$cur" 2>/dev/null || true)" != "$want" ]; then
    printf '%s\n' "$want" >"$cur"
    systemctl restart docker
  fi
  systemctl enable --now docker >/dev/null 2>&1
}

# The Google guest agent grants sudo through the google-sudoers group; the fleet account must
# never be in it, and the agent must not add anyone to it.
no_sudo_groups() {
  local g
  for g in google-sudoers sudo admin wheel; do
    if [[ ,$(getent group "$g" | cut -d: -f4), == *",$user,"* ]]; then gpasswd -d "$user" "$g" >/dev/null; fi
  done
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

# The account fleetd's docker context and rsync log in as. The docker group is root on this
# machine, so this account is for fleetd and nothing else.
fleet_user() {
  local g members owner
  g=$(getent group "$gid" | cut -d: -f1 || true)
  if [ "$g" = google-sudoers ]; then
    members=$(getent group "$g" | cut -d: -f4)
    [ -z "$members" ] || die "gid $gid is google-sudoers, which has members ($members); give fleet.yaml another gid"
    local free=60000
    while getent group "$free" >/dev/null; do free=$((free + 1)); done
    groupmod -g "$free" google-sudoers
    g=''
  fi
  if [ -n "$g" ] && [ "$g" != "$user" ]; then die "gid $gid belongs to group $g; give fleet.yaml another gid"; fi
  if [ -z "$g" ]; then
    groupadd -g "$gid" "$user"
  fi
  if id "$user" >/dev/null 2>&1; then
    [ "$(id -u "$user")" = "$uid" ] || die "$user exists with another uid"
    usermod -g "$gid" -d "$home" -s /bin/bash -aG docker "$user"
  else
    owner=$(getent passwd "$uid" | cut -d: -f1 || true)
    [ -z "$owner" ] || die "uid $uid belongs to another account ($owner)"
    useradd -u "$uid" -g "$gid" -d "$home" -M -s /bin/bash -G docker "$user"
  fi
  no_sudo_groups
  install -d -o "$uid" -g "$gid" -m 0755 "$code"
  install -d -o "$uid" -g "$gid" -m 0755 "$home"
  if [ "$role" = build ]; then
    install -d -o "$uid" -g "$gid" -m 0755 "${job_root:-/var/tmp/fleet-jobs}"
    install -d -o "$uid" -g "$gid" -m 0755 "${cache_dir:-/var/cache/fleet-deps}"
  fi
}

# Key-only ssh. The key lives in a root-owned file, not under $home: $home is mounted into
# agent containers, which must not be able to add a key that reaches the docker group.
sshd_config() {
  local keys=/etc/ssh/authorized_keys.d drop=/etc/ssh/sshd_config.d/10-fleet.conf tmp
  install -d -m 0755 "$keys"
  printf '%s\n' "$ssh_key" >"$keys/$user"
  chmod 0644 "$keys/$user"
  tmp=$(mktemp)
  cat >"$tmp" <<CONF
PasswordAuthentication no
KbdInteractiveAuthentication no
PubkeyAuthentication yes
PermitRootLogin no
GatewayPorts clientspecified
ClientAliveInterval 30
ClientAliveCountMax 4
Match User $user
    AuthorizedKeysFile $keys/%u
CONF
  if ! cmp -s "$tmp" "$drop"; then
    install -d -m 0755 /etc/ssh/sshd_config.d
    install -m 0644 "$tmp" "$drop"
    if ! sshd -t; then rm -f "$drop"; rm -f "$tmp"; die "sshd rejected its config; removed $drop"; fi
    systemctl reload ssh
  fi
  rm -f "$tmp"
}

# Stops the VM (a guest shutdown leaves it TERMINATED, disks kept) once it has not been busy
# for fleet-idle-stop seconds. Busy is any of: a running container (a buildx builder is one);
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
[ -e "\$stamp" ] || echo "\$now" >"\$stamp"
busy() {
  [ -z "\$(docker ps -q 2>/dev/null)" ] || return 0
  ! pgrep -x 'buildctl|docker-buildx|buildkitd' >/dev/null || return 0
  [ ! -e /run/fleet-build.lock ] || flock -n /run/fleet-build.lock true || return 0
  ! pgrep -f '^sshd: $user@' >/dev/null || return 0
  return 1
}
if busy; then echo "\$now" >"\$stamp"; exit 0; fi
[ \$((now - \$(cat "\$stamp"))) -ge $idle_stop ] || exit 0
logger -t fleet-idle-stop "not busy for $idle_stop s; stopping"
systemctl poweroff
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

# Fails the boot if the fleet account has any route to root other than the docker group.
no_sudo_final_check() {
  local g
  for g in google-sudoers sudo admin wheel; do
    [[ " $(id -nG "$user") " != *" $g "* ]] || die "$user is in group $g"
  done
  if grep -rEqs "^[[:space:]]*($user|%$(id -gn "$user"))[[:space:]]" /etc/sudoers /etc/sudoers.d; then die "sudoers grants $user sudo"; fi
  if command -v sudo >/dev/null 2>&1; then
    [[ $(sudo -n -l -U "$user" 2>/dev/null || true) != *"may run the following"* ]] || die "$user has sudo"
  fi
}

install_packages
docker_daemon
guest_agent_config
fleet_user
sshd_config
idle_stop_timer
no_sudo_final_check
trap - ERR
report ok
log "ready ($role)"
