# fleetdesk: Claude Code sessions without a fleet

`fleetdesk` is one program for Linux and macOS. `fleetdesk host` serves the
Claude Code sessions of the machine it runs on. It needs no fleetd, no agents
and no `fleet.yaml`. Sessions run in tmux, so they go on when the host stops.

## Install

    curl -fsSL https://github.com/MelloB1989/KARMAX/releases/latest/download/fleetdesk-install.sh | sh

It checks the download against the release's `checksums.txt`, which proves that
it arrived whole, not who built it, and puts one file into `~/.local/bin`. The host also needs `tmux`. Without `claude` on the PATH
of your login shell it serves, and only shells can start.

    fleetdesk host            # serve until it is stopped
    fleetdesk host install    # have systemd (Linux) or launchd (macOS) run it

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
