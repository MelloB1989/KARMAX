#!/bin/sh
# Installs fleetdesk, one program, for the user who runs this (Linux & macOS).
#
#   curl -fsSL https://github.com/MelloB1989/KARMAX/releases/latest/download/fleetdesk-install.sh | sh
#
# It puts fleetdesk into ~/.local/bin (FLEETDESK_DIR), after checking the
# download against the release's checksums.txt. KARMAX_REPO=owner/repo takes
# another repository, FLEETDESK_BASE another place of the files.
set -eu

main() {
	base=${FLEETDESK_BASE:-https://github.com/${KARMAX_REPO:-MelloB1989/KARMAX}/releases/latest/download}
	dir=${FLEETDESK_DIR:-$HOME/.local/bin}

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) fail "there is no fleetdesk for $(uname -s)" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "there is no fleetdesk for $(uname -m)" ;;
	esac
	file=fleetdesk_${os}_$arch.tar.gz

	tmp=$(mktemp -d)
	new=
	trap 'rm -rf "$tmp"; [ -z "$new" ] || rm -f "$new"' EXIT
	trap 'exit 1' HUP INT TERM
	get "$file"
	get checksums.txt
	want=$(awk -v f="$file" '{ n = $2; sub(/^\*/, "", n); sub(/^\.\//, "", n) } n == f { print $1; exit }' "$tmp/checksums.txt")
	[ -n "$want" ] || fail "checksums.txt does not name $file: nothing is installed"
	if command -v sha256sum >/dev/null 2>&1; then
		is=$(sha256sum <"$tmp/$file")
	else
		is=$(shasum -a 256 <"$tmp/$file")
	fi
	[ "${is%% *}" = "$want" ] || fail "$file is not what checksums.txt says: nothing is installed"

	tar -C "$tmp" -xzf "$tmp/$file" fleetdesk
	mkdir -p "$dir"
	new=$dir/.fleetdesk.$$ # beside, then moved: one that runs now goes on
	cp "$tmp/fleetdesk" "$new"
	chmod 755 "$new"
	mv -f "$new" "$dir/fleetdesk"
	new=
	echo "installed $dir/fleetdesk"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "$dir is not on your PATH: add it, or call $dir/fleetdesk" ;;
	esac
	command -v tmux >/dev/null 2>&1 || echo "fleetdesk host needs tmux: brew install tmux, or apt install tmux"
	echo "to serve this machine's sessions: fleetdesk host"
}

get() {
	case "$base" in
	https://*) curl -fsSL --proto '=https' --tlsv1.2 "$base/$1" -o "$tmp/$1" ;;
	*) curl -fsSL "$base/$1" -o "$tmp/$1" ;;
	esac || fail "$base/$1 could not be fetched"
}

fail() {
	echo "fleetdesk: $*" >&2
	exit 1
}

main # last, so that a download that broke off runs nothing
