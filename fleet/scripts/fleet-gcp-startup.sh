#!/usr/bin/env bash
# fleet-gcp-startup.sh — the GCE startup script fleet-gcp installs. It runs as root at every
# boot and is idempotent. Its parameters are instance metadata (fleet-role, fleet-uid, fleet-gid,
# fleet-user, fleet-code, fleet-home, fleet-cache-dir, fleet-job-root, fleet-idle-stop,
# fleet-ssh-key); it reads no secrets and writes none. It reports fleet/ready=ok|failed as a
# guest attribute, which `fleet-gcp up` waits for.
set -euo pipefail

md_url=http://metadata.google.internal/computeMetadata/v1
md() { curl -fsS -H 'Metadata-Flavor: Google' "$md_url/instance/attributes/$1" 2>/dev/null || true; }
report() { curl -fsS -X PUT --data "$1" -H 'Metadata-Flavor: Google' "$md_url/instance/guest-attributes/fleet/ready" >/dev/null 2>&1 || true; }
log() { echo "fleet-gcp-startup: $*"; }
die() { log "$*" >&2; exit 1; }
trap 'report failed' ERR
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
    apt-get install -y -qq docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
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

# The account fleetd's docker context and rsync log in as. The docker group is root on this
# machine, so this account is for fleetd and nothing else.
fleet_user() {
  local g
  g=$(getent group "$gid" | cut -d: -f1 || true)
  if [ -z "$g" ]; then
    groupadd -g "$gid" "$user"
    g=$user
  fi
  if id "$user" >/dev/null 2>&1; then
    [ "$(id -u "$user")" = "$uid" ] || die "$user exists with another uid"
    usermod -g "$gid" -d "$home" -s /bin/bash -aG docker "$user"
  else
    getent passwd "$uid" >/dev/null && die "uid $uid belongs to another account"
    useradd -u "$uid" -g "$gid" -d "$home" -M -s /bin/bash -G docker "$user"
  fi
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

# Stops the VM (a guest shutdown leaves it TERMINATED, disks kept) once no container has run
# for fleet-idle-stop seconds. The timer starts at boot, so a VM fleetd just started gets the
# whole interval to start its containers.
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
if [ -n "\$(docker ps -q 2>/dev/null)" ]; then echo "\$now" >"\$stamp"; exit 0; fi
[ \$((now - \$(cat "\$stamp"))) -ge $idle_stop ] || exit 0
logger -t fleet-idle-stop "no container for $idle_stop s; stopping"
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

install_packages
docker_daemon
fleet_user
sshd_config
idle_stop_timer
trap - ERR
report ok
log "ready ($role)"
