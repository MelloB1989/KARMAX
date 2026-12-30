# Terminals through the Fleet Desk API

A terminal is a desk session whose command is not plainly Claude Code: `shell` (a login shell),
`bash`, `htop`, `claude; bash`, `claude $(id)`, `claude --version`, `claude doctor`. It runs as the
account that fleetd runs as, so whoever has one can read every file and token of that account. The
desk and the API decide it with one function, `fleetapi.IsTerminal`: `claude` followed by nothing
but the flags of a conversation (`--model`, `--effort`, `--resume`, `--continue`, `--session-id`,
`--name`, `--permission-mode`, `--allowedTools`, `--disallowedTools` and a few more), each with one
plain word as its value, is Claude Code; everything else is a terminal. So is every form of claude
that ends at once or is no conversation (`--version`, `--help`, `-p`, `doctor`, `update`, `mcp`, any
other word after `claude`) and every flag that names a file or program of the caller's
(`--settings`, `--mcp-config`, `--plugin-dir`, `--add-dir`). Sessions kept in `desk.json` from
before are judged by the same function. A session's `kind` in the API is `"terminal"` for one.

A Claude Code session is a terminal too once its Claude Code has ended (`/exit`): the shell after
it, or what was typed there, holds the pane. The desk sees it at once (the pane's own process is no
longer the line it started with). While that line still holds the pane, the session is Claude Code,
whatever Claude Code runs in front of itself for a while (an editor, a job); `run` then says what runs,
and nothing recorded of it outlasts it. Back in Claude Code (a restart of the session brings it
back), it is Claude Code again.

### When Claude Code ends

- `desk.terminals` absent or `true`: the shell after Claude Code stays, as before, and the session is
  a terminal from that moment: the list, watch, type, paste, tell, chat, rename and end ask the gate
  of it. A connection to it that somebody without the right to terminals has open (they could type
  into Claude Code) is cut as soon as the desk shows the change, and for such a caller the pane is
  looked at right before each write: once Claude Code's line no longer holds the pane, no more of
  their keys go to it. A caller with the right is asked nothing more.

A caller without the right to terminals who types into a Claude Code session never has a tmux
client of their own to type into: theirs is attached read-only (it sizes the window as a typist's
does), and each of their writes goes, in order and after the look at the pane, as literal bytes into
the session's one pane by its id (`tmux send-keys -H`). tmux's prefix key, its command prompt, a new
window and a split are therefore bytes for Claude Code, not tmux's; the mouse (no menu, no
scrolling), focus events and the terminal's answers to the client's questions are dropped. A session with
another window or pane than its Claude Code's is refused them, and cut off when one appears. A
caller with the right keeps the real client.
- `desk.terminals: false`: a Claude Code session started from then on has no shell after Claude Code.
  Its pane says that Claude Code ended and waits, reading no keys; end the session, or start a new
  one. A restart brings Claude Code back, also in a session that was left at its shell before the
  setting. A pane that exists from before the setting still has its shell after Claude Code: it is a
  terminal as soon as that shell runs, so nobody reaches it.

A request never sets a session's environment, OS user or owner (`env`, `user`, `owner` are not read
from `POST /v1/desk`); its command is started as the gate judged it, trimmed. A tell finds its
session by name or by a label, and the gate is asked of the very session found, in the same step.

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
/v1/screens`. `GET /v1/desk/file?path=P` reads any file of fleetd's account, as a shell could, so it
asks the gate always, of whatever session or none: no client of the desk fetches a session's
pictures or attachments by it. The chat API never counts a terminal as a chat, Claude Code in it or not.

`desk.terminals` does not cover the Files routes (`/v1/files`, `/v1/files/read`, `/preview`, `/tar`, `/put`,
`/untar`, `/op`; [AGENT-FLEET.md](AGENT-FLEET.md)): they read and write any file of fleetd's account
for the full token and admin devices whatever `desk.terminals` says. `host_files: {enabled: false}`
in fleet.yaml closes them.

The gate lets through:

- an admin device that Tailscale names now: not shared in from another tailnet, not a tagged
  machine, not fleetd's own machine over the tailnet;
- the same device over the local network, by its own key, when `desk.terminals` is `true`;
- on the host itself, on the `api` listener: the full token (the operator's or the orchestrator's)
  only when the system says that the other end of the connection belongs to fleetd's own account or
  root (`internal/sockowner`, the proof that fleetctl asks before it sends a token, turned round).
  Where the system cannot say (Windows, or WSL1, whose table lists no socket with an owner),
  `absent` stays as before and `true` or `false` refuse. A connection the system does not list with
  an owner, though it lists others (not taken yet, or closed already), is never proof: refused.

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

- A Claude Code session can run commands itself, as the account it runs as: a prompt is enough, and
  so are the settings, hooks and MCP servers that Claude Code reads from the folder it starts in and
  from that account's own files. `--settings` and `--mcp-config` on the command line make a session
  a terminal, but the files Claude Code reads anyway do not. `false` closes terminals; it does not
  make the desk harmless.
- Keys that a caller without the right sent the moment before Claude Code ended may still reach the
  shell after it: the pane is looked at before each write, but tmux hands the keys on a moment later,
  and Claude Code may end in between. With `false` there is no shell to reach.
- What Claude Code runs in front of itself (an editor, an interactive shell it starts) gets the keys
  of whoever may type into Claude Code, as Claude Code itself could run it.
- A lead that runs under the operator's own OS account has a shell of that account anyway. Only an
  OS user of its own (`leads.user`) stops that.
- A process under fleetd's own account passes the proof on the host: it is that account.
