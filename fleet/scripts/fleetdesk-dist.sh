#!/bin/bash
# Builds fleetdesk for one system into fleetdesk_<os>_<arch>.tar.gz, as a
# release has it and packaging/fleetdesk/install.sh takes it.
# Run from anywhere: fleet/scripts/fleetdesk-dist.sh <os> <arch> <version> <dir>
# FLEETDESK_SIGN, when set, is a command that signs the file it is given.
set -euo pipefail
[[ $# == 4 ]] || { echo "usage: $0 <os> <arch> <version> <dir>" >&2; exit 1; }
os=$1 arch=$2 version=$3
mkdir -p "$4"
dir=$(cd "$4" && pwd)
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
	-ldflags "-s -w -X github.com/MelloB1989/karmax/fleet/internal/server.Version=$version" \
	-o "$work/fleetdesk" ./cmd/fleetdesk
if [[ -n ${FLEETDESK_SIGN:-} ]]; then "$FLEETDESK_SIGN" "$work/fleetdesk"; fi
tar -C "$work" -czf "$dir/fleetdesk_${os}_$arch.tar.gz" fleetdesk
echo "$dir/fleetdesk_${os}_$arch.tar.gz"
