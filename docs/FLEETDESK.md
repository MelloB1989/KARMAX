# fleetdesk: Claude Code sessions without a fleet

`fleetdesk` is one program for Linux and macOS. `fleetdesk host` serves the
Claude Code sessions of the machine it runs on. It needs no fleetd, no agents
and no `fleet.yaml`. Sessions run in tmux, so they go on when the host stops.
`fleetdesk` alone opens the desk: the sessions of all your hosts in one place.
A host is a machine with `fleetdesk host` or with fleetd.

## Install

    curl -fsSL https://github.com/MelloB1989/KARMAX/releases/latest/download/fleetdesk-install.sh | sh

It checks the download against the release's `checksums.txt`, which proves that
it arrived whole, not who built it, and puts one file into `~/.local/bin`. The
host also needs `tmux`. Without `claude` on the PATH of your login shell it
serves, and only shells can start.

    fleetdesk host            # serve until it is stopped
    fleetdesk host install    # have systemd (Linux) or launchd (macOS) run it

## The desk over several hosts

    fleetdesk hosts add <address> [--name <name>]          # on your tailnet
    fleetdesk hosts add --ssh [user@]host [--name <name>]  # over ssh
    fleetdesk

One host is live: its session is on the screen. The others are lists beside
it, each with its state. A host that is off keeps its last list, with the time
of it. `⏎` on a session of another host goes there. `F` lists the hosts, `/`
finds a session on any of them, `n` starts one, with the host as the first
field. `x` and `r` ask the host of the row under the cursor, and the question
names it. A host that is off is asked nothing, and nothing is kept for later.
A host on another tailnet `needs a switch`: only `⏎` on it in the list of `F`
switches Tailscale.

The same in commands. A session is `<host>/<session>`:

    fleetdesk ls [--host <host>] [--json]
    fleetdesk new <folder> --host <host> [--name <name>] [--branch <branch>]
    fleetdesk attach <host>/<session> [--force]
    fleetdesk peek <host>/<session>
    fleetdesk tell <host>/<session> "<text>"
    fleetdesk stop <host>/<session>
    fleetdesk archive <host>/<session>
    fleetdesk new --resume <host>/<session>

The host may be left out where only one has a session of that name. While a
host does not answer it has to be said, for that one may have the name too.
`archive` ends the session and notes on this machine how to bring it back.

One keyboard at a time types in a session. A second one is refused, and
`--force` takes it over; the first then watches.

`fleetctl` shares the saved hosts, and has the same desk in `fleetctl tui` and
`fleetctl desk`, and the same commands under `fleetctl sessions`.

**Over ssh the owner's token goes to what answers on the host's port there.**
While the desk of that host is down, that can be a program of another account
on the machine. Save a machine that others use by its tailnet address instead.

## Where it listens

- `127.0.0.1:7878` (`--port`), for the owner's token. This is also the way in
  over ssh.
- The same port on the machine's Tailscale address, when Tailscale runs. No
  token is used there: Tailscale says who calls.

The Tailscale address is taken once. After this machine changes its tailnet or
account, start the host again; until then it is reached on loopback only.

It listens nowhere else. A machine that runs fleetd serves a desk already.

## Who gets in over Tailscale

1. A device that you denied: never.
2. A device that you allowed, while its login is the one you allowed it with.
3. A device that is signed in to Tailscale as this machine is: yours.
   `--no-owner-rule` turns this off.

**Whoever gets in can do on this machine what you can: read your files, run
commands and write to your sessions.** Tailscale names the device, not the
program: anything that runs on an allowed device has the same right.

Devices with a Tailscale tag, devices shared in from another tailnet, and this
machine's own Tailscale address are refused. If this machine has a tag, it has
no owner by rule 3, and each device is allowed by name.

    fleetdesk host ls               # who is in, who is out, who asked
    fleetdesk host allow <device>
    fleetdesk host deny <device>
    fleetdesk host forget <device>  # take back an allow or a deny

A change counts at once and ends what the device has open. **If you lose a
laptop, deny it on every host:** it is still signed in as you. Remove it from
your tailnet too. Who a device belongs to is remembered for up to a minute, and
asked again at least that often for what is open: one that changes hands, or
gets a tag, may pass as its former owner for that long, and then its open
terminals end.

`customize.yaml` in the state folder can give people of the tailnet rights in
the chat API, as in [FLEET-ACCESS.md](FLEET-ACCESS.md). A desk host refuses
`profiles`, `files` and a group's `user` in it.

## Its state

`~/.config/fleetdesk/host`, for you alone (0700): `owner.token` (0600),
`host.db`, the desk's record of its sessions, and `customize.yaml` if you write
one. If others can read the folder or the token, the host does not start. For
a new token delete `owner.token` and start the host again.
