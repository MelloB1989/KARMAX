# fleetd on macOS

fleetd and fleetctl run on macOS (Intel or Apple silicon) as a launchd user
agent. The Mac needs no Homebrew, Docker or Go: the binaries are cross-built
elsewhere, and every Docker engine is remote, so only the docker CLI is
installed. It does need git, rsync, ssh and the Xcode command line tools
(`git` on macOS comes from them; tmux is built with them).

| what | where |
|---|---|
| fleetd, fleetctl, docker, tmux, claude | `~/.local/bin` |
| docker compose plugin | `~/.docker/cli-plugins/docker-compose` |
| config | `~/.karmax/fleet/fleet.yaml` (`FLEET_CONFIG`), tokens in its env file |
| launchd agent | `~/Library/LaunchAgents/dev.fleet.fleetd.plist` (from `fleet/packaging/macos/`) |
| log | `~/Library/Logs/fleetd/fleetd.log` |

## Install

On any machine with Go, from `fleet/`, build a flat copy: the binaries, the
installer, the plist under `macos/` and the example config.

    rm -rf dist && mkdir -p dist/macos
    GOOS=darwin GOARCH=amd64 go build -trimpath -o dist/ ./cmd/fleetd ./cmd/fleetctl   # arm64 on Apple silicon
    cp scripts/install-macos dist/ && cp packaging/macos/dev.fleet.fleetd.plist dist/macos/
    cp ../packaging/fleet/fleet.yaml.example dist/
    rsync -a dist/ orchestrator.example:fleet-dist/

On the Mac:

    mkdir -p ~/.karmax/fleet && cp ~/fleet-dist/fleet.yaml.example ~/.karmax/fleet/fleet.yaml   # edit it
    ~/fleet-dist/install-macos

From a dist copy the installer takes `fleetd`, `fleetctl` and
`macos/dev.fleet.fleetd.plist` beside itself; from a checkout,
`fleet/scripts/install-macos --fleetd <path> --fleetctl <path>` finds the plist
in `fleet/packaging/macos/`. `--plist <path>` overrides either. Before it
changes anything it checks the binaries, the plist, the tools it will need and,
when tmux is to be built, the Xcode command line tools: a failed check leaves
the Mac as it was.

It installs the binaries, the static docker CLI (download.docker.com, pinned
and checksummed), its compose plugin (the pinned docker/compose release, checksummed,
for this user only; a plugin of that version or newer is left alone), tmux (built from pinned, checksummed sources, with libevent
utf8proc and jemalloc linked in statically; only the binary, no man page), and Claude Code's native binary (a pinned
version, checked against the SHA-256 its release manifest lists, which then
installs itself and updates itself from then on). Then it checks the config
with `fleetd -check`, in launchd's environment, and only if fleetd takes it
installs and loads the agent, ending with `fleetctl whoami` against the local
fleetd. Without a `fleet.yaml`, or with one fleetd refuses, the agent is not
installed and the installer says what to do next. `--no-docker`, `--no-compose`, `--no-tmux`
and `--no-claude` leave those alone, and do not run them.

A config with a native orchestrator and no agents, or no hosts yet, passes
`fleetd -check` with a warning, so fleetd can run on the Mac before its
runners are declared.

Why tmux from source: without Homebrew there is no maintained prebuilt tmux
for macOS to pin, and the command line tools, which git already needs, build
it in a minute with nothing left behind but one binary. tmux 3.8's configure
on macOS wants `--enable-jemalloc` or `--disable-jemalloc`, because macOS's
`calloc` may not zero memory: the installer builds jemalloc 5.3.0 (pinned,
checksummed, without C++) and links it with `-force_load`, since the object
that makes jemalloc the default malloc zone is reached by nothing else and a
plain static link would leave it out.

launchd gives fleetd no locale; the plist sets `LANG` and `LC_ALL` to
`en_US.UTF-8`, and the desk runs tmux with `-u` on every OS, as without a
UTF-8 locale tmux prints the tabs of its session list as `_`.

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
  listener asks the open-source `tailscaled` over its LocalAPI socket,
  `/var/run/tailscaled.socket` (the default here). The Tailscale app, from the
  App Store or standalone, has no unix socket: set `tailnet.socket: app` and
  fleetd uses the app's LocalAPI on its loopback port, reading the port and
  token from `/Library/Tailscale` (or the App Store app's group container)
  and again whenever the app restarts. Until the socket (none for the app)
  and the tailnet address are there, that listener waits (logged once) and
  the rest of fleetd serves.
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
    rm ~/.local/bin/{fleetd,fleetctl,docker,tmux} ~/.docker/cli-plugins/docker-compose
    rm -f ~/.local/share/man/man1/tmux.1          # left by installers before this one
    rm -r ~/Library/Logs/fleetd

`~/.karmax/fleet` (config, state, the ledger) is left: remove it yourself.
Claude Code is removed by deleting `~/.local/bin/claude` and `~/.local/share/claude`.
