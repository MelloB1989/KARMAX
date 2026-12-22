# caveman-fleetengine

The fleet's shim over Caveman (`../caveman`, a git submodule pinned to
v5.1.0, commit 35c0b3066f039a5e49f07faec2585270da15e37f). The submodule is
kept pristine: nothing in it is ever changed.

The module path, `github.com/JuliusBrussee/caveman/proxy/fleetengine`, sits
under Caveman's `proxy/` tree so that Go's internal rule lets it import
`proxy/internal/*` (the same way gopls imports `golang.org/x/tools/internal`).
It is not part of upstream Caveman.

`fleetengine.Serve` is caveman-proxy's standalone serve path without the
Cloud link, routing, telemetry, usage upload, learn, cache warming, provider
logins, framework middleware and native runtime socket. Only the Anthropic
routes are served and the upstream client refuses every host but the
Anthropic API's.

Update the pin with `./update.sh <tag>`.
