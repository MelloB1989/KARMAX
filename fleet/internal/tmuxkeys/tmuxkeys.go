// Package tmuxkeys is how fleetd presses keys in a tmux pane, whoever watches.
package tmuxkeys

// Sh is a shell function, for the head of a script: keys tmux … send-keys … runs
// that command for no client. Without one named, tmux takes the client used last,
// on any session, and from 3.7 on it presses nothing when that one only watches
// (attach -r): "client is read-only". No client is called nobody: one is called
// by its terminal or client-<pid>. An older tmux knows no -c there, and does not need it.
const Sh = `keys() {
	said=$(
		n=
		for a; do
			shift
			set -- "$@" "$a"
			[ "$n$a" != send-keys ] || { n=1; set -- "$@" -c nobody; }
		done
		"$@" 2>&1
	) && return
	case "$said" in
	*"unknown flag -c"* | *"usage: send-keys"*) "$@" ;;
	*) printf '%s\n' "$said" >&2; return 1 ;;
	esac
}
`
