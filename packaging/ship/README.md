# karmax-ship

Replaces the running KARMAX binary with a new build, and puts the old one back
when the new one does not hold. It does nothing unless `KARMAX_SELFSHIP=1`, and
nothing installs it or calls it yet.

In order:

1. refuse what is out of bounds
2. run the tests, build, and `karmax probe`
3. wait for the outbox (what is left is exported) and for running turns, then
   hold back new events so that no turn begins
4. keep a copy of the database, if the new binary changes its schema
5. put the new binary, a copy of the old one and every record beside their
   places
6. stop, rename, start, and watch for ten minutes

Any failure after the swap began restores the old binary, starts it and tells
the operator. That holds for a full disk (from step 6 on files are only renamed
and removed), for a hangup, and for `kill -9`: a second process waits for the
first to end and does what is left to do.

It refuses:

- a revision the operator has not approved, or a second ship on one approval
- a change to a path in `protected`, whatever commit in between made it, even
  when approved
- a revision that does not contain the running one
- when the service runs another file than `KARMAX_SHIP_BINARY`
- when there is no room for the binaries or the database copy
- a fourth ship within 24 hours, or a second one at the same time
- anything after two restores within 24 hours, until the operator removes
  `ship-frozen`
- to replace a binary it has no record of (`karmax-ship adopt REV` records one)

If somebody installs another binary while a ship is under way, or before
`recover` runs, that one is left alone (exit 7) and the operator is told.

These are rules and not walls: whoever has a shell as the same user can go
around them, and can write to KARMAX's database.

## Approval

A session asks with the `propose` tool: `kind` is `karmax-ship`, `floor` names
the rule it needs a yes for, and `proposed_action` contains the full revision,
for example `karmax-ship ship <40 hex digits> --item w_1`. The installed binary
is asked (`karmax selfcare approved REV`), not the new one. What the operating
policy cleared by itself does not count, nor does any where the API asks for no
token. With `KARMAX_SELFSHIP=1` the daemon also refuses the browser token, which
its Claude sessions hold, on the operator's routes: with it a session could
approve its own ship. A yes lasts a week and is good for one
ship.

## What stays on the disk

The last three outbox exports (`ship-export`) and two database copies
(`ship-db`), plus those of the ship under way, and the last 200 lines of
`ships.jsonl`. The rest goes when the ship ends, or with the next `ship` or
`recover` after a power cut.

A restored binary runs on the database the new one migrated. The copy is not
put back by itself, because that would lose what was written since; the
operator is told where it is.

## Settings

|Variable|Meaning|
|---|---|
|`KARMAX_SHIP_STATE`|the daemon's `<data dir>/selfcare`, where its checker reads `ships.jsonl`|
|`KARMAX_SHIP_BINARY`|the installed binary|
|`KARMAX_SHIP_REPO`|a checkout with the revisions|
|`KARMAX_SHIP_HOOKS`|a directory with the hooks|
|`KARMAX_SHIP_CONFIG`|the daemon's config, for the probe, the approval and the copy (default: the one it finds)|
|`KARMAX_SHIP_WATCH`, `_GRACE`, `_WAIT`, `_SETTLE`, `_POLL`, `_ASK`|seconds: 600 to hold, 90 for the first answer, 1800 for turns to end, 120 more once events are held back, 5 between looks, 10 for one answer|

The daemon needs `KARMAX_SELFSHIP=1` too, or it does not hold events back. It
does so while `ship-paused` in the state directory says, for an hour at most;
the events wait in its log. Retries of failed loops wait too. A chat or call that
the operator starts is not held back.

## Hooks

Executables. All but `exe` are required. `hooks/` has a set for a systemd user
service and a build host reached by SSH; INSTALL.md says how to put them in
place.

|Hook|Does|
|---|---|
|`test REV`|runs the tests of that revision, on a build host|
|`build REV FILE`|writes the binary to FILE|
|`turns`, `outbox`|print how many turns run, and how many writes wait|
|`export DIR`|saves what waits in the outbox|
|`stop`, `start`|stop and start the service|
|`pid`|prints its process id|
|`exe`|prints the path of the file that process runs (default: `/proc/PID/exe`)|
|`healthy`|succeeds when it answers|
|`tell TEXT`|reaches the operator without the daemon, which may be down|

No hook may start `karmax-ship`, which refuses, and the hooks in `hooks/` refuse
to start each other: a wrong setting could otherwise go round without end.
`karmax-ship` knows by `KARMAX_SHIP_PID`, so a `start` that starts the daemon
itself, and not through a service manager, has to unset it: a ship run from
under that daemon would be refused.

Run it outside the daemon's own process group: a ship started from a turn would
wait for that turn. In a systemd unit, set `KillMode=process`, or the second
process ends with the first. After a power cut run `karmax-ship recover` before the
service is relied on; `karmax-ship-recover.service` does so at every start. It
does nothing when no ship was cut short.
