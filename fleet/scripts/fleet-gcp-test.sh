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
export PATH="$t/bin:$PATH" FLEET_CONFIG=$t/fleet.yaml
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
has up "$out" "fleet-uid=1001,fleet-gid=1002,fleet-user=fleet,fleet-code=/home/op/code,fleet-home=/home/op"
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
has build "$out" "fleet-role=build,fleet-uid=1000,fleet-gid=1000,fleet-user=fleet,fleet-code=/srv/code,fleet-home=/srv/home,fleet-idle-stop=1800"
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
has ssh-config "$out" "Host runner-1"
has ssh-config "$out" "HostName <EXTERNAL_IP>"
has ssh-config "$out" "docker context create runner-1 --docker host=ssh://fleet@runner-1"
has ssh-config "$out" "    exec: [docker, --context, runner-1]"
has ssh-config "$out" "agent-NN:"

out=$(fg ssh-config build-1 --dry-run --role build 2>&1)
has ssh-config-build "$out" "build_hosts:"
has ssh-config-build "$out" "    ssh: fleet@build-1"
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
for pat in google-sudoers gpasswd_add_cmd "no_sudo_final_check" "report_to error"; do
  has startup "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

# a gcloud that answers: down refuses a VM without the fleet label, net-down refuses with VMs left,
# up reports a failed startup with its reason.
mkdir "$t/bin2"
cat >"$t/bin2/gcloud" <<'FAKE'
#!/bin/sh
echo "$*" >>"$FAKE_LOG"
case "$*" in
  *get-guest-attributes*fleet/boot*) if grep -q "instances start" "$FAKE_LOG"; then echo new; else echo old; fi ;;
  *get-guest-attributes*fleet/ready*) echo "${FAKE_READY:-failed}" ;;
  *get-guest-attributes*fleet/error*) echo "uid 1000 belongs to another account (example)" ;;
  *"firewall-rules describe"*"sourceRanges"*) echo "192.0.2.7/32;198.51.100.0/24" ;;
  *"firewall-rules describe"*) [ "${FAKE_RULE-}" != missing ] || exit 1 ;;
  *"instances describe"*"value(status)"*) echo "${FAKE_STATUS-}" ;;
  *"instances list"*) [ -z "$FAKE_VMS" ] || echo "$FAKE_VMS" ;;
  *"instances describe"*"labels.fleet-role"*) [ -z "$FAKE_ROLE" ] || echo "$FAKE_ROLE" ;;
esac
exit 0
FAKE
chmod +x "$t/bin2/gcloud"
live() { FAKE_LOG=$t/live.log PATH="$t/bin2:$PATH" "$here/fleet-gcp" "$@" 2>&1; }
: >"$t/live.log"
live_fails() { # live_fails DESC PATTERN ARGS…
  local d=$1 p=$2 out; shift 2
  out=$(live "$@") && { echo "FAIL $d: succeeded"; fails=$((fails + 1)); return; }
  has "$d" "$out" "$p"
}
FAKE_ROLE='' live_fails down-unlabelled "no fleet VM other-vm" down other-vm --yes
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

# up on a VM that exists waits for ready: a running one, a stopped one (not fooled by the last boot's ok), a failed one
: >"$t/live.log"
out=$(FAKE_STATUS=RUNNING FAKE_READY=ok live up runner runner-1 --ssh-key "$t/key.pub")
has up-existing "$out" "runner-1 is ready"
has up-existing "$(cat "$t/live.log")" "add-metadata runner-1"
lacks up-existing "$(cat "$t/live.log")" "instances start"
: >"$t/live.log"
out=$(FAKE_STATUS=TERMINATED FAKE_READY=ok FLEET_GCP_POLL=0 live up runner runner-1 --ssh-key "$t/key.pub")
has up-restart "$out" "runner-1 is ready"
has up-restart "$(cat "$t/live.log")" "instances start runner-1"
has up-restart "$(cat "$t/live.log")" "get-guest-attributes runner-1"
FAKE_STATUS=RUNNING live_fails up-existing-failed "startup script failed" up runner runner-1 --ssh-key "$t/key.pub"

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
