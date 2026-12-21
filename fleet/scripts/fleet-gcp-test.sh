#!/usr/bin/env bash
# Tests fleet-gcp --dry-run: a fake gcloud that fails if it is ever run stands in for the real one.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT
mkdir "$t/bin"
printf '#!/bin/sh\necho "gcloud was run: $*" >>%q\nexit 99\n' "$t/ran" >"$t/bin/gcloud"
chmod +x "$t/bin/gcloud"
echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample fleetd@example.com' >"$t/key.pub"
echo '-----BEGIN OPENSSH PRIVATE KEY-----' >"$t/key"
printf 'home: /home/op\ncode: /home/op/code   # shared\nuid: 1001\ngid: 1002\n' >"$t/fleet.yaml"
export PATH="$t/bin:$PATH" FLEET_CONFIG=$t/fleet.yaml FLEET_GCP_CONFIG_ID=cfg-1
fg() { "$here/fleet-gcp" "$@"; }
fails=0
has() { # has DESC OUTPUT PATTERN
  grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: no '$3' in:"; printf '    %s\n' "${2//$'\n'/$'\n    '}"; fails=$((fails + 1)); return; }
  echo "ok   $1: $3"
}
lacks() {
  ! grep -Fq -- "$3" <<<"$2" || { echo "FAIL $1: has '$3'"; fails=$((fails + 1)); return; }
  echo "ok   $1: no $3"
}
fails_with() { # fails_with DESC PATTERN ARGS…
  local d=$1 p=$2 out; shift 2
  out=$(fg "$@" 2>&1) && { echo "FAIL $d: succeeded"; fails=$((fails + 1)); return; }
  has "$d" "$out" "$p"
}

out=$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --project example-proj --ssh-from 192.0.2.7/32 2>&1)
has up "$out" "gcloud compute instances create runner-1 --zone asia-south1-a --project example-proj --machine-type c2d-standard-8"
has up "$out" "--image-family debian-12"
has up "$out" "--boot-disk-size 200GB"
has up "$out" "--tags fleet-ssh"
has up "$out" "--no-service-account --no-scopes"
has up "$out" "fleet-uid=1001,fleet-gid=1002,fleet-ssh-user=fleet,fleet-agent-user=agent,fleet-code-user=fleet-git,fleet-mirror-dir=/srv/fleet/mirror,fleet-code=/home/op/code,fleet-home=/home/op"
has up "$out" "enable-guest-attributes=TRUE"
has up "$out" "fleet-config-id=cfg-1"
has up "$out" "get-guest-attributes runner-1 --zone asia-south1-a --project example-proj --query-path=hostkeys/"
has up "$out" 'host_key: "ssh-ed25519 AAAA<HOST_KEY>"'
has up "$out" "startup-script=$here/fleet-gcp-startup.sh,fleet-ssh-key=$t/key.pub"
has up "$out" "gcloud compute networks create fleet-net"
has up "$out" "--allow tcp:22 --target-tags fleet-ssh --source-ranges 192.0.2.7/32"
has up "$out" "get-guest-attributes runner-1"
lacks up "$out" "0.0.0.0/0"
lacks up "$out" "SPOT"
lacks up "$out" "fleet-cache-dir"
lacks up "$out" "PRIVATE KEY"

out=$(fg up build build-1 --dry-run --ssh-key "$t/key.pub" --spot --idle-stop 30m --type c2d-standard-16 --zone asia-south1-b --disk 500 --ssh-from 192.0.2.7/32 --uid 1000 --gid 1000 --code /srv/code --home /srv/home 2>&1)
has build "$out" "--machine-type c2d-standard-16"
has build "$out" "--provisioning-model SPOT --instance-termination-action STOP"
has build "$out" "fleet-role=build,fleet-uid=1000,fleet-gid=1000,fleet-ssh-user=fleet,fleet-agent-user=agent,fleet-code-user=fleet-git,fleet-mirror-dir=/srv/fleet/mirror,fleet-code=/srv/code,fleet-home=/srv/home,fleet-idle-stop=1800"
has build "$out" "fleet-cache-dir=/var/cache/fleet-deps,fleet-job-root=/var/tmp/fleet-jobs"
has build "$out" "--boot-disk-size 500GB"
has build "$out" "--source-ranges 192.0.2.7/32"
has build "$out" "--zone asia-south1-b"

out=$(fg down build-1 --dry-run --yes 2>&1)
has down "$out" "gcloud compute instances describe build-1"
has down "$out" "gcloud compute instances delete build-1 --zone asia-south1-a --delete-disks all --quiet"
out=$(fg down build-1 --dry-run 2>&1)
lacks down-prompts "$(grep "instances delete" <<<"$out")" "--quiet"
has stop "$(fg stop build-1 --dry-run 2>&1)" "gcloud compute instances stop build-1 --zone asia-south1-a"
has start "$(fg start build-1 --dry-run --project example-proj 2>&1)" "gcloud compute instances start build-1 --zone asia-south1-a --project example-proj"
has ls "$(fg ls --dry-run 2>&1)" "gcloud compute instances list --filter labels.fleet-managed=true"

out=$(fg ssh-config runner-1 --dry-run 2>&1)
has ssh-config "$out" "    link: ssh"
has ssh-config "$out" "    code: mirror"
has ssh-config "$out" "      target: fleet@<EXTERNAL_IP>"
has ssh-config "$out" "      code_user: fleet-git"
has ssh-config "$out" "      agent_user: agent"
has ssh-config "$out" "      mirror_dir: /srv/fleet/mirror"
has ssh-config "$out" '      host_key: "ssh-ed25519 AAAA<HOST_KEY>"'
has ssh-config "$out" "agent-NN:"
lacks ssh-config "$out" "docker context create"
has ssh-config-users "$(fg ssh-config runner-1 --dry-run --ssh-user link --code-user gitm --agent-user ag 2>&1)" "target: link@<EXTERNAL_IP>"

out=$(fg ssh-config build-1 --dry-run --role build 2>&1)
has ssh-config-build "$out" "build_hosts:"
has ssh-config-build "$out" "    ssh: fleet@build-1"
has ssh-config-build "$out" '    host_key: "ssh-ed25519 AAAA<HOST_KEY>"'
has ssh-config-build "$out" "    wake: [gcloud, compute, instances, start, build-1, --zone, asia-south1-a, --project, <project>, --quiet]"
has ssh-config-build "$(fg ssh-config build-1 --dry-run --role build --project example-proj 2>&1)" "--project, example-proj, --quiet]"
has ssh-config-build "$out" "Host build-1"
has ssh-config-build "$out" "<EXTERNAL_IP> ssh-ed25519 AAAA<HOST_KEY>"
has ssh-config-build "$out" "IdentityFile ~/.ssh/fleetd_ed25519"

# items 1-5: metadata, static IP, net-down, --ssh-from, the CI box
out=$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" 2>&1)
has meta "$out" "block-project-ssh-keys=TRUE"
has static-ip "$out" "gcloud compute addresses create fleet-ip-runner-1 --region asia-south1"
has static-ip "$out" "--address fleet-ip-runner-1"
out=$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ephemeral-ip 2>&1)
lacks ephemeral "$out" "addresses create"
lacks ephemeral "$out" "--address"
has down-ip "$(fg down runner-1 --dry-run --yes 2>&1)" "gcloud compute addresses delete fleet-ip-runner-1 --region asia-south1 --quiet"
out=$(fg net-down --dry-run 2>&1)
has net-down "$out" "gcloud compute instances list --filter labels.fleet-managed=true"
has net-down "$out" "gcloud compute firewall-rules delete fleet-ssh-fleet-net --quiet"
has net-down "$out" "gcloud compute networks delete fleet-net --quiet"
fails_with net-down-name "only deletes a network named fleet-" net-down --dry-run --network default
fails_with ssh-from6 "IPv4 CIDRs" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from 2001:db8::/32
fails_with ssh-from-bare "IPv4 CIDRs" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from 192.0.2.7
fails_with ssh-from-range "IPv4 CIDRs" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from 192.0.2.300/32
fails_with ssh-from-mixed "IPv4 CIDRs" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from 192.0.2.7/32,2001:db8::/32
has ssh-from-ok "$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from 192.0.2.7/32,198.51.100.0/24 2>&1)" "--source-ranges 192.0.2.7/32,198.51.100.0/24"
for c in "up runner fleet-build-1 --ssh-key $t/key.pub" "down fleet-build-1 --yes" "stop fleet-build-1" "start fleet-build-1" "ssh-config fleet-build-1"; do
  # shellcheck disable=SC2086
  fails_with ci-box "never touches it" $c --dry-run
done
# the startup script: sudo handling is checked for in its text (it only runs on a VM)
for pat in google-sudoers gpasswd_add_cmd "sudo_final_check" "report_to error"; do
  has startup "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

# a gcloud that answers: down refuses a VM without the fleet label, net-down refuses with VMs left,
# up reports a failed startup with its reason.
mkdir "$t/bin2"
cat >"$t/bin2/gcloud" <<'FAKE'
#!/bin/sh
echo "$*" >>"$FAKE_LOG"
case "$*" in
  *get-guest-attributes*fleet/config*) echo "${FAKE_CONFIG-cfg-1}" ;;
  *get-guest-attributes*fleet/note*) echo "${FAKE_NOTE-}" ;;
  *get-guest-attributes*hostkeys/*) printf 'ecdsa-sha2-nistp256\tAAAAE2ecdsa\nssh-ed25519\tAAAAC3fakehostkey\n' ;;
  *"instances describe"*"metadata.items.extract("*) k=$(echo "$*" | sed 's/.*extract(\([^)]*\)).*/\1/'); printf '%s\n' "${FAKE_META-}" | sed -n "s/^$k=//p" ;;
  *"instances describe"*"natIP"*) echo 192.0.2.40 ;;
  *get-guest-attributes*fleet/ready*) echo "${FAKE_READY:-failed}" ;;
  *get-guest-attributes*fleet/error*) echo "uid 1000 belongs to another account (example)" ;;
  *"firewall-rules describe"*"sourceRanges"*) echo "192.0.2.7/32;198.51.100.0/24" ;;
  *"firewall-rules describe"*) [ "${FAKE_RULE-}" != missing ] || exit 1 ;;
  *"instances describe"*"value(status)"*) echo "${FAKE_STATUS-}" ;;
  *"instances list"*) [ -z "$FAKE_VMS" ] || echo "$FAKE_VMS" ;;
  *"instances describe"*"labels.fleet-role"*) [ -z "${FAKE_ROLE-runner}" ] || echo "${FAKE_ROLE-runner}" ;;
esac
exit 0
FAKE
# shellcheck disable=SC2016
printf '#!/bin/sh\necho "ssh $*" >>"$FAKE_LOG"\nexit "${FAKE_SSH_RC:-0}"\n' >"$t/bin2/ssh"
chmod +x "$t/bin2/gcloud" "$t/bin2/ssh"
live() { FAKE_LOG=$t/live.log PATH="$t/bin2:$PATH" "$here/fleet-gcp" "$@" 2>&1; }
: >"$t/live.log"
live_fails() { # live_fails DESC PATTERN ARGS…
  local d=$1 p=$2 out; shift 2
  out=$(live "$@") && { echo "FAIL $d: succeeded"; fails=$((fails + 1)); return; }
  has "$d" "$out" "$p"
}
FAKE_ROLE='' FAKE_STATUS='' live_fails down-unlabelled "no fleet VM other-vm" down other-vm --yes
lacks down-unlabelled "$(cat "$t/live.log")" "delete"
FAKE_VMS=runner-1 live_fails net-down-vms "fleet VMs remain (runner-1)" net-down
lacks net-down-vms "$(cat "$t/live.log")" "delete"
SECONDS=0
FLEET_GCP_WAIT=600 live_fails up-failed "startup script failed: uid 1000 belongs to another account" up runner runner-1 --ssh-key "$t/key.pub"
if [ $SECONDS -lt 20 ]; then echo "ok   up-failed: quick"; else echo "FAIL up-failed: slow"; fails=$((fails + 1)); fi

# the shared ssh rule: --ssh-from is required to create it, an existing one is only added to
out=$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" 2>&1)
lacks ssh-rule-none "$out" "firewall-rules create"
lacks ssh-rule-none "$out" "0.0.0.0/0"
has ssh-rule-none "$out" "--ssh-from is required"
out=$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from-add 198.51.100.9/32 2>&1)
lacks ssh-add "$out" "firewall-rules create"
has ssh-add "$out" "firewall-rules update fleet-ssh-fleet-net --source-ranges \<EXISTING_RANGES\>\,198.51.100.9/32"
fails_with ssh-add-bad "IPv4 CIDRs" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-from-add 198.51.100.9
FAKE_RULE=missing live_fails ssh-rule-required "--ssh-from CIDR[,CIDR] is required" up runner runner-1 --ssh-key "$t/key.pub"
lacks ssh-rule-required "$(cat "$t/live.log")" "firewall-rules create"
: >"$t/live.log"
out=$(FAKE_RULE=missing live up runner runner-1 --ssh-key "$t/key.pub" --ssh-from 192.0.2.7/32)
has ssh-rule-create "$(cat "$t/live.log")" "--source-ranges 192.0.2.7/32"
: >"$t/live.log"
out=$(live up runner runner-1 --ssh-key "$t/key.pub" --ssh-from 0.0.0.0/0)
has ssh-rule-kept "$out" "--ssh-from is ignored"
lacks ssh-rule-kept "$(cat "$t/live.log")" "firewall-rules update"
lacks ssh-rule-kept "$(cat "$t/live.log")" "firewall-rules create"
: >"$t/live.log"
live up runner runner-1 --ssh-key "$t/key.pub" --ssh-from-add 198.51.100.0/24,203.0.113.5/32 >/dev/null
has ssh-add-live "$(cat "$t/live.log")" "firewall-rules update fleet-ssh-fleet-net --source-ranges 192.0.2.7/32,198.51.100.0/24,203.0.113.5/32"

# up on a VM that exists reruns the startup script and waits for that run's ready (its config id)
echo 'PRIVATE' >"$t/id"
FAKE_STATUS=RUNNING live_fails up-running-noid "--identity FILE" up runner runner-1 --ssh-key "$t/key.pub"
lacks up-running-noid "$(cat "$t/live.log")" "add-metadata"
: >"$t/live.log"
out=$(FAKE_STATUS=RUNNING FAKE_READY=ok FAKE_NOTE='old mirror left' live up runner runner-1 --ssh-key "$t/key.pub" --identity "$t/id")
has up-existing "$out" "runner-1 is ready"
has up-existing "$out" 'host_key: "ssh-ed25519 AAAAC3fakehostkey"'
has up-existing "$out" "note from runner-1: old mirror left"
has up-existing "$(cat "$t/live.log")" "add-metadata runner-1"
has up-existing "$(cat "$t/live.log")" "fleet-config-id=cfg-1"
has up-existing "$(cat "$t/live.log")" "ssh -F none -i $t/id -o IdentitiesOnly=yes"
has up-existing "$(cat "$t/live.log")" "StrictHostKeyChecking=yes"
has up-existing "$(cat "$t/live.log")" "fleet@192.0.2.40 docker run --rm --privileged --pid=host"
has up-existing "$(cat "$t/live.log")" "systemd-run --collect --on-active=5 --unit fleet-reconfigure-cfg-1 google_metadata_script_runner startup"
lacks up-existing "$(cat "$t/live.log")" "instances start"
: >"$t/live.log"
out=$(FAKE_STATUS=TERMINATED FAKE_READY=ok live up runner runner-1 --ssh-key "$t/key.pub")
has up-restart "$out" "runner-1 is ready"
has up-restart "$(cat "$t/live.log")" "instances start runner-1"
lacks up-restart "$(cat "$t/live.log")" "ssh "
SECONDS=0
FAKE_STATUS=TERMINATED FAKE_READY=ok FAKE_CONFIG=cfg-0 FLEET_GCP_WAIT=1 FLEET_GCP_POLL=0 live_fails up-stale "not ready after 1s" up runner runner-1 --ssh-key "$t/key.pub"
FAKE_STATUS=RUNNING live_fails up-existing-failed "startup script failed" up runner runner-1 --ssh-key "$t/key.pub" --restart
FAKE_STATUS=RUNNING FAKE_READY=ok FAKE_SSH_RC=255 live_fails up-ssh-fails "try --restart" up runner runner-1 --ssh-key "$t/key.pub" --identity "$t/id"

# reconfigure: the newest startup script and a new config id, then a rerun over ssh or a restart
: >"$t/live.log"
out=$(FAKE_STATUS=RUNNING FAKE_READY=ok live reconfigure runner-1 --identity "$t/id")
has reconfigure "$out" 'host_key: "ssh-ed25519 AAAAC3fakehostkey"'
has reconfigure "$(cat "$t/live.log")" "add-metadata runner-1 --zone asia-south1-a --metadata fleet-config-id=cfg-1,fleet-ssh-user=fleet,fleet-agent-user=agent,fleet-code-user=fleet-git,fleet-mirror-dir=/srv/fleet/mirror --metadata-from-file startup-script=$here/fleet-gcp-startup.sh"
has reconfigure "$(cat "$t/live.log")" "fleet@192.0.2.40 docker run"
# a VM that has the new keys keeps them; one with only the old fleet-user keeps that login
: >"$t/live.log"
FAKE_META=$'fleet-ssh-user=link\nfleet-agent-user=ag\nfleet-code-user=gm\nfleet-mirror-dir=/srv/m' FAKE_STATUS=RUNNING FAKE_READY=ok live reconfigure runner-1 --identity "$t/id" >/dev/null
has reconfigure-new "$(cat "$t/live.log")" "--metadata fleet-config-id=cfg-1 --metadata-from-file"
has reconfigure-new "$(cat "$t/live.log")" "link@192.0.2.40 docker run"
: >"$t/live.log"
FAKE_META='fleet-user=oldlogin' FAKE_STATUS=RUNNING FAKE_READY=ok live reconfigure runner-1 --identity "$t/id" >/dev/null
has reconfigure-old "$(cat "$t/live.log")" "fleet-config-id=cfg-1,fleet-ssh-user=oldlogin,fleet-agent-user=agent,fleet-code-user=fleet-git,fleet-mirror-dir=/srv/fleet/mirror"
has reconfigure-old "$(cat "$t/live.log")" "oldlogin@192.0.2.40 docker run"
out=$(FAKE_ROLE=build FAKE_STATUS=RUNNING FAKE_READY=ok live reconfigure runner-1 --identity "$t/id")
has reconfigure-build "$out" "under build_hosts.runner-1 in fleet.yaml"
: >"$t/live.log"
FAKE_STATUS=RUNNING FAKE_READY=ok live reconfigure runner-1 --restart >/dev/null
has reconfigure-restart "$(cat "$t/live.log")" "instances stop runner-1"
has reconfigure-restart "$(cat "$t/live.log")" "instances start runner-1"
lacks reconfigure-restart "$(cat "$t/live.log")" "ssh "
FAKE_STATUS=RUNNING live_fails reconfigure-noid "--identity FILE" reconfigure runner-1
FAKE_ROLE='' live_fails reconfigure-unlabelled "no fleet VM" reconfigure other-vm --restart
out=$(fg reconfigure runner-1 --dry-run --identity "$t/id" 2>&1)
has reconfigure-dry "$out" "gcloud compute instances add-metadata runner-1"
has reconfigure-dry "$out" "fleet@<EXTERNAL_IP> docker run"

# hostkey: the ed25519 one, in fleet.yaml form
has hostkey "$(live hostkey runner-1)" 'host_key: "ssh-ed25519 AAAAC3fakehostkey"'
lacks hostkey-runner "$(live hostkey runner-1)" "build_hosts"
has hostkey-build "$(FAKE_ROLE=build live hostkey build-1)" "under build_hosts.build-1 in fleet.yaml"
has up-build-snippet "$(fg up build build-1 --dry-run --ssh-key "$t/key.pub" 2>&1)" "under build_hosts.build-1 in fleet.yaml"
has hostkey-dry "$(fg hostkey runner-1 --dry-run 2>&1)" "gcloud compute instances get-guest-attributes runner-1 --zone asia-south1-a --query-path=hostkeys/"

# user flags
fails_with users-same "must differ" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --agent-user fleet
fails_with users-bad "not a valid user name" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --code-user Bad
has users "$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-user link --agent-user ag --code-user gitm --mirror-dir /srv/m 2>&1)" "fleet-ssh-user=link,fleet-agent-user=ag,fleet-code-user=gitm,fleet-mirror-dir=/srv/m"
has users-alias "$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --user link 2>&1)" "fleet-ssh-user=link"

# the startup script: the users, sudoers, mirror dir and sshd, checked for in its text
# shellcheck disable=SC2016
for pat in 'printf '"'"'%s ALL=(%s) NOPASSWD: ALL\n'"'"'' "visudo -cqf" 'install -o root -g root -m 0440' 'PermitUserRC no' 'AllowUsers $user' \
  'AuthorizedKeysFile $keys/%u' 'keys=/etc/ssh/authorized_keys ' 'GatewayPorts clientspecified' 'install -d -o root -g root -m 0755 /srv/fleet' \
  'install -d -o "$git_user" -g "$git_user" -m 0755 "$mirror_dir"' 'useradd --system --user-group -M -d /nonexistent -s /usr/sbin/nologin' \
  'useradd -u "$uid" -g "$gid" -d "$home" -M -s /usr/sbin/nologin "$agent"' 'usermod -l "$agent" "$user"' '*env_reset*' 'report_to config'; do
  has startup-users "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

# the startup script itself, with stubs for every command that touches the machine: old metadata
# (fleet-user only) is migrated to defaults, and a failure inside a function is reported at once
# (set -E: the ERR trap fires in functions)
mkdir "$t/bin3" "$t/md"
cat >"$t/bin3/curl" <<'STUB'
#!/bin/sh
for a; do url=$a; done
case " $* " in
  *" PUT "*) while [ $# -gt 0 ]; do [ "$1" != --data ] || d=$2; shift; done; echo "${url##*/} $d" >>"$STUB_PUTS" ;;
  *) cat "$STUB_MD/${url##*/}" 2>/dev/null || exit 22 ;;
esac
STUB
printf '#!/bin/sh\nexit 0\n' >"$t/bin3/dpkg"
printf '#!/bin/sh\nexit 0\n' >"$t/bin3/docker"
printf '#!/bin/sh\nexit 1\n' >"$t/bin3/install"
chmod +x "$t/bin3"/*
for kv in fleet-role=runner fleet-uid=1001 fleet-gid=1002 fleet-user=oldlogin fleet-code=/home/op/code fleet-home=/home/op fleet-idle-stop=0; do
  printf '%s' "${kv#*=}" >"$t/md/${kv%%=*}"
done
printf 'ssh-ed25519 AAAAexample' >"$t/md/fleet-ssh-key"
stub_run() { : >"$t/puts"; STUB_PUTS=$t/puts STUB_MD=$t/md PATH="$t/bin3:$PATH" bash "$here/fleet-gcp-startup.sh" 2>&1; }
SECONDS=0
out=$(stub_run)
has startup-fail-fast "$(cat "$t/puts")" "ready failed"
if [ $SECONDS -lt 20 ]; then echo "ok   startup-fail-fast: quick"; else echo "FAIL startup-fail-fast: slow"; fails=$((fails + 1)); fi
lacks startup-migrate "$out" "is not a valid account name"
printf 'bad name' >"$t/md/fleet-ssh-user"
out=$(stub_run)
has startup-bad-user "$(cat "$t/puts")" "'bad name' is not a valid account name"
rm "$t/md/fleet-ssh-user"
has startup-set-E "$(cat "$here/fleet-gcp-startup.sh")" "set -eEuo pipefail"
has startup-defaults "$(cat "$here/fleet-gcp-startup.sh")" ": \"\${agent:=agent}\""

# the sudoers line grants the code user only: written, expected exactly (so the old wider line fails the check), and replaced on rerun
# shellcheck disable=SC2016
for pat in 'want="$user ALL=($git_user) NOPASSWD: ALL"' '[ "$got" = "($git_user) NOPASSWD: ALL" ]' 'cmp -s "$tmp" "$f" || install -o root -g root -m 0440 "$tmp" "$f"'; do
  has startup-sudoers "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done
# shellcheck disable=SC2016
lacks startup-sudoers-narrow "$(cat "$here/fleet-gcp-startup.sh")" 'ALL=($agent,$git_user)'
lacks startup-sudoers-narrow2 "$(cat "$here/fleet-gcp-startup.sh")" '(%s,%s) NOPASSWD'
# shellcheck disable=SC2016
has startup-docker-group "$(cat "$here/fleet-gcp-startup.sh")" 'usermod -g "$user" -G docker'

# the startup script's idle-stop and docker pin are checked for in its text
for pat in "pgrep -x 'buildctl|docker-buildx|buildkitd'" "/run/fleet-build.lock" "pgrep -f '^sshd: \$user@'" "docker_major=28" "docker-ce=\$ver" "apt-mark hold"; do
  has startup-busy "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

fails_with name "NAME is a GCE instance name" up runner Bad_Name --dry-run
fails_with role "fleet-gcp up runner|build NAME" up gpu x --dry-run
fails_with nokey "--ssh-key is required" up runner runner-1 --dry-run
fails_with privkey "not an ssh public key" up runner runner-1 --dry-run --ssh-key "$t/key"
fails_with idle "at least 5m" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --idle-stop 1m
FLEET_CONFIG=/nonexistent fails_with noconf "need --uid" up runner runner-1 --dry-run --ssh-key "$t/key.pub"

if [ -e "$t/ran" ]; then echo "FAIL $(cat "$t/ran")"; fails=$((fails + 1)); else echo "ok   gcloud was never run"; fi

bash -n "$here/fleet-gcp-startup.sh" && echo "ok   startup script parses" || fails=$((fails + 1))
if command -v shellcheck >/dev/null; then
  shellcheck "$here/fleet-gcp" "$here/fleet-gcp-startup.sh" "$here/fleet-gcp-test.sh" && echo "ok   shellcheck" || fails=$((fails + 1))
else echo "skip shellcheck (not installed)"; fi
if [ $fails -eq 0 ]; then echo PASS; else echo "$fails FAILED"; exit 1; fi
