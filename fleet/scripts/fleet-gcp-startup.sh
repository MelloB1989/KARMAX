#!/usr/bin/env bash
# fleet-gcp-startup.sh — the GCE startup script fleet-gcp installs. It runs as root at every
# boot (and on `fleet-gcp reconfigure`) and is idempotent. Its parameters are instance metadata
# (fleet-role, fleet-uid, fleet-gid, fleet-ssh-user, fleet-agent-user, fleet-code-user,
# fleet-mirror-dir, fleet-code, fleet-home, fleet-cache-dir, fleet-job-root, fleet-idle-stop,
# fleet-ssh-key, fleet-config-id; the user and mirror keys default, fleet-user being the old name of
# fleet-ssh-user); it reads no secrets and writes none. It reports
# fleet/config=<fleet-config-id>, then fleet/ready=ok|failed, as guest attributes, which `fleet-gcp up`
# waits for; on failure fleet/error holds the reason, and fleet/note anything left for a person.
set -eEuo pipefail

md_url=http://metadata.google.internal/computeMetadata/v1
md() { curl -fsS -H 'Metadata-Flavor: Google' "$md_url/instance/attributes/$1" 2>/dev/null || true; }
report_to() { curl -fsS -X PUT --data "${2:0:1000}" -H 'Metadata-Flavor: Google' "$md_url/instance/guest-attributes/fleet/$1" >/dev/null 2>&1 || true; }
report() { report_to ready "$1"; }
log() { echo "fleet-gcp-startup: $*"; }
die() { log "$*" >&2; trap - ERR; report_to error "$*"; report failed; exit 1; }
trap 'report_to error "a command failed in line $LINENO of the startup script"; report failed' ERR
report_to boot "$(cat /proc/sys/kernel/random/boot_id 2>/dev/null || true)"
report provisioning
report_to config "$(md fleet-config-id)"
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

case $role in runner | build | devpods) ;; *) die "fleet-role is runner, build or devpods, not '$role'" ;; esac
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
    gb=$(($(df --output=avail -BG /var/lib | tail -n 1 | tr -dc 0-9) - 20))
    [ "$gb" -ge 20 ] || die "the disk is too small for a devpods host"
    rm -f "$img.new"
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
}

# Docker Engine from Docker's own apt repo, plus the tools fleetd's ssh side uses.
install_packages() {
  local missing=() have
  for p in ca-certificates curl gnupg git rsync sudo tmux; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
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
    # Only a fresh install is pinned: a docker already there is left as it is.
    # awk reads to the end (no exit): an early exit would SIGPIPE apt-cache and fail the pipeline under pipefail.
    ver=$(apt-cache madison docker-ce | awk -v m="$docker_major" '!v && $3 ~ "^5:"m"\\." {v = $3} END {if (v) print v}')
    [ -n "$ver" ] || die "no docker-ce $docker_major.x in Docker's apt repo"
    apt-get install -y -qq "docker-ce=$ver" "docker-ce-cli=$ver" containerd.io docker-buildx-plugin docker-compose-plugin
    apt-mark hold docker-ce docker-ce-cli >/dev/null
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

# A devpods host: what comes from a container (from any interface but lo and the VM's own) reaches
# the internet and nothing else: not the metadata server, no private address, no other container,
# nothing on this host. docker.service requires the unit, so no devpod runs without the rules.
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
chain() { # chain <table> <name>
  iptables -w -t "\$1" -N "\$2" 2>/dev/null || iptables -w -t "\$1" -F "\$2"
  iptables -w -t "\$1" -A "\$2" -i lo -j RETURN
  iptables -w -t "\$1" -A "\$2" -i "\$nic" -j RETURN
}
jump() { iptables -w -t "\$1" -C "\$2" -j "\$3" 2>/dev/null || iptables -w -t "\$1" -I "\$2" 1 -j "\$3"; }
chain raw FLEET-DEVPODS-RAW
iptables -w -t raw -A FLEET-DEVPODS-RAW -m addrtype --dst-type LOCAL -j RETURN
for net in 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16; do
  iptables -w -t raw -A FLEET-DEVPODS-RAW -d "\$net" -j DROP
done
jump raw PREROUTING FLEET-DEVPODS-RAW
chain filter FLEET-DEVPODS-IN
iptables -w -A FLEET-DEVPODS-IN -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
iptables -w -A FLEET-DEVPODS-IN -j DROP
jump filter INPUT FLEET-DEVPODS-IN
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

# Fails the boot of a devpods host that is not closed: fleet/ready is ok only when all of it holds.
devpod_final_check() {
  local got
  [ -z "$(swapon --show --noheadings)" ] || die "swap is on"
  [[ $(findmnt -no FSTYPE,OPTIONS /var/lib/docker) == xfs*prjquota* ]] || die "docker's data is not on xfs with project quotas"
  systemctl is-active --quiet fleet-devpod-net || die "fleet-devpod-net is not active"
  got=$(systemctl show -p Requires --value docker)
  [[ $got == *fleet-devpod-net.service* && $got == *var-lib-docker.mount* ]] || die "docker would start without the devpods' rules or disk"
  iptables -w -t raw -C PREROUTING -j FLEET-DEVPODS-RAW || die "the devpods' rules are not in use"
  iptables -w -t raw -C FLEET-DEVPODS-RAW -d 169.254.0.0/16 -j DROP || die "the metadata server is not closed to devpods"
  iptables -w -C INPUT -j FLEET-DEVPODS-IN || die "this host is not closed to devpods"
  systemctl is-active --quiet docker || die "docker does not run"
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
idle_stop_timer
sudo_final_check
if [ "$role" = devpods ]; then devpod_final_check; fi
trap - ERR
report_to note "${notes%; }"
report ok
log "ready ($role)"
