# Terminals through the Fleet Desk API

A terminal is a desk session whose command is not plainly Claude Code: `shell` (a login shell),
`bash`, `htop`, `claude; bash`, `claude $(id)`. It runs as the account that fleetd runs as, so
whoever has one can read every file and token of that account. The desk and the API decide it with
one function, `fleetapi.IsTerminal`: `claude` followed by nothing but plain words and flags
(letters, digits and `-_.,:=@/+%`, one space between them) is Claude Code; everything else is a
terminal. Sessions kept in `desk.json` from before are judged by the same function. A session's
`kind` in the API is `"terminal"` for one.

## The setting

```yaml
desk:
  terminals: true   # absent: as before; false: closed on every route; true: also over the local network
```

| `desk.terminals` | Tailscale (admin device) | The host itself (operator's token) | Local network (C3) |
|---|---|---|---|
| absent | yes | yes, with the proof of the account | no: `403` with `"use": "tailscale"`, so the client asks over Tailscale ([FLEET-LAN.md](FLEET-LAN.md)) |
| `false` | no | no | no |
| `true` | yes | yes, with the proof of the account | yes, by the device's own key |

## Who gets in

Every route that starts, lists, watches, types or pastes into, tells, renames or ends a desk session
asks the same gate (`internal/server/terminals.go`) when the session is a terminal:
`POST /v1/desk`, `GET /v1/desk` (a terminal is left out of the list), `PATCH` and `DELETE
/v1/desk/{name}`, `POST /v1/desk/{name}/tell`, `POST /v1/desk/paste`, `DELETE
/v1/desk/workspaces/{id}?end=1`, `GET /v1/term/desk:{name}` (watch, type, shell) and `GET
/v1/screens`. The chat API never counts a terminal as a chat, Claude Code in it or not.

The gate lets through:

- an admin device that Tailscale names now: not shared in from another tailnet, not a tagged
  machine, not fleetd's own machine over the tailnet;
- the same device over the local network, by its own key, when `desk.terminals` is `true`;
- on the host itself, on the `api` listener: the full token (the operator's or the orchestrator's)
  only when the system says that the other end of the connection belongs to fleetd's own account or
  root (`internal/sockowner`, the proof that fleetctl asks before it sends a token, turned round).
  Where the system cannot say (Windows, or WSL1, which lists no connection), `absent` stays as
  before and `true` or `false` refuse.

Lead tokens, agent and sandbox keys, the console, guests and people in groups are refused; no entry of
customize.yaml can give this right. A request from a web page (`Origin`, or `Sec-Fetch-Site` other
than `none`) is refused. No GET starts or changes anything, and no answer has a CORS header.

While a terminal is open the gate is asked again every 10 seconds and at once when anybody's rights
change: a tag taken away, a device that Tailscale no longer names or names as another person's, or
the setting turned off cuts the connection.

A device has at most 4 terminal connections open at once.

`GET /v1/about` has `"terminals": 1` for a caller who may open one.

## What is recorded

`fleet.term` events: open (started), start and end of each watch or type (joined, left), close (ended):
who, which device (Tailscale's number, or `host`), which way (`tailscale`, `lan`, `local`), when, and
how it ended. Never what was typed or shown. The first terminal from a device is a notification to
the admins' devices (its key is the device's, so it comes once).

## Limits

- A Claude Code session can run commands as well. `false` closes terminals; it does not make the desk
  harmless.
- A lead that runs under the operator's own OS account has a shell of that account anyway. Only an
  OS user of its own (`leads.user`) stops that.
- A process under fleetd's own account passes the proof on the host: it is that account.
