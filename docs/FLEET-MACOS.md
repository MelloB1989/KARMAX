# fleetd on macOS

fleetd and fleetctl run on macOS (Intel or Apple silicon) as a launchd user
agent. The Mac needs no Homebrew, Docker or Go: the binaries are cross-built
elsewhere, and every Docker engine is remote, so only the docker CLI is
installed. It does need git, rsync, ssh and the Xcode command line tools
(`git` on macOS comes from them; tmux is built with them).

| what | where |
|---|---|
| fleetd, fleetctl, docker, tmux, claude | `~/.local/bin` |
| config | `~/.karmax/fleet/fleet.yaml` (`FLEET_CONFIG`), tokens in its env file |
| launchd agent | `~/Library/LaunchAgents/dev.fleet.fleetd.plist` (from `fleet/packaging/macos/`) |
| log | `~/Library/Logs/fleetd/fleetd.log` |

## Install

On any machine with Go, from `fleet/`:

    GOOS=darwin GOARCH=amd64 go build -trimpath -o dist/ ./cmd/fleetd ./cmd/fleetctl   # arm64 on Apple silicon
    rsync -a dist/ orchestrator.example:fleet-dist/

On the Mac, in a checkout of the repo:

    mkdir -p ~/.karmax/fleet && cp packaging/fleet/fleet.yaml.example ~/.karmax/fleet/fleet.yaml   # edit it
    fleet/scripts/install-macos --fleetd ~/fleet-dist/fleetd --fleetctl ~/fleet-dist/fleetctl

It installs the binaries, the static docker CLI (download.docker.com, pinned
and checksummed), tmux (built from pinned, checksummed sources, with libevent
and utf8proc linked in statically), and Claude Code through its native
installer; then it loads the agent and ends with `fleetctl whoami` against the
local fleetd. Without a `fleet.yaml` it installs everything but does not start
fleetd. `--no-docker`, `--no-tmux` and `--no-claude` leave those alone.

Why tmux from source: without Homebrew there is no maintained prebuilt tmux
for macOS to pin, and the command line tools, which git already needs, build
it in a minute with nothing left behind but one binary.

The docker CLI reaches the engines over ssh (`docker context create build-1
--docker host=ssh://fleet@build-1`), so the ssh key must work without a
prompt for launchd: an unencrypted deploy key, or one in the keychain
(`ssh-add --apple-use-keychain`, with `UseKeychain yes` in `~/.ssh/config`).

## Upgrade

Build new binaries and run the installer again. It replaces what changed and
restarts fleetd (`launchctl kickstart -k`); pinned dependencies that are
current are skipped. The desk's tmux sessions survive the restart: the tmux
server leads a session of its own, and the agent has `AbandonProcessGroup`,
so launchd does not take it down with fleetd. Claude Code updates itself.

## Logs and control

    tail -f ~/Library/Logs/fleetd/fleetd.log
    launchctl print gui/$(id -u)/dev.fleet.fleetd          # state, pid, last exit
    launchctl kickstart -k gui/$(id -u)/dev.fleet.fleetd   # restart
    launchctl bootout gui/$(id -u)/dev.fleet.fleetd        # stop until the next login or bootstrap

launchd restarts fleetd when it exits with an error, at most every 10 s. It
does not rotate the log; to, add a line to `/etc/newsyslog.d/fleetd.conf`:

    /Users/op/Library/Logs/fleetd/fleetd.log  op:staff  644  5  10240  *  NJ

A LaunchAgent runs only while its user is logged in: on a headless Mac mini,
turn on automatic login for that user.

## What differs from Linux

- The desk watches its directories with kqueue rather than inotify, and reads
  processes through sysctl; a process's working directory is the one tmux
  reports for the pane.
- The tailnet listener cannot bind an address the Mac does not have yet
  (Linux's `IP_FREEBIND`): it waits until Tailscale brings it up.
- The boot a desk session belongs to is `kern.bootsessionuuid`.

## Uninstall

    launchctl bootout gui/$(id -u)/dev.fleet.fleetd
    ~/.local/bin/tmux -L fleet-desk kill-server   # the desk's sessions, if they should go too
    rm ~/Library/LaunchAgents/dev.fleet.fleetd.plist
    rm ~/.local/bin/{fleetd,fleetctl,docker,tmux} ~/.local/share/man/man1/tmux.1
    rm -r ~/Library/Logs/fleetd

`~/.karmax/fleet` (config, state, the ledger) is left: remove it yourself.
Claude Code is removed by deleting `~/.local/bin/claude` and `~/.local/share/claude`.
