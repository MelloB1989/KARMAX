# Who may use what: groups and customize.yaml

People reach the fleet through fleetd's address on the tailnet. Who a caller is comes from Tailscale alone. An admin
device may do everything and a guest device what it was lent (`fleetctl access`). Everybody else, and a guest beside
that, has what the groups of `customize.yaml` give. The file lies beside `fleet.yaml` on fleetd's host.

What a group can be given is one table in the code (`fleet/internal/allow`). A route that is not in it is closed to
groups, and a test over all of fleetd's routes fails for a new one that nobody decided about.

## A full example

```yaml
rate: 240                              # requests a minute for each login of a group (this is the default)

groups:
  builders:                            # sessions on fleetd's host, as before: FLEET-CHAT-API.md
    logins: [friend@example.com]
    access: [chat.view, chat.create, chat.send, chat.delete]
    dirs: [/srv/projects]
    user: builder

  developers:
    logins: [ada@example.com]          # full Tailscale logins
    devices: [nEXAMPLE1CNTRL]          # or devices, by StableID
    domain: example.com                # or everybody whose login is of this domain
    allow:
      - api: agents.chat
        profiles: [helpdesk]
        sessions: own
        open: 2
        day: 20
      - api: agents.view
      - api: tasks.view
        tasks: own
        repos: [web, "api-*"]
      - api: tasks.run
        agents: [agent-07]
        repos: [web]
        models: [sonnet]
        open: 1
        day: 5
      - api: tasks.follow
      - api: tasks.cancel
      - api: projects.view
        projects: ["web-*"]
      - api: files.get
        files: [tool]

profiles:
  helpdesk:
    about: Questions about the product
    agents: [agent-07]                 # sandboxes (fleet.yaml sandbox: true), unless trusted: true is written here
    brief: helpdesk.md                 # beside customize.yaml: the agent's instruction
    model: sonnet
    repos: [web, api]                  # their default branch as last fetched, in folders of these names
    exclude: ["*.pem", "*.key", "id_rsa*", ".env*", "*credentials*", "*service-account*.json"]   # the default
    tools: [Read, Grep, Glob]          # the default
    idle: 12h                          # the default
    slots: 1                           # turns at once on each agent; the default

files:
  tool: {dir: tool-files, path: /tool} # a folder beside customize.yaml
```

`domain` takes a login with exactly that domain, never a subdomain. A tagged device is in no group, a device shared from
another tailnet is in none by its domain, and domains where anybody can have a login (`gmail.com`) are refused.

## The APIs

With `access:` (sessions on fleetd's host, with the group's `dirs`, `sessions`, `user`): `chat.view`, `chat.create`,
`chat.send`, `chat.delete`. With `allow:`:

| `api` | Opens | Limits (**needed**) |
|---|---|---|
| `agents.chat` | `GET /v1/chat/profiles`, `/v1/chat/sessions…`: chat with a fleet agent | **`profiles`**, `sessions`: own or all (`own`), `open` (2), `day` (20) |
| `agents.view` | `GET /v1/status`: each agent's name, state, models, and whether it is busy; never with what | `agents` |
| `quota.view` | `GET /v1/quota`, of these agents' accounts | `agents` |
| `tasks.view` | `GET /v1/tasks`, `/v1/tasks/{id}`, `/v1/wait`: one's own. With `tasks: all` the list also has others' tasks, with agent, repo and times, and an id that says nothing | `tasks`: own or all (`own`), `repos` |
| `tasks.run` | `POST /v1/run` | **`agents`**, **`repos`**, `models`, `open` (2), `day` (20), `trusted` |
| `tasks.follow` | `POST /v1/tasks/{id}/followup`, `/answer`, on one's own task, while `tasks.run` still gives its agent, repo and model | |
| `tasks.cancel` | `POST /v1/tasks/{id}/cancel`, on one's own task | |
| `projects.view` | `GET /v1/projects`, `/v1/projects/{id}`: plans and how far they are, without briefs and messages | **`projects`** |
| `files.get` | `GET` and `HEAD` of a folder of `files:` | **`files`** |

Everybody in a group may ask `GET /v1/whoami`; `?detail=1` adds each right with its line and limits.

- `agents`, `repos`, `models`, `projects` and `profiles` take names or patterns; a `*` does not cross a `/`, but `"*"`
  alone is everything. A limit that is left out does not limit, except the counts, which have the defaults above.
- **Several entries add up, one by one.** A request must fit one entry whole: agents of one never go with repos of another,
  and each entry counts its own `open` and `day`.
- `tasks.run` picks only sandboxes, whatever `agents` says, unless `trusted: true` is in that entry.
- **`repos` of `tasks.run` limits what may be named, not what the agent can open.** A task runs any command in its agent's
  container, and reads all that is there, the agent's Claude login too. Give out agents whose subscription you would share.

## Changing the file

fleetd reads it within a second of a change; what somebody has open ends with the right to it.

```sh
fleetctl access check new.yaml     # is this one good? fleetd checks it, and changes nothing
fleetctl access check              # is the one in place good?
fleetctl access explain ada@example.com tasks.run
fleetctl access log --login ada@example.com -n 50
```

`fleetd -check` on the host checks both files. Unknown keys, names and empty limits are errors, with their line.

**A broken file is refused, and the last good one holds for ten minutes at most.** A login, device or domain that no longer
stands in the broken text loses its rights at once. fleetd's log says so when it breaks and again when the time is
over, the operator is notified, and an admin's `whoami` and `access explain` warn with the time left. A file that is gone, empty or
unreadable gives nobody anything, and so does a broken one when fleetd starts.

## Profiles: what a chat's agent can reach

Each answer is one run of Claude Code in the agent's container, beside its own work and taking none of its slots.

| What | How it is closed |
|---|---|
| The operator's tools, memory, secrets, other agents, `tell` | The run has no fleet token and no key: its environment is made anew with a path, a home and the locale. No MCP server, plugin, skill or settings file is loaded |
| GitHub | It has no token, and a checkout has no `.git` |
| Other tasks, their worktrees, other chats | It runs as an OS user of the chat's own, without capabilities and with no way to gain any. It can read what everybody in the container can, which is why the next row matters |
| Files outside the checkouts | Claude Code has only the profile's tools. Before each one a hook resolves the path, links too, and refuses whatever is outside the chat's folder or not understood. `@path` in a message, which Claude Code would read by itself, is broken up |
| Files in the checkouts | Links, `exclude`'s names and files with a private key are left out; the log names the last |
| The Claude login | It comes on a file descriptor: it is in no file and no environment of the chat's user. An answer with one of the container's keys in it, as it is written, is kept back |
| A dialog that waits for a person | `AskUserQuestion` is not there, and what would ask for permission is refused |

**What remains.**

- The login is in the memory of the run itself. With the default tools nothing here reads memory; a fault in
  Claude Code, or in its file tools, could. The check of the answer finds the key as it is, not one that is spelled out,
  reversed or encoded.
- With `Bash` in `tools`, whoever chats can have the login read out. `fleetd -check` and `access check` warn of it. `WebFetch`
  and `WebSearch` let the agent carry what it has read to any address, and a page can tell it what to do.
- A person can talk the agent into showing its brief and everything in its checkouts. Put nothing there that the group
  may not read.
- Chats use the agent's Claude subscription. `open`, `day` and `slots` bound it. A chat is `paused` while the account is held back.
- With `trusted: true` a profile may use an agent that has the operator's code and accounts in its container. All that
  keeps a chat from them is this table.

## The log

Each request made with a group's rights is an event in fleetd's ledger: login, device, API, route, path, status, allowed or
refused. What was said is never in it. A read, a refusal or a request over the rate is noted once a minute for each login. A route
that groups cannot be given is noted as `(closed)`.

## Files

`GET /tool` answers with the folder's `install.sh`, each `__BASE__` in it replaced by the address fleetd was asked at
(`http://fleet.example.com:7878`), and `GET /tool/<file>` with that file; ranges and `HEAD` work.

```sh
curl -fsSL http://fleet.example.com:7878/tool | sh
```

Nothing lists the folder. Links, files with a leading dot and anything that is not a plain file do not exist for it. No type a browser would run
is served as such: HTML comes as bytes to keep. Admin devices may download from every folder.
