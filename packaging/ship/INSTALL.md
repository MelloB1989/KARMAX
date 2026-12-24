# Turning on karmax-ship

Nothing here is installed by any installer. These are the steps for a machine
where KARMAX runs as the systemd user service `karmax.service`. Run them
yourself, from a checkout of the revision that is installed.

## 1. Put the files in place

```sh
mkdir -p ~/.local/lib ~/.config/karmax ~/.config/systemd/user
cp -r packaging/ship ~/.local/lib/karmax-ship
install -m 600 packaging/ship/ship.env.example ~/.config/karmax/ship.env
install -m 644 packaging/ship/karmax-ship-recover.service ~/.config/systemd/user/
```

Edit `~/.config/karmax/ship.env`. `KARMAX_SHIP_TELL` has to be a program that
reaches you while KARMAX is down.

## 2. Try the hooks, which change nothing

```sh
set -a; . ~/.config/karmax/ship.env; set +a
cd "$KARMAX_SHIP_HOOKS"
./pid && ./healthy && echo runs
./turns; ./outbox
./tell "a test of karmax-ship"
```

`./test REV` and `./build REV /tmp/karmax-try` use the build host only.

## 3. Turn it on

Set `KARMAX_SELFSHIP=1` in `ship.env` and in the daemon's own `.env`. Then:

```sh
systemctl --user restart karmax.service
systemctl --user daemon-reload
systemctl --user enable karmax-ship-recover.service
set -a; . ~/.config/karmax/ship.env; set +a
~/.local/lib/karmax-ship/karmax-ship adopt "$(git rev-parse HEAD)"
~/.local/lib/karmax-ship/karmax-ship status
```

`adopt` records which revision the installed binary is. It takes your word.

## 4. Ship

KARMAX proposes a revision and you approve it, in your chat or the app. It does
not ship by itself: nothing starts this command for it.

```sh
systemd-run --user --scope -p TasksMax=500 -p MemoryMax=4G \
  ~/.local/lib/karmax-ship/karmax-ship ship REV
```

Run it from a terminal of your own, not from one of KARMAX's sessions. The
limits keep a hook that goes wrong from taking the machine with it; the service
itself is started outside them. If you close the terminal, the old binary is
put back.

## Turning it off

```sh
systemctl --user disable karmax-ship-recover.service
```

Set `KARMAX_SELFSHIP=` in both files and restart KARMAX. If `karmax-ship status`
says a ship did not end, run `karmax-ship recover` first.
