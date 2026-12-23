# Switching fleets from inside fleetctl (design, 2026-12-23)

## Intent

Someone with two fleets on two tailnets switches today by quitting fleetctl, switching their
Tailscale account and starting fleetctl again. They want to switch from inside fleetctl. Only people
with more than one fleet should see the option.

## Today

- `fleets.json` keeps one saved fleet per tailnet (`fleetctl fleets`, `connect`).
- The TUI's follower polls tailscaled every 2 s and, when the tailnet changes, swaps its client and
  restarts the snapshot watch. It exists only when fleetctl found its fleet through Tailscale (no
  fleet.yaml, no `FLEETD_URL`).
- One `operator.token`, `desk-ui.json`, `files-ui.json` and `server` file serve every fleet, so after
  a tailnet change one fleet's operator token can be sent to the other fleet's fleetd.

## Decided by the operator

- The client is a laptop whose Tailscale app holds both accounts (its account menu switches them) and
  which has the Tailscale CLI.

## Design

- **Entry points:** a TUI key that opens a fleet picker, and `fleetctl fleets use <fleet>`. Both exist
  only when more than one fleet is saved and this machine is not a fleet host (no fleet.yaml, no
  `FLEETD_URL`). Elsewhere the key is absent and `fleets use` says why.
- **The switch:** find the Tailscale profile whose tailnet is the chosen fleet's
  (`tailscale switch --list`), then `tailscale switch <profile>`. On macOS, when `tailscale` is not on
  PATH, use the app's bundled CLI. If no profile matches or the switch fails, show the exact command
  to run and keep following.
- **Tailscale stays the source of truth.** The picker only asks Tailscale to switch. The existing
  follower sees the new tailnet and swaps the client; nothing swaps it by hand (the follower would
  revert that within 2 s). The picker shows "switching to X…" until the new fleet answers `whoami`,
  or an error after 30 s.
- **A fleet-changed message** cancels everything bound to the old fleet (the desk long-poll and its
  version, the desk terminal manager, in-flight calls), clears leads, project and tab state, and
  reloads.
- **Per-fleet state:** `operator.token`, `desk-ui.json`, `files-ui.json` and the `server` fallback are
  kept per fleet (keyed by tailnet). A token is only ever sent to the fleet it came from. Existing
  single files belong to the fleet the `server` file points at; other fleets start empty.
- **Names:** the picker shows each fleet's tailnet, host and when it was last reached; optional
  `fleetctl fleets name <fleet> <label>` for a friendlier label.

## Approaches considered

1. **Ask Tailscale to switch; the follower swaps the client (chosen).** One source of truth, and it
   reuses the code that already follows a switch made outside fleetctl.
2. Swap fleetctl's client without switching Tailscale. The other fleet is unreachable on the current
   tailnet, and the follower would undo it.
3. Embed tsnet so fleetctl sits on both tailnets at once. No switching at all, but a new dependency,
   per-user auth keys and a much larger change; not now.

## Non-goals and anti-goals

- Non-goal: two fleets on the same tailnet (one entry per tailnet stays).
- Anti-goals: offering or running a Tailscale switch on a fleet host (it would cut fleetd off from its
  agents and users); sending one fleet's token to another.

## Testing

A fake tailscaled LocalAPI (`FLEETCTL_TAILSCALED`) and a fake `tailscale` binary on PATH; never a real
switch on a fleet host. The first real switch is the operator's, on the laptop.

## Left to the builder

The key, the picker layout, profile matching details, and how per-fleet files are laid out on disk.
