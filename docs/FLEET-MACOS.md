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
and utf8proc linked in statically), and Claude Code's native binary (a pinned
version, checked against the SHA-256 its release manifest lists, which then
installs itself and updates itself from then on). Then it checks the config
with `fleetd -check`, in launchd's environment, and only if fleetd takes it
installs and loads the agent, ending with `fleetctl whoami` against the local
fleetd. Without a `fleet.yaml`, or with one fleetd refuses, the agent is not
installed and the installer says what to do next. `--no-docker`, `--no-tmux`
and `--no-claude` leave those alone.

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
current are skipped. The desk's tmux sessions survive the restart: launchd
ends fleetd's process group, and the tmux server leads a session and group of
its own. Claude Code updates itself.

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
- The tailnet is optional: ssh links reach fleetd without it. The tailnet
  listener needs the open-source `tailscaled`, whose LocalAPI socket is
  `/var/run/tailscaled.socket` (the default here); the Tailscale app, from the
  App Store or standalone, has no unix socket. Until the socket and the
  tailnet address are there, that listener waits (logged once) and the rest
  of fleetd serves.
- The boot a desk session belongs to is `kern.bootsessionuuid` and the
  console login's (its `loginwindow`'s start): a logout ends the tmux server,
  and the next login brings its sessions back, as a restart does.
- Claude Code's `procStart` is `ps -o lstart` in UTC; a session file is its
  process's when that is within a second of the process's start.
- The desk reads the process table once per look, and an agy session's open
  files with `lsof`, which runs outside the desk's lock with a 3 s timeout;
  until it answers, the last answer stands.
- kqueue does not name a directory's changed entry: the desk compares the
  entries that count (session `.json` files, notes, never `.key` or dot-named
  temp files). A session file rewritten in place is no directory event: the
  list's look every second sees it.

## Uninstall

    launchctl bootout gui/$(id -u)/dev.fleet.fleetd
    ~/.local/bin/tmux -L fleet-desk kill-server   # the desk's sessions, if they should go too
    rm ~/Library/LaunchAgents/dev.fleet.fleetd.plist
    rm ~/.local/bin/{fleetd,fleetctl,docker,tmux} ~/.local/share/man/man1/tmux.1
    rm -r ~/Library/Logs/fleetd

`~/.karmax/fleet` (config, state, the ledger) is left: remove it yourself.
Claude Code is removed by deleting `~/.local/bin/claude` and `~/.local/share/claude`.
