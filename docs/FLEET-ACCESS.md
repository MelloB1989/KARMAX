# Who may use what: groups and customize.yaml

People reach the fleet through fleetd's address on the tailnet. Who a caller is comes from Tailscale alone. An admin
device may do everything and a guest device what it was lent (`fleetctl access`). Everybody else, and a guest beside
that, has what the groups of `customize.yaml` give. The file lies beside `fleet.yaml` on fleetd's host.

What a group can be given is one table in the code (`fleet/internal/allow`). A route that is not in it is closed to
groups, and a test over all of fleetd's routes fails for a new one that nobody decided about.

A login that is no email, or has no name at Tailscale, gets both under `people:`, which gives no right:
[Who writes](FLEET-CHAT-API.md#who-writes).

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
        turns: 150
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
    repos: [web, api]                  # their default branch as last fetched, in folders of these names; each has .fleet-commit, which says the commit
    more_repos: {names: ["*"], except: [infra]}   # those a chat may open while it runs (below)
    exclude: ["payroll*", hr/private]  # files that stay out, beside those that always do (below)
    tools: [Read, Grep, Glob]          # the default
    idle: 12h                          # the default
    slots: 1                           # turns at once on each agent; the default

files:
  tool: {dir: tool-files, path: /tool} # a folder beside customize.yaml
```

`domain` takes a login with exactly that domain, never a subdomain. A tagged device is in no group, a device shared from
another tailnet is in none by its domain, and domains where anybody can have a login (`gmail.com`) are refused.

## The names fleetd answers to

fleetd answers only to its own names, on every listener and for every caller. A request's `Host` must be one of these:

- any IP address, or `localhost`, with any port;
- the machine's Tailscale name, short (`box-ts`) or in full (`box-ts.example.ts.net`), and its hostname;
- a name in `fleet.yaml` itself: in a listen address, a host's `fleetd_url` and `otlp_url`, `ssh.bind`, `console.fleetd_url`
  or `karmax.asks.callback_url`;
- `host.docker.internal`, the containers' name for fleetd's host;
- a name under `names:`, for one of your own in DNS or `/etc/hosts`, or that of a proxy in front of fleetd. A proxy that
  passes the caller's `Host` on needs that name here; `X-Forwarded-Host` is not read. There are no wildcards.

```yaml
names: [fleet.example.com]
```

Letter case, the port and a dot at the end do not matter. Any other name gets 403, with a token too. fleetd logs it with
the names that work, once for each name, and at most 50 names for each listener. A refusal has fleetd ask tailscaled
again, at most once a second, so a new Tailscale name works from the second request. Until tailscaled has said the
machine's name, a request waits for its answer, and an unknown name gets 503 instead; addresses and the other names work meanwhile.

The install lines (`/install.sh`, `/install.ps1`) under another name get a fixed script instead of the 403, as
`curl -f` would not show why: it says that nothing was installed and what to do, and fails. A folder of `files:`, as
`/tool`, gives the 403; its address without `-f` shows the reason.

`fleetd -check` prints the names of each listener. `fleetd -check -as box-ts:7878` also asks each listener's check by that
name, says served or refused, and fails when one refuses; `-as` may be given more than once. It starts no fleetd and
writes nothing. The chat API and the rights of groups are stricter: they take the tailnet
address and the MagicDNS name alone.

## The APIs

With `access:` (sessions on fleetd's host, with the group's `dirs`, `sessions`, `user`): `chat.view`, `chat.create`,
`chat.send`, `chat.delete`. With `allow:`:

| `api` | Opens | Limits (**needed**) |
|---|---|---|
| `agents.chat` | `GET /v1/chat/profiles`, `/v1/chat/sessions…`: chat with a fleet agent | **`profiles`**, `repos` (More repos, below), `sessions`: own or all (`own`), `open` (2), `day` (20), `turns` (150), `per_subject` (no limit), `models` and `efforts` (no switching) |
| `agents.view` | `GET /v1/status`: each agent's name, state, models, and whether it is busy; never with what | `agents` |
| `quota.view` | `GET /v1/quota`, of these agents' accounts | `agents` |
| `tasks.view` | `GET /v1/tasks`, `/v1/tasks/{id}`, `/v1/wait`: one's own. With `tasks: all` the list also has others' tasks, with agent, repo and times, and an id that says nothing | `tasks`: own or all (`own`), `repos` |
| `tasks.run` | `POST /v1/run` | **`agents`**, **`repos`**, `models`, `open` (2), `day` (20), `trusted` |
| `tasks.follow` | `POST /v1/tasks/{id}/followup`, `/answer`, on one's own task, while `tasks.run` still gives its agent, repo and model | |
| `tasks.cancel` | `POST /v1/tasks/{id}/cancel`, on one's own task | |
| `projects.view` | `GET /v1/projects`, `/v1/projects/{id}`: plans and how far they are, without briefs and messages | **`projects`** |
| `desk.view` | `GET /v1/chat/sessions`, one, and its messages: the named sessions of fleetd's desk, tool calls and their input included | **`sessions`** (names or patterns) or **`projects`** (their leads), or both |
| `desk.send` | `POST /v1/chat/sessions/{id}/messages` to the named ones, `DELETE …/messages/{message}`, one's own that waits, and `POST …/messages/{message}/out`, one's own that stands in the input box, and `POST …/stop` | the same, and `models`, `efforts` to switch to |
| `desk.answer` | `POST /v1/chat/sessions/{id}/answer`: answer what the named ones ask, in one's own words too | the same |
| `desk.create` | `GET /v1/chat/folders`, and `POST /v1/chat/sessions` with a `folder` or a `name`: start a session of the desk by such a name. The first of `sessions` that ends in `*` is the prefix of names made from a title | **`sessions`**, **`dirs`** (and below), `models`, `efforts`, `open` (2 of one's own at a time) |
| `desk.end` | `DELETE /v1/chat/sessions/{id}` of the named ones | `sessions` or `projects` |
| `memory.recall` | `GET /v1/memory/recall`, `POST /v1/memory/suggest`: the shared memory, at their own machine and for agents on their tasks ([AGENT-FLEET.md](AGENT-FLEET.md), "Memory in people's sessions"). And how much of KARMAX's memory a person's own messages may draw on, in the sessions of the desk and the chats it names. Asked anew for every message | **`reach`**: `shared` (what the company shares and nothing else; every group that may read along needs it; fleet.yaml must have `memory.boundary`, and this right is the permission to read that section, so nobody of another company should have it), and with `memory: {wide: true}` in fleet.yaml also `own` (what they told themselves), `organisation` (that, and their company's shared section), `all` (that, and the operator's memory: for operators); and one or more of **`sessions`** (names or patterns), **`projects`** (their leads), **`profiles`** (chats with agents). Where anybody else may read the session, what is the writer's alone is left out, whatever that reader has, and the reader with the fewest rights decides on the rest: with `organisation` nobody there gets more, and with no `memory.recall` there the session gets no memory at all. So give it to every group that may read along. Readers are the people of such groups, the session's owner, and whoever may act as its OS user (`user:`, `as_operator`), has a session there, or may write or answer in another session of it (a table in [AGENT-FLEET.md](AGENT-FLEET.md), "Memory in people's sessions"). An admin of the fleet reads every session, and counts only where a group names them too |
| `fleet.board` | `GET /v1/board`: each agent, its state, and the title, project and repo of its task | `agents`, `projects` |
| `approvals.view` | `GET /v1/approvals/board`, `/v1/approvals/{id}/detail`: what waits for a yes or no, and what was decided in the last 7 days, with the exact arguments | `agents`, `projects`, `kinds` |
| `approvals.decide` | `POST /v1/approvals/{id}/decide`, on one that `approvals.view` shows too | **`kinds`**, `agents`, `projects` |
| `notify.send` | `POST /v1/notifications/send`: a message to a person's inbox and phone, under the sender's name | `groups` (whose members they may write to), `day` (messages in 24 hours, one per receiver; 20 unless set) |
| `agents.watch` | `GET /v1/agents/{slot}/chat`, `/messages`, `/stream`: watch these agents at their work, read only | **`agents`**, `projects`, `detail`: all or words (`all`) |
| `agents.steer` | `POST /v1/agents/{slot}/chat/messages`, `/answer`: write to these agents about their open task | **`agents`**, `projects` |
| `people.setup` | `GET /v1/people/setup`: [who is set up](#who-is-set-up), and who is missing | |
| `files.get` | `GET` and `HEAD` of a folder of `files:` | **`files`** |

Everybody in a group may ask `GET /v1/whoami`; `?detail=1` adds each right with its line and limits.
So may everybody ask for their own [notifications](#notifications).

- `agents`, `repos`, `models`, `projects` and `profiles` take names or patterns; a `*` does not cross a `/`, but `"*"`
  alone is everything. A limit that is left out does not limit, except the counts, which have the defaults above.
- **Several entries add up, one by one.** A request must fit one entry whole: agents of one never go with repos of another,
  and each entry counts its own `open`, `day` and `turns`.
- `open` and `day` count a login's chats (or tasks), at once and started in 24 hours; `turns` counts the answers a login gets in
  24 hours, over all its chats. Who has had them all is told so, with the time until the next. Admins have no `turns`.
- `per_subject` of `agents.chat` is how many chats a person may have on one `subject` that are not ended; a sleeping one counts.
  The subject is the app's own key ([FLEET-CHAT-API.md](FLEET-CHAT-API.md#chat-with-a-fleet-agent)); a chat without one counts as `none`. With 1,
  a second start goes on in the chat that is there. Of several entries the most generous counts. An admin has the `per_subject` of the
  entries that name them. Several sessions side by side are for the desk (`desk.create`), not for these chats.

  ```yaml
  groups:
    customers:
      domain: example.com
      allow: [{api: agents.chat, profiles: [helpdesk], per_subject: 1}]
    operators:
      logins: [ada@example.com]
      allow: [{api: agents.chat, profiles: [helpdesk, operations], open: 5, per_subject: 1}]
  ```
- `models` and `efforts` of `agents.chat` let a person switch their own chat (see the paragraph on `models: [opus, sonnet]` below). Which
  models there are, their labels and the efforts of each is Claude Code's word, asked of an agent once an hour while any entry has `models`. The choice
  stays with the chat on every agent and after a sleep. It is checked at each answer: what the entry no longer gives, the profile's own `model`
  replaces, and it comes back with the right. An agent whose `models:` in fleet.yaml do not have it is passed over.
- `tasks.run` picks only sandboxes, whatever `agents` says, unless `trusted: true` is in that entry.
- **`repos` of `tasks.run` limits what may be named, not what the agent can open.** A task runs any command in its agent's
  container, and reads all that is there, the agent's Claude login too. Give out agents whose subscription you would share.

A fork of KARMAX can add APIs of its own, for the routes of its extensions: [FLEET-EXTENSIONS.md](FLEET-EXTENSIONS.md).
They are given, explained and logged like these.


### The desk's own sessions

`desk.*` opens sessions that nobody in the group started: a project's lead, or one the operator works in.

> **`desk.send` is a shell as the OS user the session runs as**, which for a lead and for the operator's own sessions
> is fleetd's: what is written there, Claude Code does, with all that user can read, write and reach. `desk.answer`
> takes free text too, so give it to nobody you would not give `desk.send`.

> **`desk.create` is a shell too**, in any of its `dirs` and from there wherever that user gets: as the group's `user:`,
> or as fleetd's own with `as_operator: true`. The group must have one of the two.

Everybody at the operators may chat with every lead, and the developers with none; they see the board:

```yaml
groups:
  operators:
    logins: [ram@example.com]
    allow:
      - {api: desk.view, projects: ["*"]}
      - {api: desk.send, projects: ["*"]}
      - {api: desk.answer, projects: ["*"]}
      - {api: fleet.board}
  developers:
    domain: example.com
    allow:
      - {api: fleet.board, projects: [shop]}
```

`sessions` is a list of names, and `*` stands for any part of one; there is no `own` or `all` here. `["*"]` is every
Claude Code session of the desk, other people's chat sessions too. `projects: [shop]` is that project's lead, as
fleetd started it, and `projects: ["*"]` is every lead. Prefer it for leads: `sessions: ["lead-*"]` goes by the name alone,
and takes any session called so, one the operator made by hand too. Each right is given by itself: who has only `desk.send` cannot read. A session that runs a
plain shell is not Claude Code's, and in none of these. A session that no `desk.*`
entry of the caller's names is not there for them (404), and one that is named, but not for this, refuses it (403). Every
message says who wrote it, an admin's too: see [Who writes](FLEET-CHAT-API.md#who-writes). The log has the login, the API and the session of each.

`desk.create` never makes a lead: names that begin with `lead-`, `chat-` or `agent-` are refused, and so is a title that
begins with the word "lead". A session of `desk.create` belongs to the desk: `access:` gives nobody anything of it, not its starter either, so give
`desk.view` and `desk.send` for the same names. It stays when its starter leaves the group, until somebody ends it.
Renaming, workspaces, pasting, files and terminals of the desk (`/v1/desk…`) stay the admins'.

`models: [opus, sonnet]` in an entry of `desk.send` or `agents.chat` lets its people switch a session to these, and
`efforts: [low, high]` beside it to these efforts (`low`, `medium`, `high`, `xhigh`, `max`; `["*"]` is all). Without
`models` they switch nothing; they still write. A model goes by the name Claude Code takes, short or full; one it does not
have is left out. In `desk.create` the two are what a session may be started with.

**`agents.watch`: who has it reads these agents' briefs, code and what their tools are given** (a command, the text of
an edit). What a tool puts out is not shown, and of a subagent only what it is for. `detail: words` shows what the agent
says and is told and, of a tool, its name and the file or program alone. No other right gives it, and it is asked again
while a stream is open. Two things are never shown:

- **Secrets**: those fleetd holds, the container's own keys, and what looks like one (known tokens, private keys,
  passwords in addresses, whatever a name that sounds secret is given) are blanked. Of a tool that has a file of
  secrets by its path (`.env*`, `*.pem`, `*.key`, `kubeconfig`, `credentials*` and the like) only the path is shown. That is a net, not a wall: a password in plain
  words that nothing marks as one goes through. Give `agents.watch` to those who may read the code.
- **Another person's work**: a task that a member or a guest gave is theirs alone to watch, also for an admin; so is a
  session that had such a task before, and an agent that has a person's chat. All that is said is `private`.

**`agents.steer`: who has it makes these agents do things, with the agents' rights**, whatever those are: their
repositories, accounts and hosts. It takes `agents.watch` of the same agent and project. A message is a follow-up to the
agent's open task, signed with [who writes](FLEET-CHAT-API.md#who-writes) as every message is, filed under the task for whoever gave it. It goes only while that task is open
and that agent's: when it is over by the time the message can go out, it is not sent.

```yaml
groups:
  developers:            # see the fleet
    allow:
      - {api: fleet.board}
      - {api: agents.watch, agents: ["agent-*"], detail: words}
  operators:             # and steer it
    allow:
      - {api: fleet.board}
      - {api: agents.watch, agents: ["agent-*"]}
      - {api: agents.steer, agents: ["agent-*"], projects: [shop]}
```

`fleet.board` has no briefs and no messages. A task's title is its plan's; a task outside a plan has none, so the board
shows its id as words, which are the first four of its brief when fleetd made the id. With `projects`, an agent whose
task is of another project, or of none, is shown with its state alone. Plans are read every 15 seconds at most.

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
over, the operator is notified, and an admin's `whoami` and `access explain` warn with the time left. A file that is gone or
unreadable gives nobody anything, and so does a broken or empty one when fleetd starts.

**An emptied file is a broken one too**, for an editor that was stopped leaves one: everybody keeps what they had, for the same ten
minutes at most. To take all access away at once, write `groups: {}`, or delete the file.

A change counts once the file has stayed as it is for 0.2 seconds. While it is being saved it can be empty, gone or cut short, and what is cut
off can be a limit.

**Nobody has memory while the file is bad**, an admin neither: broken, emptied, gone, unreadable, or with a memory right that fleet.yaml does not
allow. Such a file does not say who else may read a session. All else goes on as above, `fleetctl access check` says so, and memory is back by itself
once the file is good. A message sent while a change settles waits for it, 0.3 seconds at most, and then goes without notes. `groups: {}` is a good
file, so an admin keeps memory with it; deleting the file takes it from them too, until there is one again or fleetd starts anew.

## Profiles: chats that belong to no agent, and commands with lent access

```yaml
profiles:
  helpdesk:
    agents: ["*"]          # names or patterns; a pattern takes only sandboxes, unless trusted: true
    idle: 2h               # then the chat sleeps: its files, processes and user's folder go from the agents
    keep: 90d              # then it is ended; 90d is the default
    lend: [gh-read]        # secrets of `fleetctl secret` that the commands below may be given
    commands:
      github:              # the model's tool mcp__fleet__github
        about: Reads issues and pull requests of acme/web
        run: [gh, api, --method, GET]          # no shell; the program by its name, from root's folders
        secret: {GH_TOKEN: gh-read}            # variable: secret
        args: "repos/acme/web/(issues|pulls)(/[0-9]+)?"   # all the model's arguments, joined by a space, as a whole
```

**Pool.** With a pattern in `agents`, or with `keep`, each answer comes from the agent that already has the chat, else from the one with
the most room: fewest chats, no busy slot, then quota, as `fleetctl pick` counts it. One that is held back or down is passed over. When an
account runs out in the middle, the same message goes to another agent and the person sees no error. After each answer fleetd takes Claude
Code's own session file (at most 32 MB, `chat-sessions/` in its state folder, 0600) and gives it to the agent of the next one. Without that
file the chat goes on from the text of what was said. It goes when the chat ends. Of one login 512 MB are kept: beyond it the chats longest
without a word lose theirs. A sleeping chat that is written to counts as `open` again, and is refused (429) where there is no room. A profile with neither key is as before: `idle` ends its chats.

**Commands.** The model only asks. fleetd checks the arguments and runs the program in the container as a third user, which the chat's user
cannot look into, for at most 60 seconds and 64 KB of output. An argument has no space, is no option and has no `..`. The secret is opened
when a turn first needs it, is in that program's environment alone (`gh` and the like take a token from nowhere else; root can read it there while the program runs, and so can root of a neighbouring container that shares the PID namespace, by switching to that user), and is forgotten with the turn; each opening is in `fleetctl secret`'s
audit as `chat:<profile>`. What the program prints is cleaned of it, also as base64, hex or in an address, and an answer or session with it in is kept back.
**The assistant's own voice.** `persona: {file: ..., sections: [...]}` in fleet.yaml is a text that goes before a profile's brief, and into the
system prompt of the desk's and the leads' sessions; never into the fleet's workers'. `persona: false` in a profile leaves it out. A changed text
holds from a desk session's next start, and from a chat's next answer, which then begins a new session of Claude Code from what was said.
`fleetd -check` prints which headings are told.

**A command must be safe to repeat.** When fleetd restarts in the middle of one, or an answer is lost, the model is told that it may have run,
and may ask again.
Whoever chats can have the model send anything `args` lets through: name hosts and paths, never `.*`. Lend a token that can only read.

**More repos.** Every repo in `repos` is laid out before the first answer, so many of them make each start slow. `more_repos` are laid
out only when the model opens one, with the tool `open_repo`; without a name the tool lists them. They cost the start nothing.

```yaml
repo_rights: who-reads                 # the extension that is asked who may read what; without it, the groups' repos
groups:
  developers:
    domain: example.com
    allow:
      - {api: agents.chat, profiles: [helpdesk], repos: ["*"]}      # or names and patterns: [web, "api-*"]
profiles:
  helpdesk:
    agents: ["*"]
    repos: [web]
    more_repos:
      names: ["*", billing]            # "*" is every repo right in the code folder; one that is not there is written out
      except: [infra, "secret-*"]      # names or patterns, in any case of letters
      about: {billing: Invoices}       # else the first line of its README.md
```

- A repo is laid out as those of `repos` are: its default branch, without what `exclude` and the filter for secrets keep out, to be read only.
  At most 8 are open at once beside `repos`, each of at most 200 MB and 30,000 files, and laying one out may take 60 seconds. A ninth is
  opened in the place of one that the model names. A chat that wakes, or moves to another agent, gets back what it had open, behind its first
  answer.
- A repo called `files` cannot be in a chat, for the folder of that name holds the files that people attach: `customize.yaml` with one in
  `repos` or `more_repos` is refused, and `"*"` leaves it out.
- **Who may read what.** Without `repo_rights`, the `repos` of the group's `agents.chat` entry say it, for `repos` of the profile too; an entry
  that gives a profile with `more_repos` must have them, and `"*"` is all. With `repo_rights` the extension is asked
  ([FLEET-EXTENSIONS.md](FLEET-EXTENSIONS.md#say-who-may-read-a-repo)), for the profiles without `more_repos` as well, and where the entry has
  `repos` both must say yes. Admins may read all, but where an extension says it they are asked about like everybody.
- `repo_rights` holds as fleetd started with it, for extensions start only then: after a change, restart fleetd (`-check` says so). An
  extension that is still starting, failed to start or is not switched on stops the chats: each says why, and goes on with everything it had
  once the extension runs; that wait does not count towards the time after which a chat ends. One that failed to start is tried again when fleetd is restarted.
- A repo that somebody may not read is not laid out for them, not in the list and not in the brief, and `open_repo` answers as for a name that
  does not exist. fleetd's log has the reason. No answer from the extension is a no.
- The right is asked for before each answer and whenever a repo is opened. One that is lost while an answer is being written takes effect before
  the next: all files of the chat go and are laid out without that repo, and Claude Code's session, which has the text it read, is dropped.
  The chat goes on from the messages, which stay as they are, even where they quote the repo.
- fleetd does not know what a chat from before this version has read. So, where rights are asked for, each such chat may lose its
  session once, at its first answer after the upgrade, and goes on from its messages.
- With `sessions: all` somebody may write in another person's chat. An answer then reads only what the owner **and** everybody who wrote one of
  the messages it answers may read. So a colleague who may read less than the owner, and writes in the chat, makes it drop its files and its
  session as above. **Who reads along sees what earlier answers quote, also from repos that they may not read themselves**: give
  `sessions: all` only to those who may see all of a profile's repos.
- **A repo that is not in the code folder** is fetched when it is first asked for, if its name is written out and `fleet.yaml` has `chat_fetch`.
  The model is told to ask again in a minute when that takes longer than 25 seconds. It is a shallow clone in `chat-repos/` of fleetd's state
  folder, never in the code folder, and is fetched again when it is opened and older than 10 minutes; when that has failed for a day, the list says of which day the clone is. One is fetched at a time, for at most 10
  minutes and 2 GB.

  ```yaml
  chat_fetch:
    url: https://git.example.com/acme/{repo}.git
    token_env: CHAT_FETCH_TOKEN          # or token_file: an absolute path, mode 0600; one that can only read
    limit: 5gb                           # of all clones together: past it the one unused longest is removed
    floor: 5gb                           # what stays free of fleetd's disk, else nothing is fetched
  ```

  `floor` holds for an agent's disk too: below it no repo is opened there. Only folders that fleetd itself made in `chat-repos/` are removed.
- A repo that is a symbolic link in the code folder, or whose `.git` is one or leads to another folder (a worktree), is not laid out, in `repos`
  neither.

`fleetd -check` names each repo of `repos`, `names` and `except` that does not exist, and says in one warning how many will be fetched.

**Which agents.** The chat's user is one more user of the agent's container. `/work` is closed to it. The code (`code` in fleet.yaml, where it is
not in the agent's closed home) and the mirrors (`mirror_dir`) are the host's folders: before each turn root tries, as that user, whether they can
be opened, and if so no chat runs on that agent; fleetd's log and `access explain` say which folder, and `fleetd -check` warns of agents
that have one. Close it to others (`chmod o-rwx`) or name other agents. Sandboxes have neither. `/tmp` is not closed: what the agent's own
work leaves there with modes that let others read is kept from the chat by the hook alone, and with `Bash` in `tools` by nothing.

`fleetd -check` checks all of this but whether the secret exists; `fleetctl access explain <login>` says it in words.

## Profiles: what a chat's agent can reach

Each answer is one run of Claude Code in the agent's container, beside its own work and taking none of its slots.

| What | How it is closed |
|---|---|
| The operator's tools, memory, secrets, other agents, `tell` | The run has no fleet token and no key: its environment is made anew with a path, a home and the locale. No plugin, skill or settings file is loaded, and no MCP server but the one that passes on requests for the profile's `commands` |
| GitHub | It has no token, and a checkout has no `.git` |
| Other tasks, their worktrees, other chats | It runs as an OS user of the chat's own, without capabilities and with no way to gain any. `/work` is closed to it. It can read what else everybody in the container can, which is why the next row matters |
| What the agent's user could plant | Root's scripts, the hook and the run look programs up in root's folders alone. `claude` is a copy that root makes, of a file and folders that are root's own and, where the image wrote its sha256 down, of that very file; else no chat starts, and fleetd's log says why. With `Bash` in `tools`, `node`, `go` and the rest of `/usr/local/bin` are therefore not on the path |
| Files outside the checkouts | Claude Code has only the profile's tools. Before each one a hook resolves the path, links too, and refuses whatever is outside the chat's folder or not understood. `@path` in a message, which Claude Code would read by itself, is broken up. A path with spaces or signs of its own is refused, and so is every request when the hook takes over 20 seconds |
| Files in the checkouts | Left out are links, the names below, those of `exclude`, and files with a secret in their text; the log names the last. The checkout is its chat's alone: not even the agent's own user reads it |
| The Claude login | It comes on a file descriptor: it is in no file and no environment of the chat's user. An answer with one of the container's keys in it, as it is written, is kept back |
| A dialog that waits for a person | `AskUserQuestion` is not there, and what would ask for permission is refused |

**Always left out of a checkout**, in any folder and any case of letters:

- by name: `.env*`, `*.env`, `.npmrc`, `.netrc`, `.pypirc`, `.pgpass`, `.htpasswd`, `.docker/config.json`,
  `kubeconfig`, `wp-config.php`, `*.pem`, `*.key`, `id_rsa*`, `id_ed25519*`, `id_ecdsa*`, `*.p12`, `*.pfx`, `*.p8`, `*.ppk`, `*.jks`,
  `*.keystore`, `*.ovpn`, `*.tfstate*`, `*.tfvars`, `*service-account*.json`, `serviceAccountKey.json`, `*firebase-adminsdk*`;
- data files (`json`, `yaml`, `yml`, `env`, `txt`, `ini`, `conf`, `properties`, no ending) with `secret` or `credentials` in their path. Code is not: `SecretField.tsx` stays;
- `.sql` files that are dumps: over 1 MB, or with rows in them (`INSERT … VALUES`, `COPY … FROM stdin`). Schemas and migrations stay;
- files with a private key in their text, a key of AWS, GitHub, Anthropic, Slack or Google, or a URL with a password that is no plain placeholder.

`*.example`, `*.sample` and `*.template` pass the rules for names, not those for texts, and not your own `exclude`. The agent is told that
files which may hold secrets are left out.

A change of a profile's `repos`, `exclude` or brief reaches open chats with their next answer: their files are laid out anew, and the
agent gets what was said so far as text. What an earlier answer quoted stays in that text.

A right that is lost while the agent works ends the work within about ten seconds, and there is no answer.

**What remains.**

- The login is in the memory of the run itself. With the default tools nothing here reads memory; a fault in
  Claude Code, or in its file tools, could. The check of the answer finds the key as it is, not one that is spelled out,
  reversed or encoded.
- With `Bash` in `tools`, whoever chats can have the login read out. `fleetd -check` and `access check` warn of it. `WebFetch`
  and `WebSearch` let the agent carry what it has read to any address, and a page can tell it what to do.
- A person can talk the agent into showing its brief and everything in its checkouts. Put nothing there that the group
  may not read.
- Chats use the agent's Claude subscription. `open`, `day`, `turns` and `slots` bound it. With `slots` of 2 or more, a login with a turn on an agent does not get its last free slot. A chat is `paused` while the account is held back.
- With `trusted: true` a profile may use an agent that has the operator's code and accounts in its container. All that
  keeps a chat from them is this table.

## The log

Each request made with a group's rights is an event in fleetd's ledger: login, device, API, route, path, status, allowed or
refused. What was said is never in it. A read, a refusal or a request over the rate is noted once a minute for each login. A route
that groups cannot be given is noted as `(closed)`. A request whose caller hung up before the answer, and that ended for that
reason, is noted with status 499 and shown by `fleetctl access log` as `caller left`: nobody received an answer, and it is no
failure of fleetd's. A real failure stays a 500, also when the caller leaves after it; what fleetd cuts short when it stops keeps
its own status.

## Who is set up

`fleetctl people` (`--json`, or `GET /v1/people/setup`) lists everybody who may chat, those with something missing first. It is for
admins, the operator's token, and a group with `people.setup`; anybody else gets a 403.

```
WHO               MISSING        CLIENT      TOKEN   SETUP                  LAST FETCH                        LAST SEEN         CHATS  GROUPS
bela@example.com  visit, client  -           -       -                      never                             never             0      staff
asha@example.com  -              tool/1.4.0  ok      done 2026-12-30 09:20  2026-12-30 09:12 tool/install.sh  2026-12-30 11:40  2      staff
2 people: 1 set up, 1 with something missing (1 never came, 1 without a client version, 0 without a good token)
```

- **Who is listed:** the people of each group that can start a chat or write to one: its `logins`, and of its `domain` and `devices`
  those who have a device on the tailnet that fleetd's machine sees, or who came before. An admin in no such group is not listed.
- **`MISSING`:** `visit`, they never came; `client`, no client said its version; `token`, their Claude token is `needed`, `refused`
  or `ended` ([CLAUDE-TOKENS.md](CLAUDE-TOKENS.md)). A token's value is never shown, and `TOKEN` is `-` when the fleet asks for none.
- A client says what it is with the header `X-Client: name/version`, on any request. It is optional: a client that does not send
  it works as before, and its person is listed with `client` missing. The word is the client's own; no right depends on it.
- fleetd keeps one row per login: the last request it let through, the client, and the last file fetched from a folder of `files:`.
  It writes at most once a minute for each, after the request. What is asked from fleetd's own machine does not count.
  A person is of no `domain` until a visit comes from a device of fleetd's own tailnet, as at the door: a visit from a device
  shared from another tailnet, or a row an older fleetd wrote, lists them only where their `logins` or a device of theirs puts
  them. A write the ledger refuses is tried again a minute later.
- **`SETUP`:** the last card of a client's setup the person reached, why they stopped there, and when ([setup cards](#setup-cards)).
- **Before you go back to a fleetd without this,** take `people.setup` out of every group in `customize.yaml`. The older fleetd does
  not know the right, so the whole file is wrong for it, and with no last good one no group has any right after its start.
  `fleetd -check`, run with the binary that is to be started, tells beforehand.

### Setup cards

A client that walks a person through its setup says where they stand: `POST /v1/setup/card` with `{"card": "github", "reason":
"wrong_account"}`, over the tailnet from a device of theirs. It is the signed-in person's own: the login is the tailnet's, never the
body's. Everybody in a group may send it, and an admin; not a shared device, a tagged one, or a token.

- `card` is one of `tools`, `github`, `claude`, `google`, `memory`, `done`; `reason` is one of `missing`, `too_old`,
  `wrong_account`, `waiting_browser`, `left`, or empty. Anything else, or any other field, is a 400 that does not repeat what was
  sent. No free text, token, account, address or path is ever kept or logged.
- Only the last card of each person is kept, with its time. `fleetctl people` shows it in `SETUP`; `GET /v1/setup/card` lists
  the cards of who is in a group now or an admin, for the same people as may read `GET /v1/people/setup`; the row of who left stays
  but is not shown.
- At most 30 a minute of one person; then a 429 with `Retry-After`.

## Approvals

```yaml
groups:
  release:
    logins: [asha@example.com]
    allow:
      - {api: approvals.view, projects: [shop]}
      - {api: approvals.decide, projects: [shop], kinds: [merge, plan, spec]}
```

An admin device sees and decides all of them but the assistant's own (`assistant`, below): those take a group that names
the kind, on an admin device too. A member of a group with `approvals.decide` counts as the operator for the
approvals the entry covers, and for nothing else.

| Kind | What a yes does |
|---|---|
| `karmax` | The tool call runs once, with these arguments, **in the operator's accounts** (a mail goes out in their name). |
| `merge`, `plan`, `spec` | The gate of a project's merge opens for this one commit; fleetd merges when the review and the checks have passed too. |
| `view` | fleetd runs the command of a view **on its own host, as its own user**: a shell. It must be written out in `kinds`; `"*"` does not cover it. |
| `assistant` | The assistant (the KARMAX daemon) does what it asked for, once, **with the operator's accounts**. It must be written out in `kinds`, to see as to decide: neither `"*"` nor an entry without `kinds` covers it. |

- `projects` goes by the gate's project, or by the project of the task the agent works on. With `projects` set, a call on
  a task of no project is not covered. `agents` goes by who asks; for a project's gate that is its lead, `lead-shop`.
- `approvals.view` shows what an agent wants to send, the text of a mail too. Values that fleetd knows as secrets, or that
  look like one, are shown as `[secret]`, and `masked` says so.
- Nobody decides on their own request: not one they made, nor one of an agent on a task they gave, nor one of an agent
  they wrote to about its task or since it was given (a message, an answer). `why_not` says which. What was asked for with
  the full token is the operator's alone, as fleetd cannot tell whose session it was.
- While leads run as fleetd's user (`leads.user` is not set), a yes to `merge`, `plan`, `spec` and `view` also takes the code that
  fleetd sends to the operator's chat (`needs_code`), from a member as from the operator.
- A decision sends `seen`, the version it was made on. If that is no longer what waits, or somebody was faster, the answer is
  409. The same decision by the same person again changes nothing. A no needs a reason. Who decided, by name and
  login, is kept and told to the agent or the lead; what is decided with the full token is on record as the
  orchestrator's.
- A call that was approved and begun is never made twice. While it runs, or when fleetd stopped before its answer came,
  `note` says so: then nobody knows whether it was done.
- **The assistant's own approvals** are on the list once `karmax.approvals: {}` is in fleet.yaml and both fleetd's env file
  and KARMAX's `.env` have the same `KARMAX_FLEET_APPROVALS_TOKEN` (24 characters or more, not one of the others). That
  token lists and decides these, and opens nothing else. Off by default. Once on, only
  people in a group with both of these see and decide them, without `agents` and `projects`, of which these have none.
  An admin device without it has nothing of them: not on the list, in no count, no push, 403 on a decision. On fleetd's
  own machine the operator's token needs no group; the full token, the assistant's own, sees none:

  ```yaml
  - {api: approvals.view, kinds: [assistant]}
  - {api: approvals.decide, kinds: [assistant]}
  ```

  Give it only to people who may read the operator's own affairs. KARMAX does not say which chat or mail a request comes
  from, nor what the assistant answered; but the title, the reason and the action are the assistant's words, and can
  name people, sums and what a message will say. A yes to what KARMAX does not know to be off the hard floor takes the
  code in the operator's own chat. What was asked for in somebody else's chat, or nobody knows where, only an admin
  device of somebody in such a group decides, or the operator's token; that goes for what the assistant asks for by itself too, unless it is known to have read nobody's chat, mail
  or ticket for it. A request with a masked word or one that looks like another, one about who work belongs to, and a
  how-to get a yes only from the operator, elsewhere. The app's side is in
  [FLEET-CHAT-API.md](FLEET-CHAT-API.md#approvals).
- The board has an `ETag`. A request with `If-None-Match` and `?wait=50s` is held until something changes (304 if nothing does).

## Notifications

Everybody with a tagged device or in a group has an inbox with fleetd, kept for 30 days, and may register phones for it. All of it is by
login and a person's own: nobody reads another's, no admin either, and a token has none.

A right belongs to a device, and so does what is shown: with an admin laptop and a guest phone, the phone neither lists
nor is pushed what only the laptop may read. Rights are asked again each time an inbox is read and as a push goes out:
what one may read no more is gone from both.

| Route | |
|---|---|
| `POST /v1/devices` | `{token, platform, version}`: this phone (its Expo push token) takes my notifications. The app sends it at each start. It belongs to the tailnet device that sent it and is forgotten when that device has had no access for a minute, or somebody else signs in on it. A token that another login or tailnet device had registered is this one's at once |
| `DELETE /v1/devices` | `{token}`: this phone takes no notifications any more, whoever registered it and from whichever tailnet device: only the phone itself knows its token. The answer is the same whether or not fleetd had it |
| `GET /v1/devices`, `DELETE /v1/devices/{id}` | my phones; signing out deletes one. fleetd does not see that a phone was removed from the tailnet: drop it with `DELETE /v1/devices/{id}` from another device of yours |
| `GET /v1/notifications` | my inbox, the newest first, with `unread`; `before` for older ones, `ETag` and `wait=50s` as on the approvals' board |
| `POST /v1/notifications/read` | `{ids}` or `{upto}`; only what this device may read |
| `GET`, `PUT /v1/notifications/settings` | the kinds that stay in the inbox (`off`), and quiet hours (`quiet`, `from`, `to`, `zone`; 22:00 to 07:00 in fleetd's zone unless set); `approvals: true` lets approvals pass them |
| `POST /v1/notifications/send` | `{to` or `group, title, body, link, dedupe}`: admins, the full token, and `notify.send` |

| Kind | Who is told, and when |
|---|---|
| `message` | whom somebody wrote to. One sent with a token is from "The fleet's assistant", never from a person |
| `approval` | who may decide on it (admins and `approvals.decide`; the assistant's only by a group that names the kind): a gate at once, an agent's tool call and what the assistant asks for when it has waited 30 seconds. It counts as read once it is decided. A push names the agent or the project, and for the usual tools what the agent wants to do ("agent-02 wants to send an email"); never the tool, a receiver, what is sent or a command, with `content: full` too |
| `question` | not an agent's: that goes to sessions ([below](#agent-questions)). Admins, in the app alone and without a push, when such questions wait for an orchestrator that is off. A desk session's: who started it, else admins and who may answer it. A message that stands unsent in a session's input box, and words typed there that were put away for a message and lost when the session's Claude Code ended: admins who may write there |
| `answer` | whose chat or session has answered, when they have not looked at it for 30 seconds |
| `change` | whom an extension names ([FLEET-EXTENSIONS.md](FLEET-EXTENSIONS.md)); who wrote a message that waited for a session and did not go in |

<a id="agent-questions"></a>
**What an agent asks or reports makes no notice for any person.** It goes to the session that gave it the task, then to the orchestrator
([AGENT-FLEET.md](AGENT-FLEET.md#agent-questions)). Whoever may see the agent or the task sees the question there, and may answer it there
with `agents.steer`. With `notifications: {agent_questions: people}` in fleet.yaml it is as it was before: who gave the task, admins when that
was the operator, and who may write to the agent about that task are told at once. When a fleet goes back to `session`, the notices of
questions that are still open are closed without a push. A fleet that has no orchestrator says so with
`orchestrator: {none: true}` ([AGENT-FLEET.md](AGENT-FLEET.md#no-orchestrator)): only a question that no session is left for is then a
request to the admins, without a push.

<a id="requests"></a>
**Requests** are items of the same inbox that ask for an answer, or tell something of a project. A project's lead (for its own project), the
full token, an admin and an extension make them; only a person who was asked answers, from their own device, an admin too, and never with
a token. The first valid answer is everybody's: the others see who gave it and where. The kinds are `question`, `approval`, `uat`,
`review` and `blocked`, which wait, and `update`, `deploy` and `live`, which only tell.

What a lead needs of the fleet itself (one more build host, a test sign-in, a broken agent) has the kind `fleet`: `fleetctl request --kind fleet
"<text>"`. It is no item of anybody's inbox but a message to the orchestrator, which answers with a message and asks a person itself when one
is needed. It has a title, a body and a link alone, and is not in the list of requests. In a fleet without an orchestrator it is a
request of the kind `blocked` to the admins, and the answer to `fleetctl request` says so.

| Route | |
|---|---|
| `POST /v1/requests` | `{to, project, kind, title, body, choices: [{id, label, needs_reason, danger, suggested, why}], link, about: {type, ref, version}, key, topic, authority, deadline, urgent, production, holds, except}`. `holds` are the plan tasks of the project that wait for the answer; `production` is for what is `urgent` too: its reminders come at night as well. `to` is a role of the project's contacts, one of them by login, email or name, or `operator` for the operators: all admins, or those whom `requests.operators` names. The same `key` of the same asker is one request. When it says something else while the first waits, or has another `about.version` after it ended, it takes the first one's place under a new id, and people are asked again. What cannot be undone (delete, deploy, send, pay, merge) is asked with the kind `approval`, never as a `question`, which a plain "yes" in a chat answers: a question is a 400 when a choice has `danger: true`, or an id that decides something: `approve`, `reject`, `deny`, `pass`, `fail`, `override`, `sign_off`, `deploy`, `merge`, `delete`, `pay` or `send`, in any case, with `-` or `_`; or a label (the id, when it has none) that says so in any form of the words approve, sign off, pass, override, deploy, release, merge, delete, reject, pay or send ("Deploy now", "Approved"). The title and the body may have these words. The same holds for the kind `blocked`: it asks for help, not for a decision. `suggested: true` marks the choice that who asks would take, at most one, and `why` says why in one line of at most 160 characters: people see it in the app's data and in their chat, and nothing is ever chosen for it |
| `GET /v1/requests` | `{items}`: `state=open` or `closed`, `project`; the 200 newest. A person sees those they were asked, a lead its project's, a token of the operator's side all |
| `GET /v1/requests/{id}` | one; 404 for somebody else's too |
| `POST /v1/requests/{id}/answer` | `{choice, text, surface, version}`: the item. With `words: true` in the item `text` alone is an answer, in the person's own words, beside the choices: so for a `question` and for `blocked`. An `approval`, `uat` or `review` takes one of its choices, and `text` only as the reason (400). 409 with `{error, item}` when somebody was first or `version` is not the item's any more; the same answer again is 200. 403 for who is not asked, and for all with the `authority` `github` or `karmax`: that is decided there. But one with `github` (not an extension's) has the one choice `answered_there`, "Already answered on GitHub": it ends the request, and whoever asked is told to look there |
| `POST /v1/requests/{id}/withdraw` | nobody has to answer any more: whoever may ask |
| `POST /v1/requests/{id}/change` | `{to, title, body, holds}`: what is given is another now, the rest stays. It is a new request in the place of the open one, under a new id, and people are asked anew. A lead changes its own; 409 when it is over |
| `POST /v1/requests/{id}/chat` | KARMAX's, on `karmax.asks.callback_listen`: an answer from one person's own chat, with the token of that message |
| `PUT /v1/projects/{id}/contacts` | `[{role, name, login, github, email, ask_about, order}]`, all of them anew: the full token and admins |

In the inbox such an item has the request's `kind`, and `request`, `version`, `urgent`, `choices`, `words` (own words alone are an answer), `about`, `authority`, `state` (`open`, `answered`, `withdrawn`, `expired`, or `told` for what waits for no answer), `answerable` (whether who reads it may answer it now; always there), `answer` and `next` (who is
asked too, and when). The item of an approval has `about` too: `{type: "approval", ref: <its number>}`. Each kind can be switched off by its name; only
what is `urgent` passes a person's quiet hours, and an `approval` for whoever lets approvals through. A push for several names the `blocked` one.
Who is no contact any more reads and answers nothing of the project's.

fleetd asks the first contact of the role; after `next_after` the next one: of the same role, its `_backup`, then whoever is asked about the
topic or the kind; after `operators_after` every operator. A lead's request without a `topic` is about the project's repo:
its topic is `code:<repo>`, so whoever has it in `ask_about` comes first among the role, and the lead's answer says so. An
explicit `topic` always wins; a project without a repo asks as before. Somebody who has no way into the
fleet, nor a chat, is passed over at once, and whoever asked is told; so they are when there is no operator to ask. Whoever is in `except` (logins or emails) is never asked, at no step: who may not decide
it, as the author of a change its approval. With nobody else to ask, the request is refused. A deadline before anybody is
asked is refused. At night the clock stands still, and no request goes to a chat, but for `urgent` ones: keep `urgent` for
problems in production. `blocked` waits for the morning like the rest, and is then the first to go out.
Updates are in the inbox at once, and go to phones and chats once a day, all in one.

**Reminders.** When everybody was asked who can be and nobody answered, all of them are asked again by the same ways, every `remind`
(3 hours; what is `urgent` every hour), and only outside the quiet hours, but for `production`. So it is with what holds work: `question`,
`blocked`, `approval` and `uat`, and a `review` that names what it `holds`. A person gets one message for all of theirs that are due (what is due
within half of its pause goes along): what waits, since when, and what stands still by it. A request is brought to mind 4 times in a day at most, and once it was, only each
morning. An agent's question that no session is left for only stands in the list: nobody is reminded of it, and no reminder counts it. A request that is older than the reminders themselves (fleetd was updated) is brought to mind the next morning first, and people hear of these one after the other, within two hours. Nor is anybody reminded of a request whose project is not active; a project that is closed withdraws its open requests, but an extension's. An answer anywhere, a withdrawal or the deadline ends it for everybody; what a reminder in the inbox has of it goes too. An inbox has one
reminder at a time. What is decided on GitHub is answered there: whoever did so says it with one choice, in the reminder or in the app.

```yaml
requests:                   # all optional
  next_after: 1h
  operators_after: 4h
  quiet_from: "21:00"
  quiet_to: "08:00"
  zone: Asia/Kolkata        # fleetd's own unless set
  digest_at: "09:00"
  remind: 3h                # between the reminders of what holds work and nobody answered; 1h to 168h
  expire: 336h              # of a request that names no deadline; at most 696h
  chat: true                # to people's own chats too, through KARMAX (needs karmax.asks); off unless set
  chat_to: [ada@example.com]  # logins of the only people whose chats get requests; everybody unless set
  operators: [ada@example.com, bob@example.com]  # the admins whom requests to the operators go to; every admin unless set
  chat_group: later         # what is asked of all operators, in their chats: later (default) | never | now
projects:
  require_contacts: true    # no project without a contact with the role owner; off unless set
```

With `requests.operators` only the admins it names (by login or email) are asked, told and reminded of what goes to the operators, and only they
answer it: another admin gets a 403 that says so. Nothing else of an admin's rights changes, and a project's contact is asked as before. Whoever was
asked as an operator and is not named any more is taken off the open requests, and their unread items of these go; nobody tells them. An
answer they gave stands. Somebody named who is no admin is not asked: `fleetd -check` and fleetd's log at the start say so. When none of them is one,
`fleetd -check` fails; fleetd starts, logs an error, refuses requests to the operators, and tells whoever asked one that nobody can answer any more. A change of the list needs a restart.
The list is for requests alone: approvals, and agents' questions with `notifications.agent_questions: people`, still go to everybody who may decide or answer them.

To a chat comes only what waits for that very person: a question, a blocker, an approval, a test or a review asked of them. What is asked of all
operators is in their inboxes at once, but in a chat, with `chat_group: later`, only when nobody answered for `next_after`, or at once when it is
`urgent`; then one operator gets it after the other, each after another `next_after` (15 minutes when urgent), until somebody answers. With one
operator only, it is asked of them. `update`, `deploy` and `live` stay in the inbox, unless they are urgent or the person has no way into the fleet: their
updates come once a day. What is decided elsewhere (`authority: github`) comes as its title and link, and is marked done in the chat when it is
settled. A question for one's own words is answered by its code, by quoting it or in its thread; any other message in that chat goes to the
assistant as always. fleetd reads `fleet.yaml` when it starts: a longer `chat_to` needs a restart. `chat_to` and `chat_group`
hold for project approvals too (AGENT-FLEET.md, Project approvals).

Phones are reached only when `fleet.yaml` says so:

```yaml
notifications:
  expo: true                    # through Expo's push service, and from there Apple's
  expo_token_env: EXPO_TOKEN    # the env var with the Expo account's access token; leave out for none
  content: title                # title (default) | full | none
  agent_questions: session      # session (default) | people: who is told of what agents ask
```

- Expo and Apple can read what a push carries. With `title` that is the title and, for a message, who sent it; with `none` only that there is news. The
  body stays with fleetd, where the app gets it. In no setting does a push have a value that fleetd knows as a secret, or code (what stands
  between backticks). fleetd cannot tell what else is private: the title is for others' servers.
- What comes within 5 seconds is one push ("3 approvals wait"). A person gets at most 12 pushes an hour of approvals and
  questions, and 12 of the rest: messages cannot hold up an approval. What comes on top comes in one when there is room.
- The settings, quiet hours and rights that count are those at the moment a push goes out.
- A phone is forgotten when Expo says that it is not registered any more, and after 60 days without the app. Who lost their rights gets nothing.
- `to` is a login, an email or a name, whole or in part. If it fits several people nothing is sent, and the answer (`outcome: several`) says who they are. A name
  is known from the first time a person used the fleet. `outcome: sent` says for each receiver how many phones the push service took it for, or why none.
- KARMAX has the tool `app.notify` on this route when its environment has `FLEET_URL` and `FLEET_TOKEN`; only turns that answer the operator may use it. No notification wakes the assistant or an agent.

## Files

`GET /tool` answers with the folder's `install.sh`, each `__BASE__` in it replaced by the address fleetd was asked at
(`http://fleet.example.com:7878`), and `GET /tool/<file>` with that file; ranges and `HEAD` work.

```sh
curl -fsSL http://fleet.example.com:7878/tool | sh
```

Nothing lists the folder. Links, files with a leading dot and anything that is not a plain file do not exist for it. No type a browser would run
is served as such: HTML comes as bytes to keep. Admin devices may download from every folder.
A login has at most 10 downloads open at once; the next is a 429.
