#!/usr/bin/env bash
# Tests fleet-gcp --dry-run: a fake gcloud that fails if it is ever run stands in for the real one.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
# Temp dirs are left behind: set FLEET_TEST_TMP (or TMPDIR) to where that is fine.
t=$(mktemp -d "${FLEET_TEST_TMP:-${TMPDIR:-/tmp}}/fleet-gcp-test.XXXXXX")
mkdir "$t/bin"
printf '#!/bin/sh\necho "gcloud was run: $*" >>%q\nexit 99\n' "$t/ran" >"$t/bin/gcloud"
chmod +x "$t/bin/gcloud"
echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample fleetd@example.com' >"$t/key.pub"
echo '-----BEGIN OPENSSH PRIVATE KEY-----' >"$t/key"
printf 'home: /home/op\ncode: /home/op/code   # shared\nuid: 1001\ngid: 1002\n' >"$t/fleet.yaml"
export XDG_CACHE_HOME=$t/cache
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

out=$(fg up devpods devpods-1 --dry-run --ssh-key "$t/key.pub" --idle-stop 30m --types e2-highmem-4,n2d-highmem-4 2>&1)
has devpods "$out" "--labels fleet-managed=true,fleet-role=devpods,fleet-types=e2-highmem-4_n2d-highmem-4,fleet-preferred=e2-highmem-4"
has devpods "$out" "--no-service-account --no-scopes"
has devpods "$out" "--metadata fleet-role=devpods,"
has devpods "$out" "fleet-idle-stop=1800"
lacks devpods "$out" "SPOT"
lacks devpods "$out" "fleet-job-root"
lacks devpods "$out" "fleet-devpods="
# --devpods N: up refuses a disk too small for N, and the startup script gets N
fails_with devpods-disk "--disk 150 is too small for 25 devpods: each may fill 5 GB, and the image, its build and the system need 45 GB more; give --disk 170 or more" \
  up devpods devpods-1 --dry-run --ssh-key "$t/key.pub" --devpods 25 --disk 150
fails_with devpods-disk-169 "--disk 169 is too small for 25 devpods" up devpods devpods-1 --dry-run --ssh-key "$t/key.pub" --devpods 25 --disk 169
has devpods-25 "$(fg up devpods devpods-1 --dry-run --ssh-key "$t/key.pub" --devpods 25 --disk 170 2>&1)" "fleet-devpods=25,"
fails_with devpods-runner "--devpods N is for a devpods host" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --devpods 25
fails_with devpods-nan "--devpods N is for a devpods host, N from 1 to 999" up devpods devpods-1 --dry-run --ssh-key "$t/key.pub" --devpods 0
has startup-devpods "$(cat "$here/fleet-gcp-startup.sh")" "die \"fleet-devpods is a number from 1 to 999"
out=$(fg ssh-config devpods-1 --dry-run --role devpods --project example-proj 2>&1)
has devpods-config "$out" "wake: [fleet-gcp, start, devpods-1, --zone, asia-south1-a, --project, example-proj, --wake]"
has devpods-config "$out" 'host_key: "ssh-ed25519 AAAA<HOST_KEY>"'
lacks devpods-config "$out" "build_hosts:"
lacks devpods-config "$out" "agent-NN:"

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
has ssh-config-build "$out" "    wake: [fleet-gcp, start, build-1, --zone, asia-south1-a, --project, <project>]"
has ssh-config-build "$(fg ssh-config build-1 --dry-run --role build --project example-proj 2>&1)" "--project, example-proj]"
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
for pat in google-sudoers gpasswd_add_cmd "sudo_final_check" "report_to error" "systemctl start var-lib-docker.mount"; do
  has startup "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

# a gcloud that answers: down refuses a VM without the fleet label, net-down refuses with VMs left,
# up reports a failed startup with its reason.
mkdir "$t/bin2"
cat >"$t/bin2/gcloud" <<'FAKE'
#!/bin/sh
echo "$*" >>"$FAKE_LOG"
case "$*" in
  *get-guest-attributes*fleet/stopped*) echo "${FAKE_STOPPED-}" ;;
  *get-guest-attributes*fleet/at*) [ -z "${FAKE_DENIED-}" ] || { echo "ERROR: Required 'compute.instances.getGuestAttributes' permission" >&2; exit 1; }; echo "${FAKE_AT-}" ;;
  *"instances describe"*lastStartTimestamp*) echo "${FAKE_SINCE-2026-01-02T03:04:05}" ;;
  *get-guest-attributes*fleet/config*) echo "${FAKE_CONFIG-cfg-1}" ;;
  *get-guest-attributes*fleet/note*) echo "${FAKE_NOTE-}" ;;
  *get-guest-attributes*hostkeys/*) printf 'ecdsa-sha2-nistp256\tAAAAE2ecdsa\nssh-ed25519\tAAAAC3fakehostkey\n' ;;
  *"instances describe"*"metadata.items.extract("*) k=$(echo "$*" | sed 's/.*extract(\([^)]*\)).*/\1/'); printf '%s\n' "${FAKE_META-}" | sed -n "s/^$k=//p" ;;
  *"instances describe"*"natIP"*) echo 192.0.2.40 ;;
  *get-guest-attributes*fleet/ready*) echo "${FAKE_READY:-failed}" ;;
  *get-guest-attributes*fleet/error*) echo "uid 1000 belongs to another account (example)" ;;
  *"firewall-rules describe"*"sourceRanges"*) echo "192.0.2.7/32;198.51.100.0/24" ;;
  *"firewall-rules describe"*) [ "${FAKE_RULE-}" != missing ] || exit 1 ;;
  *"machine-types list"*) t=$(echo "$*" | sed 's/.*--filter name=\([^ ]*\).*/\1/')
    case ",${FAKE_ABSENT-}," in *",$t,"*) ;; *) printf '%s\t%s\n' "$t" "${FAKE_MEM_MB:-32768}" ;; esac ;;
  *"instances describe"*"labels.fleet-types"*)
    st=$(cat "$FAKE_STATE/status" 2>/dev/null || echo "${FAKE_STATUS-}")
    cur=$(cat "$FAKE_STATE/type" 2>/dev/null || echo "${FAKE_TYPE:-c2d-standard-8}")
    printf '%s|%s|%s|%s|%s|%s\n' "$st" "${FAKE_LABEL_TYPES-}" "${FAKE_LABEL_PREFERRED-}" "$cur" \
      "$(cat "$FAKE_STATE/prov" 2>/dev/null || echo SPOT)" "$(cat "$FAKE_STATE/ondemand" 2>/dev/null)" ;;
  *"instances set-machine-type"*) sleep "${FAKE_SLOW:-0}"; echo "$*" | sed 's/.*--machine-type \([^ ]*\).*/\1/' >"$FAKE_STATE/type" ;;
  *"instances set-scheduling"*) echo "$*" | sed 's/.*--provisioning-model \([A-Z]*\).*/\1/' >"$FAKE_STATE/prov" ;;
  *"instances update"*"--update-labels fleet-ondemand=true"*) echo true >"$FAKE_STATE/ondemand" ;;
  *"instances update"*"--remove-labels fleet-ondemand"*) : >"$FAKE_STATE/ondemand" ;;
  *"instances create"*)
    t=$(echo "$*" | sed 's/.*--machine-type \([^ ]*\).*/\1/')
    case ",${FAKE_FAIL_CREATE-}," in *",$t,"*)
      if [ -z "${FAKE_FAIL_SPOT_ONLY-}" ] || case "$*" in *"provisioning-model SPOT"*) true ;; *) false ;; esac; then
        echo "ERROR: (gcloud.compute.instances.create) [ZONE_RESOURCE_POOL_EXHAUSTED] A $t VM instance is currently unavailable" >&2
        exit 1
      fi ;;
    esac ;;
  *"instances stop"*) echo TERMINATED >"$FAKE_STATE/status" ;;
  *"instances start"*)
    sleep "${FAKE_SLOW:-0}"
    t=$(cat "$FAKE_STATE/type" 2>/dev/null || echo "${FAKE_TYPE:-c2d-standard-8}")
    if [ -n "${FAKE_FAIL_OTHER-}" ]; then echo "ERROR: (gcloud.compute.instances.start) $FAKE_FAIL_OTHER" >&2; exit 1; fi
    case ",${FAKE_GCLOUD_FAIL_TYPES-}," in *",$t,"*)
      if [ "$(cat "$FAKE_STATE/prov" 2>/dev/null || echo SPOT)" = SPOT ] || [ -z "${FAKE_FAIL_SPOT_ONLY-}" ]; then
        echo "ERROR: (gcloud.compute.instances.start) Could not fetch resource: - The zone 'projects/example-proj/zones/asia-south1-a' does not have enough resources available to fulfill the request. A $t VM instance is currently unavailable in the asia-south1-a zone. [${FAKE_FAIL_WORD:-ZONE_RESOURCE_POOL_EXHAUSTED}]" >&2
        exit 1
      fi ;;
    esac
    echo RUNNING >"$FAKE_STATE/status" ;;
  *"instances describe"*"value(disks[0].diskSizeGb)"*) echo "${FAKE_DISK_GB-200}" ;;
  *"instances describe"*"value(status)"*) echo "${FAKE_STATUS-}" ;;
  *"instances list"*) [ -z "$FAKE_VMS" ] || echo "$FAKE_VMS" ;;
  *"instances describe"*"labels.fleet-role"*) [ -z "${FAKE_ROLE-runner}" ] || echo "${FAKE_ROLE-runner}" ;;
esac
exit 0
FAKE
# shellcheck disable=SC2016
printf '#!/bin/sh\necho "ssh $*" >>"$FAKE_LOG"\nexit "${FAKE_SSH_RC:-0}"\n' >"$t/bin2/ssh"
chmod +x "$t/bin2/gcloud" "$t/bin2/ssh"
live() { FAKE_STATE=${FAKE_STATE:-$t/state0} FAKE_LOG=$t/live.log PATH="$t/bin2:$PATH" "$here/fleet-gcp" "$@" 2>&1; }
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
# up --devpods on a host that exists checks the disk it has, not --disk
FAKE_ROLE=devpods FAKE_STATUS=TERMINATED FAKE_DISK_GB=169 live_fails devpods-disk-there "devpods-1's disk has 169 GB, too small for 25 devpods" \
  up devpods devpods-1 --ssh-key "$t/key.pub" --devpods 25 --disk 500
lacks devpods-disk-there "$(cat "$t/live.log")" "add-metadata"
out=$(FAKE_ROLE=devpods FAKE_STATUS=TERMINATED FAKE_DISK_GB=170 FAKE_READY=ok FLEET_GCP_POLL=0 live up devpods devpods-1 --ssh-key "$t/key.pub" --devpods 25)
has devpods-disk-there-ok "$out" "devpods-1 is ready"
has devpods-disk-there-ok "$(cat "$t/live.log")" "fleet-devpods=25,"
: >"$t/live.log"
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

# start: machine-type fallback on a fake gcloud with state (type, status, provisioning, labels)
sn=0
vm() { # vm TYPE: a fresh stopped VM state dir, in $state
  sn=$((sn + 1)); state=$t/state$sn; mkdir "$state"
  echo TERMINATED >"$state/status"; echo "$1" >"$state/type"; : >"$t/live.log"
  export FAKE_ROLE=build
}
starts() { grep -c "instances start" "$t/live.log" || true; }
vm c2d-standard-8
out=$(FAKE_STATE=$state live start build-1 --project example-proj)
has start-first "$out" "build-1 started on c2d-standard-8"
lacks start-first "$(cat "$t/live.log")" "set-machine-type"

vm c2d-standard-8
out=$(FAKE_GCLOUD_FAIL_TYPES=c2d-standard-8,n2d-standard-8 FAKE_STATE=$state live start build-1)
has fallthrough "$out" "no capacity for c2d-standard-8"
has fallthrough "$out" "no capacity for n2d-standard-8"
has fallthrough "$out" "build-1 started on n2-standard-8"
has fallthrough "$(cat "$t/live.log")" "set-machine-type build-1 --zone asia-south1-a --machine-type n2d-standard-8"
has fallthrough "$(cat "$t/live.log")" "set-machine-type build-1 --zone asia-south1-a --machine-type n2-standard-8"
lacks fallthrough "$(cat "$t/live.log")" "e2-standard-8"
# the other capacity wordings
for w in STOCKOUT ZONE_RESOURCE_POOL_EXHAUSTED_WITH_DETAILS "does not have enough resources available" "is currently unavailable"; do
  vm c2d-standard-8
  has wording "$(FAKE_FAIL_WORD=$w FAKE_GCLOUD_FAIL_TYPES=c2d-standard-8 FAKE_STATE=$state live start build-1)" "build-1 started on n2d-standard-8"
done
# a non-capacity error stops at once, printed, with no further type tried
vm c2d-standard-8
out=$(FAKE_FAIL_OTHER="PERMISSION_DENIED: example denied" FAKE_STATE=$state live_fails start-other "PERMISSION_DENIED: example denied" start build-1)
lacks start-other "$(cat "$t/live.log")" "set-machine-type"
if [ "$(starts)" = 1 ]; then echo "ok   start-other: one attempt"; else echo "FAIL start-other: $(starts) attempts"; fails=$((fails + 1)); fi
# a type the zone lacks, or with too little memory, is skipped with a note
vm c2d-standard-8
out=$(FAKE_ABSENT=c2d-standard-8 FAKE_MEM_MB=32768 FAKE_STATE=$state live start build-1)
has skip-absent "$out" "c2d-standard-8 is not offered in asia-south1-a; skipping it"
has skip-absent "$out" "build-1 started on n2d-standard-8"
vm c2d-standard-8
out=$(FAKE_MEM_MB=16384 FAKE_STATE=$state live start build-1) && echo "FAIL skip-small: started" && fails=$((fails + 1))
has skip-small "$out" "under 32768 MB"
# the preferred type is tried first again on the next start, and --types / the label set the list
vm n2-standard-8
out=$(FAKE_LABEL_TYPES=c2d-8_n2d-8_n2-8 FAKE_LABEL_PREFERRED=c2d-8 FAKE_STATE=$state live start build-1)
has preferred-first "$out" "build-1 started on c2d-standard-8"
has preferred-first "$(cat "$t/live.log")" "set-machine-type build-1 --zone asia-south1-a --machine-type c2d-standard-8"
vm c2d-standard-8
out=$(FAKE_LABEL_TYPES=c2d-8_n2d-8 FAKE_LABEL_PREFERRED=c2d-8 FAKE_GCLOUD_FAIL_TYPES=c2d-standard-8,n2d-standard-8 FAKE_STATE=$state live_fails label-list "no capacity in asia-south1-a for any of: c2d-standard-8 n2d-standard-8" start build-1)
lacks label-list "$(cat "$t/live.log")" "n2-standard-8"
vm c2d-standard-8
out=$(FAKE_STATE=$state live start build-1 --types t2d-standard-8,e2-standard-8)
has types-flag "$out" "build-1 started on t2d-standard-8"
fails_with types-bad "is not a machine type name" start build-1 --dry-run --types 'Bad_Type'
# every type out: spot only unless --ondemand-fallback
vm c2d-standard-8
all=c2d-standard-8,n2d-standard-8,n2-standard-8,e2-standard-8,t2d-standard-8
out=$(FAKE_GCLOUD_FAIL_TYPES=$all FAKE_FAIL_SPOT_ONLY=1 FAKE_STATE=$state live_fails all-out "no capacity in asia-south1-a for any of" start build-1)
lacks all-out "$(cat "$t/live.log")" "set-scheduling"
vm c2d-standard-8
out=$(FAKE_GCLOUD_FAIL_TYPES=$all FAKE_FAIL_SPOT_ONLY=1 FAKE_STATE=$state live start build-1 --ondemand-fallback)
has ondemand "$out" "ON-DEMAND (STANDARD)"
has ondemand "$out" "build-1 started on c2d-standard-8"
has ondemand "$(cat "$t/live.log")" "set-scheduling build-1 --zone asia-south1-a --provisioning-model STANDARD"
has ondemand "$(cat "$t/live.log")" "--update-labels fleet-ondemand=true"
# the next start puts it back to SPOT before trying
echo STANDARD >"$state/prov"; echo true >"$state/ondemand"; echo TERMINATED >"$state/status"; : >"$t/live.log"
out=$(FAKE_STATE=$state live start build-1)
has back-to-spot "$(cat "$t/live.log")" "set-scheduling build-1 --zone asia-south1-a --provisioning-model SPOT --instance-termination-action STOP"
has back-to-spot "$(cat "$t/live.log")" "--remove-labels fleet-ondemand"
if [ "$(cat "$state/prov")" = SPOT ]; then echo "ok   back-to-spot: SPOT"; else echo "FAIL back-to-spot: $(cat "$state/prov")"; fails=$((fails + 1)); fi
# a running VM is left alone, a runner is not resized
vm c2d-standard-8; echo RUNNING >"$state/status"
has start-running "$(FAKE_STATE=$state live start build-1)" "already running on c2d-standard-8"
lacks start-running "$(cat "$t/live.log")" "instances start"
vm c2d-standard-8
FAKE_ROLE=runner FAKE_GCLOUD_FAIL_TYPES=c2d-standard-8 FAKE_STATE=$state live_fails start-runner "no capacity in asia-south1-a for any of: c2d-standard-8" start runner-1
lacks start-runner "$(cat "$t/live.log")" "set-machine-type"
# --dry-run runs nothing, and shows the commands
unset FAKE_ROLE
out=$(fg start build-1 --dry-run --role build --project example-proj 2>&1)
has start-dry "$out" "gcloud compute machine-types list --zones asia-south1-a --project example-proj --filter name=c2d-standard-8"
has start-dry "$out" "gcloud compute instances start build-1 --zone asia-south1-a --project example-proj --quiet"
# up: the types, the labels, the fallback on create
out=$(fg up build build-1 --dry-run --ssh-key "$t/key.pub" --spot --types n2-standard-8,e2-standard-8 2>&1)
has up-types "$out" "--machine-type n2-standard-8"
has up-types "$out" "fleet-types=n2-8_e2-8,fleet-preferred=n2-8"
out=$(fg up build build-1 --dry-run --ssh-key "$t/key.pub" 2>&1)
has up-default "$out" "--machine-type c2d-standard-8"
has up-default "$out" "fleet-types=c2d-8_n2d-8_n2-8_e2-8_t2d-8,fleet-preferred=c2d-8"
vm c2d-standard-8
: >"$t/live.log"
out=$(FAKE_FAIL_CREATE=c2d-standard-8,n2d-standard-8 FAKE_READY=ok FAKE_STATUS='' FAKE_ROLE=build live up build build-1 --ssh-key "$t/key.pub" --spot)
has up-fallback "$out" "build-1 created on n2-standard-8"
has up-fallback "$(cat "$t/live.log")" "instances create build-1 --zone asia-south1-a --machine-type n2d-standard-8"
has up-fallback "$(cat "$t/live.log")" "instances create build-1 --zone asia-south1-a --machine-type n2-standard-8"
vm c2d-standard-8
out=$(FAKE_FAIL_CREATE=$all FAKE_FAIL_SPOT_ONLY=1 FAKE_READY=ok FAKE_STATUS='' live_fails up-all-out "no capacity in asia-south1-a for any of" up build build-1 --ssh-key "$t/key.pub" --spot)
out=$(FAKE_FAIL_CREATE=$all FAKE_FAIL_SPOT_ONLY=1 FAKE_READY=ok FAKE_STATUS='' FAKE_ROLE=build live up build build-1 --ssh-key "$t/key.pub" --spot --ondemand-fallback)
has up-ondemand "$out" "ON-DEMAND"
lacks up-ondemand "$(tail -1 "$t/live.log" | grep 'instances create')" "--provisioning-model SPOT"
unset FAKE_ROLE

# user flags
fails_with users-same "must differ" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --agent-user fleet
fails_with users-bad "not a valid user name" up runner runner-1 --dry-run --ssh-key "$t/key.pub" --code-user Bad
has users "$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --ssh-user link --agent-user ag --code-user gitm --mirror-dir /srv/m 2>&1)" "fleet-ssh-user=link,fleet-agent-user=ag,fleet-code-user=gitm,fleet-mirror-dir=/srv/m"
has users-alias "$(fg up runner runner-1 --dry-run --ssh-key "$t/key.pub" --user link 2>&1)" "fleet-ssh-user=link"

# the startup script: the users, sudoers, mirror dir and sshd, checked for in its text
# shellcheck disable=SC2016
for pat in 'printf '"'"'%s ALL=(%s) NOPASSWD: ALL\n'"'"'' "visudo -cqf" 'install -o root -g root -m 0440' 'PermitUserRC no' 'AllowUsers $user' \
  'AuthorizedKeysFile $keys/%u' 'keys=/etc/ssh/authorized_keys ' 'GatewayPorts clientspecified' 'install -d -o root -g root -m 0755 /srv/fleet' \
  'useradd --system --user-group -M -d /nonexistent -s /usr/sbin/nologin' \
  'useradd -u "$uid" -g "$gid" -d "$home" -M -s /usr/sbin/nologin "$agent"' 'usermod -l "$agent" "$user"' '*env_reset*' 'report_to config'; do
  has startup-users "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

# sshd: the drop-ins' Include goes before any setting of the main config (sshd keeps the first value),
# once, with the old one commented out; the drop-in sorts first and its ClientAlive is checked with sshd -T
# shellcheck disable=SC1090
source <(sed -n '/^sshd_include_first() {/,/^}/p' "$here/fleet-gcp-startup.sh")
inc='Include /etc/ssh/sshd_config.d/*.conf'
printf '# image config\nClientAliveInterval 420\n%s\nPort 22\n' "$inc" >"$t/sshd_config"
sshd_include_first "$t/sshd_config"
has sshd-include "$(head -1 "$t/sshd_config")" "$inc"
has sshd-include-old "$(cat "$t/sshd_config")" "# moved to the top by fleet-gcp-startup.sh: $inc"
if [ "$(grep -cx "$(printf '%s' "$inc" | sed 's/[.*/]/\\&/g')" "$t/sshd_config")" = 1 ]; then echo "ok   sshd-include: once"; else echo "FAIL sshd-include: not once"; fails=$((fails + 1)); fi
cp "$t/sshd_config" "$t/sshd_config.1"
sshd_include_first "$t/sshd_config"
if cmp -s "$t/sshd_config" "$t/sshd_config.1"; then echo "ok   sshd-include: idempotent"; else echo "FAIL sshd-include: changed on rerun"; fails=$((fails + 1)); fi
printf '#c\n\n%s\nClientAliveInterval 420\n' "$inc" >"$t/sshd_config.2"
cp "$t/sshd_config.2" "$t/sshd_config.3"
sshd_include_first "$t/sshd_config.2"
if cmp -s "$t/sshd_config.2" "$t/sshd_config.3"; then echo "ok   sshd-include: first already"; else echo "FAIL sshd-include: rewrote a config whose Include is first"; fails=$((fails + 1)); fi
# shellcheck disable=SC2016
for pat in 'drop=/etc/ssh/sshd_config.d/00-fleet.conf' 'rm -f /etc/ssh/sshd_config.d/10-fleet.conf' 'ClientAliveInterval 15' 'ClientAliveCountMax 4' \
  'sshd_include_first /etc/ssh/sshd_config' '[ "$got" = "clientalivecountmax 4 clientaliveinterval 15 " ]'; do
  has startup-sshd "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done
if command -v sshd >/dev/null && ssh-keygen -q -t ed25519 -N '' -f "$t/hostkey" </dev/null >/dev/null; then
  mkdir "$t/sshd.d"
  printf 'ClientAliveInterval 15\nClientAliveCountMax 4\n' >"$t/sshd.d/00-fleet.conf"
  printf 'ClientAliveInterval 420\nInclude %s/sshd.d/*.conf\n' "$t" >"$t/sshd_main"
  has sshd-T-before "$(sshd -T -f "$t/sshd_main" -h "$t/hostkey" 2>&1)" "clientaliveinterval 420"
  sed -i "s|^Include .*|Include /etc/ssh/sshd_config.d/*.conf|" "$t/sshd_main"
  sshd_include_first "$t/sshd_main"
  sed -i "s|/etc/ssh/sshd_config.d/|$t/sshd.d/|" "$t/sshd_main"
  has sshd-T-after "$(sshd -T -f "$t/sshd_main" -h "$t/hostkey" 2>&1)" "clientaliveinterval 15"
else echo "skip sshd -T (no sshd)"; fi

# A devpods host's sshd takes fleetd's links that come at one moment: 60 ssh connections at once, as
# after a restart of fleetd with 25 devpods (one connection for each docker command, none shared).
# With sshd's default MaxStartups some are refused; with the startup script's none is.
# shellcheck disable=SC2016
has startup-sshd-starts "$(cat "$here/fleet-gcp-startup.sh")" '[ "$role" != devpods ] || echo "MaxStartups $devpods_starts" >>"$tmp"'
starts=$(sed -n 's/^devpods_starts=\([0-9:]*\) .*/\1/p' "$here/fleet-gcp-startup.sh")
# burst CONF: refused of 60 sessions begun at one moment on an sshd of this user's with CONF
burst() {
  local d=$t/burst i pid go n=60
  rm -rf "$d" && mkdir "$d"
  printf 'Port %s\nListenAddress 127.0.0.1\nHostKey %s\nPidFile %s\nAuthorizedKeysFile %s\nUsePAM no\nStrictModes no\nPasswordAuthentication no\nKbdInteractiveAuthentication no\nAllowUsers %s\n%s\n' \
    "$port" "$t/hostkey" "$d/pid" "$t/userkey.pub" "$(id -un)" "$1" >"$d/conf"
  "$(command -v sshd)" -f "$d/conf" -D -E "$d/log" &
  pid=$!
  for i in $(seq 50); do grep -q 'Server listening' "$d/log" 2>/dev/null && break; sleep 0.1; done
  go=$d/go
  for i in $(seq $n); do
    (
      while [ ! -e "$go" ]; do sleep 0.01; done
      ssh -F none -p "$port" -i "$t/userkey" -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=no \
        -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -T 127.0.0.1 'sleep 2' </dev/null >/dev/null 2>&1 && touch "$d/ok.$i"
    ) &
  done
  sleep 1 && touch "$go"
  for i in $(seq 100); do [ "$(jobs -rp | grep -vcx "$pid")" = 0 ] && break; sleep 0.1; done
  kill "$pid" 2>/dev/null; wait 2>/dev/null
  n=$((n - $(find "$d" -name 'ok.*' | wc -l)))
  echo "$n"
}
if command -v sshd >/dev/null && [ -n "$starts" ] && ssh-keygen -q -t ed25519 -N '' -f "$t/userkey" </dev/null >/dev/null; then
  port=$((20000 + RANDOM % 20000))
  n=$(burst '')
  if [ "$n" -gt 0 ]; then echo "ok   sshd-burst: $n of 60 refused at sshd's defaults"; else echo "FAIL sshd-burst: none refused at sshd's defaults (no fault shown)"; fails=$((fails + 1)); fi
  n=$(burst "MaxStartups $starts")
  if [ "$n" = 0 ]; then echo "ok   sshd-burst: none of 60 refused with MaxStartups $starts"; else echo "FAIL sshd-burst: $n of 60 refused with MaxStartups $starts"; fails=$((fails + 1)); fi
else echo "skip sshd burst (no sshd)"; fi

# mirror_dirs: a new dir, a second run, and one an earlier version left open (0755, setgid), without
# root: this user is the code user, a group of theirs the agents', and what needs root is a stub
# shellcheck disable=SC1090
source <(sed -n '/^mirror_dirs() {/,/^}/p' "$here/fleet-gcp-startup.sh")
# shellcheck disable=SC2329 # mirror_dirs calls them
mirror_run() (
  set -eEuo pipefail
  mirror_dir=$t/srv/mirror git_user=$(id -un) gid=$(id -G | tr ' ' '\n' | tail -1)
  die() { echo "die: $*"; exit 1; }
  note() { echo "note: $*"; }
  install() { :; } # /srv/fleet, root's
  stat() { if [ "$*" = "-c %U $t/srv" ]; then echo root; else command stat "$@"; fi; }
  chown() { echo "chown $1 at $(command stat -c %a "$mirror_dir")"; command chown "$@"; }
  mirror_dirs
  [ "$(command stat -c '%U %g %a' "$mirror_dir")" = "$git_user $gid 750" ] && echo closed
)
mkdir -m 0755 "$t/srv"
out=$(mirror_run 2>&1); has mirror-new "$out" closed; has mirror-new-never-open "$out" "at 700"
mkdir -m 0755 "$t/srv/mirror/a.git"
out=$(mirror_run 2>&1); has mirror-again "$out" closed; has mirror-again-group "$out" "at 750"
chgrp "$(id -g)" "$t/srv/mirror"; chmod 2755 "$t/srv/mirror"
out=$(mirror_run 2>&1); has mirror-old "$out" closed; has mirror-group-before-mode "$out" "at 2755"
has mirror-inside "$(stat -c %a "$t/srv/mirror/a.git") $(stat -c %a "$t/srv")" "755 755"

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
printf '#!/bin/sh\nexit 0\n' >"$t/bin3/systemctl" # the idle stop comes first: never this machine's own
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
printf fleet >"$t/md/fleet-ssh-user"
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

# A devpods host's functions, their paths moved under $t/pod and every command that touches the
# machine a stub that logs to $pod/log.
pod=$t/pod
mkdir -p "$pod/bin" "$pod/etc" "$pod/lib" "$pod/bridge" "$pod/sbin" "$pod/run"
# shellcheck disable=SC1090
source <({ for f in dpkg_mend install_packages devpod_disk devpod_net devpod_close devpod_quota_check devpod_final_check; do
    sed -n "/^$f() {/,/^}/p" "$here/fleet-gcp-startup.sh"
  done
  # the script it writes has a } of its own at the start of a line
  sed -n '/^idle_stop_timer() {/,/^  systemctl enable --now fleet-idle-stop.timer/p' "$here/fleet-gcp-startup.sh"; echo '}'; } | sed "s#/var/lib/docker#$pod/lib/docker#g; s#/etc/fstab#$pod/etc/fstab#g; s#/etc/systemd/system#$pod/etc#g
  s#/usr/local/sbin#$pod/sbin#g; s#/proc/sys/net/bridge#$pod/bridge#g; s#/run/fleet#$pod/run/fleet#g; s#/var/lib/dpkg#$pod/lib/dpkg#g; s#/var/lib/fleet-docker-install#$pod/lib/part#g; s#/etc/apt#$pod/etc/apt#g")
cat >"$pod/bin/stub" <<'STUB'
#!/bin/sh
c=${0##*/}
echo "$c $*" >>"$POD/log"
[ "$c" != "${POD_FAIL_CMD-}" ] || exit 1
case "$c $*" in *"${POD_FAIL:-no such command}"*) exit 1 ;; esac
case "$c $*" in
  "ip "*) echo "default via 192.0.2.1 dev ens4 proto dhcp" ;;
  *tables-restore*) sed "s/^/$c: /" >>"$POD/log" ;;
  *tables*" -C "*) [ -z "${POD_NO_JUMP-}" ] || exit 1 ;;
  "systemctl show"*) echo "${POD_REQUIRES-fleet-devpod-net.service var-lib-docker.mount}" ;;
  "findmnt "*) echo "xfs rw,relatime,${POD_QUOTA_OPT-prjquota}" ;;
  "swapon "*) printf '%s' "${POD_SWAP-}" ;;
  "curl "*" -o "*) : >"$POD/etc/apt/keyrings/docker.asc" ;;
  "curl "*) printf '%s' "${POD_SA-}" ;;
  "dpkg --audit") [ ! -e "$POD/half" ] || echo "docker-ce is half configured" ;;
  "dpkg --configure"*) [ -z "${POD_LOCKED-}" ] || exit 2; rm -f "$POD/half" ;;
  "dpkg --print-architecture") echo amd64 ;;
  "apt-cache madison"*) printf ' docker-ce | 5:29.0.1-1 | repo\n docker-ce | 5:28.5.2-1 | repo\n' ;;
  "apt-mark showhold") printf '%b' "${POD_HELD-docker-ce\ndocker-ce-cli\n}" ;;
  "docker ps"*) printf '%b' "${POD_PS-}" ;;
  "docker import"*) cat >/dev/null ;;
  "docker inspect"*) echo "$POD/upper" ;;
  "df "*"$POD/upper"*) printf '1B-blocks\n%s\n' "${POD_SIZE-5368709120}" ;;
  "df "*) if [ -e "$POD/lib/docker.xfs.new" ]; then printf 'Avail\n19G\n'; else printf 'Avail\n90G\n'; fi ;;
  "fallocate -l 6G"*) [ -n "${POD_UNHELD-}" ] || exit 1 ;;
  "fallocate "*) : >"$3" ;;
  "pgrep -x containerd-shim") [ -n "${POD_SHIM-}" ] || exit 1 ;;
  "pgrep "*) exit 1 ;;
esac
exit 0
STUB
chmod +x "$pod/bin/stub"
for c in ip iptables ip6tables iptables-restore ip6tables-restore modprobe systemctl findmnt swapon curl apt-mark apt-get \
  docker df fallocate mkfs.xfs pgrep logger dpkg dpkg-query apt-cache; do ln -s stub "$pod/bin/$c"; done
# shellcheck disable=SC2329,SC2034 # the functions under test call and read them
pod_run() ( # pod_run FUNCTION: its output, then "done" if it came to its end; $pod/log has the commands
  set -eEuo pipefail
  export POD=$pod PATH="$pod/bin:$PATH"
  : >"$pod/log"
  md_url=http://192.0.2.1 user=fleet idle_stop=1800 role=${POD_ROLE:-devpods} docker_major=28 devpods=${POD_DEVPODS-}
  die() { echo "die: $*"; exit 1; }
  log() { echo "log: $*"; }
  note() { log "$@"; }
  install() { # without root's owner and group
    local a=()
    while [ $# -gt 0 ]; do case $1 in -o | -g) shift 2 ;; *) a+=("$1"); shift ;; esac; done
    command install "${a[@]}"
  }
  "$1"
  echo 'done'
)

# devpod_disk: a new host, a second start, and a restart between fallocate and mv
: >"$pod/etc/fstab"
out=$(pod_run devpod_disk 2>&1); has pod-disk-new "$out" "done"
has pod-disk-new "$(cat "$pod/log")" "fallocate -l 70G $pod/lib/docker.xfs.new"
has pod-disk-new "$(cat "$pod/etc/fstab")" "$pod/lib/docker.xfs $pod/lib/docker xfs loop,pquota,nofail 0 0"
has pod-disk-new "$(cat "$pod/etc/docker.service.d/10-fleet-disk.conf")" "RequiresMountsFor=$pod/lib/docker"
out=$(pod_run devpod_disk 2>&1); has pod-disk-again "$out" "done"
lacks pod-disk-again "$(cat "$pod/log")" "mkfs.xfs"
has pod-disk-again "lines: $(grep -c . "$pod/etc/fstab")" "lines: 1"
mv "$pod/lib/docker.xfs" "$pod/lib/docker.xfs.new"
out=$(pod_run devpod_disk 2>&1); has pod-disk-restart "$out" "done"
has pod-disk-restart "$(cat "$pod/log")" "fallocate -l 70G"
mv "$pod/lib/docker.xfs" "$pod/lib/kept"; mkdir "$pod/lib/docker/overlay2"
has pod-disk-old-docker "$(pod_run devpod_disk 2>&1)" "die: docker has data in"
rmdir "$pod/lib/docker/overlay2"; mv "$pod/lib/kept" "$pod/lib/docker.xfs"
# at every start: docker's disk (90 GB here) is checked against the devpods the host is for
has pod-disk-25 "$(POD_DEVPODS=25 pod_run devpod_disk 2>&1)" "docker's disk has 90 GB, and 25 devpods of 5 GB with the image and its build need 140 GB"
has pod-disk-25 "$(POD_DEVPODS=25 pod_run devpod_disk 2>&1)" "done"
lacks pod-disk-15 "$(POD_DEVPODS=15 pod_run devpod_disk 2>&1)" "docker's disk has"
lacks pod-disk-none "$(pod_run devpod_disk 2>&1)" "docker's disk has"

# devpod_net: the unit, the script it installs, and a second start that changes nothing
POD_FAIL="is-active --quiet fleet-devpod-net"; export POD_FAIL
out=$(pod_run devpod_net 2>&1); unset POD_FAIL
has pod-net "$out" "done"
has pod-net "$(cat "$pod/log")" "systemctl restart fleet-devpod-net"
has pod-net-unit "$(cat "$pod/etc/fleet-devpod-net.service")" "RequiredBy=docker.service"
has pod-net-unit "$(cat "$pod/etc/fleet-devpod-net.service")" "Before=docker.service"
out=$(pod_run devpod_net 2>&1); has pod-net-again "$out" "done"
lacks pod-net-again "$(cat "$pod/log")" "restart"
# shellcheck disable=SC2329 # pod_run calls it
pod_rules() { "$pod/sbin/fleet-devpod-net"; }
out=$(POD_NO_JUMP=1 pod_run pod_rules 2>&1); log=$(cat "$pod/log")
has pod-rules "$out" "done"
for net in 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 169.254.0.0/16 172.16.0.0/12 192.168.0.0/16; do
  has pod-rules "$log" "iptables-restore: -A FLEET-DEVPODS-RAW -d $net -j DROP"
done
has pod-rules "$log" "iptables-restore: -A FLEET-DEVPODS-RAW -i ens4 -j RETURN"
has pod-rules "$log" "iptables-restore: -A FLEET-DEVPODS-BRIDGE -m physdev --physdev-is-bridged -j DROP"
has pod-rules "$log" "ip6tables-restore: -A FLEET-DEVPODS-RAW -j DROP"
has pod-rules "$log" "iptables -w -t raw -I PREROUTING 1 -j FLEET-DEVPODS-RAW"
has pod-rules "$log" "iptables -w -t mangle -I FORWARD 1 -j FLEET-DEVPODS-BRIDGE"
has pod-rules "$log" "iptables -w -t filter -I INPUT 1 -j FLEET-DEVPODS-IN"
has pod-rules "$log" "ip6tables -w -t raw -I PREROUTING 1 -j FLEET-DEVPODS-RAW"
has pod-rules "$(cat "$pod/bridge/bridge-nf-call-iptables" "$pod/bridge/bridge-nf-call-ip6tables" | paste -sd,)" "1,1"
out=$(pod_run pod_rules 2>&1); log=$(cat "$pod/log")
has pod-rules-again "$out" "done"
lacks pod-rules-again "$log" " -I "
lacks pod-rules-one-step "$log" " -F "
lacks pod-rules-one-step "$log" "tables -w -t raw -A"
for c in iptables-restore ip6tables-restore; do
  lacks "pod-rules-fail $c" "$(POD_FAIL_CMD=$c pod_run pod_rules 2>&1)" "done"
done

# devpod_final_check: ok only when all of it holds, and the quota check leaves nothing behind
mkdir "$pod/upper"
out=$(pod_run devpod_final_check 2>&1); log=$(cat "$pod/log")
has pod-check "$out" "done"
has pod-check-quota "$log" "docker create --name fleet-quota-check --network none"
has pod-check-quota "$log" "fallocate -l 6G $pod/upper/fill"
has pod-check-quota "$(tail -n 4 <<<"$log")" "docker rmi fleet-quota-check"
check_dies() { has "pod-check $1" "$(pod_run devpod_final_check 2>&1)" "die: $1"; }
POD_SWAP=/swapfile check_dies "swap is on"
POD_QUOTA_OPT=noquota check_dies "docker's data is not on xfs with project quotas"
POD_FAIL="is-active --quiet fleet-devpod-net" check_dies "fleet-devpod-net is not active"
POD_REQUIRES=var-lib-docker.mount check_dies "docker would start without the devpods' rules or disk"
POD_FAIL="iptables -w -t raw -C PREROUTING" check_dies "the devpods' rules are not in use"
POD_FAIL="-d 169.254.0.0/16" check_dies "the metadata server is not closed to devpods"
POD_FAIL="mangle -C FORWARD" check_dies "devpods of one bridge are not closed to each other"
POD_FAIL="--physdev-is-bridged" check_dies "devpods of one bridge are not closed to each other"
POD_FAIL="-C INPUT" check_dies "this host is not closed to devpods"
POD_FAIL_CMD=ip6tables check_dies "IPv6 is not closed to devpods"
echo 0 >"$pod/bridge/bridge-nf-call-ip6tables"; check_dies "bridged traffic does not pass ip6tables"
echo 1 >"$pod/bridge/bridge-nf-call-ip6tables"
POD_FAIL="is-active --quiet docker" check_dies "docker does not run"
POD_FAIL="docker create" check_dies "docker cannot make the container of the quota check"
POD_SIZE=75161927680 check_dies "a container is not held to 5 GB"
POD_SIZE='' check_dies "a container is not held to 5 GB"
POD_UNHELD=1 check_dies "a container is not held to 5 GB"
has pod-check-quota-clean "$(cat "$pod/log")" "docker rmi fleet-quota-check"
POD_HELD='docker-ce-cli\n' check_dies "docker-ce is not held"
POD_FAIL="is-enabled --quiet apt-daily-upgrade.timer" check_dies "automatic updates are off"
POD_SA=default/ check_dies "this VM has a service account"

# a failed check stops the containers, then docker, and only then reports; the head of the script as it is
# shellcheck disable=SC1090,SC2030,SC2031,SC2317,SC2329,SC2034
closed_by() ( # closed_by COMMAND: what runs when COMMAND ends the check
  export POD=$pod PATH="$pod/bin:$PATH" POD_PS='c1\nc2\n'
  : >"$pod/log"
  set -eEuo pipefail
  source <(grep -E "^(on_fail=|failed_line=|die\(\)|trap 'failed_line)" "$here/fleet-gcp-startup.sh")
  log() { :; }
  report_to() { echo "report $1 $2" >>"$pod/log"; }
  report() { report_to ready "$1"; }
  on_fail=devpod_close
  "$@"
)
closed_by die "swap is on"; log=$(cat "$pod/log")
has pod-close "$(paste -sd'|' <<<"$log")" "docker stop -t 10 c1 c2|systemctl stop docker.socket docker.service|report error swap is on|report ready failed"
closed_by false; log=$(cat "$pod/log")
has pod-close-err "$(paste -sd'|' <<<"$log")" "docker stop -t 10 c1 c2|systemctl stop docker.socket docker.service|report error a command failed in line"
# shellcheck disable=SC2016
has pod-close-main "$(cat "$here/fleet-gcp-startup.sh")" 'if [ "$role" = devpods ]; then on_fail=devpod_close; devpod_final_check; on_fail=:; fi'
has pod-hold "$(sed -n '/^devpod_host() {/,/^}/p' "$here/fleet-gcp-startup.sh")" "apt-mark hold docker-ce docker-ce-cli"

# the idle stop: 31 minutes after the last busy minute it stops the VM, unless something is busy now
out=$(pod_run idle_stop_timer 2>&1); has pod-idle "$out" "done"
# shellcheck disable=SC2329 # pod_run calls it
idle_now() { echo $(($(date +%s) - 1860)) >"$pod/run/fleet-idle-stop.busy"; "$pod/sbin/fleet-idle-stop"; }
idle_stops() { pod_run idle_now >/dev/null 2>&1; has "pod-idle $1" "$(cat "$pod/log")" "systemctl poweroff"; }
idle_stays() { pod_run idle_now >/dev/null 2>&1; lacks "pod-idle $1" "$(cat "$pod/log")" "systemctl poweroff"; }
idle_stops "nothing runs"
POD_PS='c1\n' idle_stays "a container"
POD_FAIL_CMD=docker idle_stays "docker runs and fails"
POD_FAIL_CMD=docker POD_FAIL="is-active --quiet docker" POD_SHIM=1 idle_stays "docker is down, a container is not"
POD_FAIL_CMD=docker POD_FAIL="is-active --quiet docker" idle_stops "docker is stopped"
# docker fails: a devpods host waits 6 hours, then says why and stops; an answer in between starts them anew
fails_since() { echo $(($(date +%s) - $1)) >"$pod/run/fleet-idle-stop.failing"; }
fails_since 21000; POD_FAIL_CMD=docker idle_stays "docker fails for under 6 hours"
fails_since 21700; POD_FAIL_CMD=docker idle_stops "docker fails for 6 hours"
has pod-idle-says "$(cat "$pod/log")" "docker had not answered for 6 hours"
fails_since 21700; POD_PS='c1\n' idle_stays "docker answers again"
if [ -e "$pod/run/fleet-idle-stop.failing" ]; then echo "FAIL pod-idle: the 6 hours go on"; fails=$((fails + 1)); fi
has pod-idle-limit "$(cat "$pod/sbin/fleet-idle-stop")" "timeout -k 5 30 docker ps -q"
# any other host stops itself when docker fails, as it always did
POD_ROLE=build pod_run idle_stop_timer >/dev/null 2>&1
POD_FAIL_CMD=docker idle_stops "docker fails on a build host"
POD_PS='c1\n' idle_stays "a container on a build host"

# a restart in the middle of an install: dpkg is mended first, and docker's install done again until it is over
mkdir -p "$pod/lib/dpkg/updates" "$pod/etc/apt/keyrings" "$pod/etc/apt/sources.list.d"
out=$(pod_run dpkg_mend 2>&1); has pod-mend-whole "$out" "done"; lacks pod-mend-whole "$(cat "$pod/log")" "dpkg --configure"
: >"$pod/half"; out=$(pod_run dpkg_mend 2>&1); has pod-mend "$out" "done"; has pod-mend "$(cat "$pod/log")" "dpkg --configure -a"
: >"$pod/half"; out=$(POD_LOCKED=1 FLEET_MEND_POLL=0 pod_run dpkg_mend 2>&1); rm -f "$pod/half"
has pod-mend-locked "$out" "going on"; has pod-mend-locked "$out" "done"
out=$(pod_run install_packages 2>&1); has pod-install-there "$out" "done"; lacks pod-install-there "$(cat "$pod/log")" "apt-get install"
: >"$pod/lib/part"; out=$(POD_FAIL="apt-get install" pod_run install_packages 2>&1); lacks pod-install-cut "$out" "done"
[ -e "$pod/lib/part" ] || { echo "FAIL pod-install-cut: the next start would skip docker's install"; fails=$((fails + 1)); }
out=$(pod_run install_packages 2>&1); has pod-install-again "$out" "done"
has pod-install-again "$(cat "$pod/log")" "docker-ce=5:28.5.2-1"
if [ -e "$pod/lib/part" ]; then echo "FAIL pod-install-again: never over"; fails=$((fails + 1)); fi
has startup-order "$(grep -E '^(idle_stop_timer|dpkg_mend|install_packages|if .*devpod_disk)' "$here/fleet-gcp-startup.sh" | cut -d' ' -f1 | paste -sd' ')" "idle_stop_timer dpkg_mend if install_packages"

# start of a devpods host waits for the ready of this start, and sets no metadata
mkdir -p "$t/state-pod"
pod_start() { FAKE_STATE=$t/state-pod FAKE_ROLE=devpods FAKE_TYPE=e2-highmem-4 FLEET_GCP_POLL=0 live start devpods-1 "$@"; }
: >"$t/live.log"
out=$(FAKE_STATUS=TERMINATED FAKE_AT=2026-01-02T03:04:25 FAKE_READY=ok pod_start && echo came-back)
has pod-start "$out" "came-back"
lacks pod-start "$(cat "$t/live.log")" "add-metadata"
rm -f "$t/state-pod/status"
has pod-start-stopped "$(FAKE_STATUS=TERMINATED FAKE_STOPPED="docker had not answered" FAKE_AT=2026-01-02T03:04:25 FAKE_READY=ok pod_start)" "devpods-1 stopped itself: docker had not answered"
has pod-start "$(cat "$t/live.log")" "--query-path fleet/ready"
rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=TERMINATED FAKE_AT=2026-01-02T03:04:25 pod_start && echo came-back)
has pod-start-failed "$out" "the startup script failed"
lacks pod-start-failed "$out" "came-back"
: >"$t/live.log"; rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=RUNNING FAKE_AT=2026-01-02T03:04:05 FAKE_READY=ok pod_start && echo came-back)
has pod-start-running "$out" "came-back"
lacks pod-start-running "$(cat "$t/live.log")" "add-metadata"
rm -f "$t/state-pod/status"
for at in 2026-01-02T03:04:04 2026-01-01T23:59:59 ''; do
  rm -f "$t/state-pod/status"
  out=$(FAKE_STATUS=TERMINATED FAKE_AT=$at FAKE_READY=ok FLEET_GCP_WAIT=1 pod_start)
  has "pod-start-stale '$at'" "$out" "not ready after 1s"
done
# a wake ends in time: still starting is no failure, a failed check is one
rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=TERMINATED FAKE_AT='' FAKE_READY=ok FLEET_GCP_WAKE_WAIT=1 pod_start --wake && echo came-back)
has pod-wake-slow "$out" "still starting"; has pod-wake-slow "$out" "came-back"
rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=TERMINATED FAKE_AT=2026-01-02T03:04:25 pod_start --wake && echo came-back)
has pod-wake-failed "$out" "the startup script failed"; lacks pod-wake-failed "$out" "came-back"
rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=TERMINATED FAKE_AT=2026-01-02T03:04:25 FAKE_READY=ok pod_start --wake && echo came-back)
has pod-wake-ready "$out" "came-back"; lacks pod-wake-ready "$out" "still starting"
: >"$t/live.log"; rm -f "$t/state-pod/status"
out=$(FAKE_STATUS=TERMINATED FAKE_DENIED=1 FAKE_READY=ok pod_start && echo came-back)
has pod-start-denied "$out" "compute.instances.getGuestAttributes"
lacks pod-start-denied "$out" "came-back"
lacks pod-start-denied "$(cat "$t/live.log")" "instances start"
: >"$t/live.log"
FAKE_STATE=$t/state-pod FAKE_ROLE=build FAKE_STATUS=TERMINATED live start build-1 >/dev/null
lacks start-build-no-wait "$(cat "$t/live.log")" "fleet/ready"

# A stopped devpods host moves between its two types at a start, with --wake too: the preferred type
# first each time, the other when it has no room, and back once it has.
mkdir -p "$t/state-pod2"
pod2() { FAKE_STATE=$t/state-pod2 FAKE_ROLE=devpods FAKE_LABEL_TYPES=n2d-highmem-8_e2-highmem-8 FAKE_LABEL_PREFERRED=n2d-highmem-8 \
  FAKE_STATUS=TERMINATED FAKE_AT=${FAKE_AT-2026-01-02T03:04:25} FAKE_READY=ok FLEET_GCP_POLL=${FLEET_GCP_POLL-0} live start devpods-1 "$@"; }
echo n2d-highmem-8 >"$t/state-pod2/type"
for w in --wake ''; do
  rm -f "$t/state-pod2/status"
  out=$(FAKE_GCLOUD_FAIL_TYPES=n2d-highmem-8 pod2 $w && echo came-back)
  has "pod-types-away${w}" "$out" "no capacity for n2d-highmem-8"; has "pod-types-away${w}" "$out" "devpods-1 started on e2-highmem-8"
  has "pod-types-away${w}" "$out" "came-back"
  rm -f "$t/state-pod2/status"
  out=$(FAKE_GCLOUD_FAIL_TYPES=e2-highmem-8 pod2 $w && echo came-back)
  has "pod-types-back${w}" "$out" "devpods-1 started on n2d-highmem-8"; has "pod-types-back${w}" "$out" "came-back"
done
# A type under 32 GB is never chosen for a devpods host, and fleet-gcp.md says what is said then.
rm -f "$t/state-pod2/status"
out=$(FAKE_MEM_MB=16384 pod2 2>&1; echo "rc=$?")
has pod-types-small "$out" "fleet-gcp: n2d-highmem-8 has 16384 MB, under 32768 MB (FLEET_GCP_MIN_MEM_MB); skipping it"
has pod-types-small "$out" "no capacity in asia-south1-a for any of: n2d-highmem-8 e2-highmem-8"; lacks pod-types-small "$out" "rc=0"
doc=$(tr '\n' ' ' <"$here/fleet-gcp.md" | tr -s ' ')
has doc-small "$doc" '"fleet-gcp: <type> has <n> MB, under 32768 MB (FLEET_GCP_MIN_MEM_MB); skipping it"'
has doc-small "$doc" '"no capacity in <zone> for any of: <types>"'
# n2d is the type to prefer, e2 the way out, for the balloon of e2
has doc-types "$doc" "Prefer n2d and keep e2 for when n2d has no room"
has doc-types "$doc" "balloon driver"
# the first devpods example is for 25, the larger host is confirmed and fleetd kept from new devpods first
has doc-example "$doc" "--ssh-from <orchestrator egress>/32 --types n2d-highmem-8,e2-highmem-8 --devpods 25 --disk 170"
has doc-larger "$doc" "Confirm the host: \`fleet-gcp ls --project <project>\` shows its name, role and zone"
has doc-larger "$doc" "take \`host:\` out of \`devpods:\` in fleet.yaml and restart fleetd"

# How long a wake takes when the first type has no room and the host never says it is ready: until
# wake_secs from its own start, or the end of the start when that is later, then one poll and one
# round of guest attributes. A start of 1 s for each gcloud start and set-machine-type stands in.
for slow in 0 1; do
  rm -f "$t/state-pod2/status"; echo n2d-highmem-8 >"$t/state-pod2/type"
  began=$SECONDS
  out=$(FAKE_SLOW=$slow FAKE_AT='' FLEET_GCP_POLL=1 FLEET_GCP_WAKE_WAIT=2 FAKE_GCLOUD_FAIL_TYPES=n2d-highmem-8 pod2 --wake && echo came-back)
  took=$((SECONDS - began)) most=$((2 + 3 * slow + 1 + 1))
  has "pod-wake-time-$slow" "$out" "still starting"; has "pod-wake-time-$slow" "$out" "came-back"
  if [ "$took" -le "$most" ]; then echo "ok   pod-wake-time-$slow: ${took}s, at most ${most}s"; else echo "FAIL pod-wake-time-$slow: ${took}s, over ${most}s"; fails=$((fails + 1)); fi
done

# the startup script's idle-stop and docker pin are checked for in its text
for pat in "pgrep -x 'buildctl|docker-buildx|buildkitd'" "/run/fleet-build.lock" "pgrep -f '^sshd: \$user@'" "docker_major=28" "docker-ce=\$ver" "apt-mark hold"; do
  has startup-busy "$(cat "$here/fleet-gcp-startup.sh")" "$pat"
done

fails_with name "NAME is a GCE instance name" up runner Bad_Name --dry-run
fails_with role "fleet-gcp up runner|build|devpods NAME" up gpu x --dry-run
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
