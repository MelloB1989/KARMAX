# Views: pages of a session's own, in the app

Any Claude session can show the operator a page: a day, a trip, a table, a chart. It writes HTML and CSS and calls
`views.save`. The daemon checks the page, keeps it and hands it to the app, which shows it without scripts and without
network. How to write a good one is in the skill `packaging/fleet/library/karmax-views/SKILL.md`; every part of the
design system is in `internal/views/design/gallery.html`, six whole pages are in `internal/views/design/examples/`.

## Who may do what

| Caller | list | get | save | remove |
|---|---|---|---|---|
| KARMAX itself, if its agent has `views.*` | yes | yes | yes | yes |
| A working session on the host (worker token) | yes | yes | yes | yes |
| A session KARMAX started (browser token) | yes | no | its own | no |
| A fleet session, through fleetd | as `karmax.tools` in fleet.yaml says | | | |
| A paired phone | reads by the routes below | | no | no |

A session KARMAX started makes new views and changes those that were last saved under its own name. A session its token
does not name shares one name with all others of that kind. Together these sessions have 10 of the 50 places; a view
of theirs has `narrow: true` in the list.

A page never asks the operator for an answer, a code, a login or an approval. The check cannot read what words mean, so
this is a rule for whoever writes one, and the app shows a fixed bar outside the page that says who it is from.

`updated_by` is what the daemon knows of the caller: the session its token proves, `KARMAX` for its own turns, else which
kind of token it was. What a caller says of itself is not looked at. What a view says is content that some session
wrote; `views.get` and `views.list` mark it so, and no session may take it for an instruction.

## To switch on, by the operator

- In `karmax.yaml`, under the agent's `tools:`, add `- views.*`. Without it no session can call the tools through that
  agent.
- In `fleet.yaml`, if fleet sessions may save without an approval each time: `views.save: read` under `karmax.tools`.
  Without it fleetd takes `views.save` for a write, and each waits for an approval.

## Routes

All are signed by a paired phone or carry the operator's token, and only read.

- `GET /api/views?since=<rev>&wait=<0..25>`: `{rev, design, views}`. With `since` equal to the present `rev` it is held
  until a view changes, or `wait` seconds. At most 32 requests wait at once; one more gets 429.
- `GET /api/views/{id}`: one view with its `html` and `css`.
- `GET /api/views/design.css`: the design system. `design` in the list is its hash.

The app puts together one document: `<html data-scheme data-mode>` with charset and viewport, a policy that allows only
inline styles and `data:` images and fonts, `karmax.css`, the view's css, the view's html. It sets `--k-text-scale` to
the phone's text size, turns JavaScript off and refuses every navigation. The check and the app each hold alone.

## What is kept

`<data dir>/views/<id>/<version>.json`, the last ten versions, each written whole and renamed into place. Restoring makes
a new version. `removed.json` in a folder says that a view was removed and how far its numbers went, so that a new view
of that name is never taken for an old one. A page is checked again each time it is read.

The event log keeps the id, the title and the sizes of a call of `views.save`, never the page: a tool says so of itself
with `LogsOnly` in its manifest. A page that a session writes into a shell command is in the record of that command.

## Changing it

- The check is `internal/views/check.go`: a list of what is allowed. It never repairs a page. To allow more, add it there,
  an attack on it in `check_test.go`, and a word in the skill.
- Shadows and filters are in `internal/views/effects.go`: a phone paints them again for every element that has one, so
  their lengths, their number and the elements they are given to have a limit. Filters in each other cost the most, so
  their functions are added up over the depth.
- The colours come from the app: `go generate ./internal/views` writes them from `fleet/expo-chat/src/themes.ts` into
  `karmax.css`. A test fails when the two differ, and one when words or marks lose their contrast.
- An icon is a word in `views.Icons`; the app has the picture. Add it to both.
