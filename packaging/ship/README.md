# karmax-ship

Replaces the running KARMAX binary with a new build, and puts the old one back
when the new one does not hold. It does nothing unless `KARMAX_SELFSHIP=1`, and
nothing installs it or calls it yet.

In order: refuse what is out of bounds, run the tests, build, `karmax probe`,
wait for the outbox (what is left is exported) and for running turns, swap,
watch for ten minutes. Any failure after the swap began restores the old binary
and tells the operator.

It refuses:

- a change to a path in `protected`, whatever commit in between made it
- a revision that does not contain the running one
- a fourth ship within 24 hours, or a second one at the same time
- anything after two restores within 24 hours, until the operator removes
  `ship-frozen`
- to replace a binary it has no record of (`karmax-ship adopt REV` records one)

These are rules and not walls: whoever has a shell as the same user can go
around them.

## Settings

|Variable|Meaning|
|---|---|
|`KARMAX_SHIP_STATE`|the daemon's `<data dir>/selfcare`, where its checker reads `ships.jsonl`|
|`KARMAX_SHIP_BINARY`|the installed binary|
|`KARMAX_SHIP_REPO`|a checkout with the revisions|
|`KARMAX_SHIP_HOOKS`|a directory with the hooks|
|`KARMAX_SHIP_CONFIG`|the config the probe checks (default: the one it finds)|
|`KARMAX_SHIP_WATCH`, `_GRACE`, `_WAIT`, `_POLL`, `_ASK`|seconds: 600 to hold, 90 for the first answer, 1800 for turns to end, 5 between looks, 10 for one answer|

## Hooks

Executables. All are required; none is supplied.

|Hook|Does|
|---|---|
|`test REV`|runs the tests of that revision, on a build host|
|`build REV FILE`|writes the binary to FILE|
|`turns`, `outbox`|print how many turns run, and how many writes wait|
|`export DIR`|saves what waits in the outbox|
|`stop`, `start`|stop and start the service|
|`pid`|prints its process id|
|`healthy`|succeeds when it answers|
|`tell TEXT`|reaches the operator without the daemon, which may be down|

Run it outside the daemon's own process group: a ship started from a turn would
wait for that turn. After a power cut run `karmax-ship recover` before the
service is relied on, for example from a unit at boot. It does nothing when no
ship was cut short.
