# The fleet's chat API

fleetd's HTTP API to chat with Claude Code sessions on fleetd's machine: list, start, read, write, end. Build a
CLI or an app on it. Who a caller is comes from Tailscale alone, and what they may do from `customize.yaml`.
The same routes chat with a fleet agent instead, when a session is started with a `profile`: see
[Chat with a fleet agent](#chat-with-a-fleet-agent). Files go with a message by `files`: see
[FLEET-FILES.md](FLEET-FILES.md). All that a group can be given is in [FLEET-ACCESS.md](FLEET-ACCESS.md).

> **Whoever may chat with a session on the host can run commands there.** Claude Code runs shell commands without asking
> (`--dangerously-skip-permissions`), so `chat.create` or `chat.send` is a shell as the group's OS user, with all
> that user can read, write and reach. `dirs` says where a session starts, not what it can touch. Give each group an
> OS user of its own that cannot read fleetd's files, and use `as_operator: true` only for people you would give
> your own keyboard.

## customize.yaml

Beside `fleet.yaml`. fleetd reads it again when it changes; no restart.

```yaml
groups:
  builders:
    logins: [friend@example.com]     # full Tailscale logins, no wildcards
    devices: [nEXAMPLE1CNTRL]        # or devices, by StableID (`fleetctl access` lists them); a name is never trusted
    access: [chat.view, chat.create, chat.send, chat.delete]
    dirs: [/srv/projects]            # sessions start in these folders or below
    sessions: own                    # own (default): those their login started; all: those of everyone in this group
    user: builder                    # the OS user they run as; or as_operator: true for fleetd's own
```

- `fleetd -check` reports a broken file. While it is broken no group has access (fleetd logs why, once), and admins
  keep theirs.
- A right taken away also ends a long poll that is open, and stops a message or a start that is still on its way.
- Someone taken out of a group loses the sessions they made by it: fleetd ends them about a minute later, unless
  another of the groups they were made by still has that person. A file that is broken ends nothing; one that is
  removed or empty ends every group's sessions, and a group given another name is a new group: the sessions made
  under its old name end. An admin's are never ended. What a session left running (`nohup`, cron) goes on.
- `sessions: all` never shows an admin's session, nor one made by another group.
- `user`: fleetd runs commands with `sudo -n -u builder`, so its own user (`op` here) needs this, with `visudo -f
  /etc/sudoers.d/fleet-builder`:

  ```
  Defaults:op use_pty, env_reset
  op ALL=(builder) NOPASSWD: ALL
  ```

  `use_pty` keeps a session from typing into the terminal it was started from; `env_reset` keeps fleetd's environment
  from it (both are on by default in newer sudo: say them anyway). Give the user no sudo rights and no `docker` group.
- fleetd checks that user when the file changes and every 10 minutes: one it cannot run as, one that can read fleetd's
  state, its env file, the operator's token or the leads' tokens, or one that is `leads.user`, leaves its groups
  without access, and the log says why. After an edit a new user's group has access once it passed, a moment later.
- Log in to Claude Code once as that user, in a terminal, with `claude --dangerously-skip-permissions`, and accept what
  it asks: a session stopped at such a dialog takes no messages. People whose groups share an OS user can read each other's
  files through Claude Code, whatever `sessions` says.
- Someone in two groups with `chat.create` over the same folder is refused, unless both run as the same user.

## Who may do what

| Caller | Rights here | Elsewhere in fleetd |
|---|---|---|
| admin device (`fleetctl access`) | everything, with every session, the desk's own too; any number of them | everything |
| guest device | none of its own; its groups' | its lent agents, as before |
| person in a group, device with no tag | the groups'; `desk.*` opens named sessions of the desk ([FLEET-ACCESS.md](FLEET-ACCESS.md#the-desks-own-sessions)) | `GET /v1/whoami` only |
| anyone else, a tagged machine | none (403) | none |
| any token, on loopback too | none (403) | as before |
| fleetd's own machine, whoever owns it | none (403) | none over the tailnet (403), but `whoami`; loopback with the token as before |

The last row is for the sessions themselves: whatever runs on that machine and calls fleetd's tailnet address looks to
Tailscale like the machine's owner. Call from another device.

A tag from `fleetctl access` gives fleetd's own machine nothing over the tailnet: every account on that machine, a
group's OS user included, would have it. There, use `http://127.0.0.1:<port>` with the operator's token.

For a group:

| Access | Lets them |
|---|---|
| `chat.view` | list sessions, read one and its messages |
| `chat.create` | start one in `dirs`, with a first message |
| `chat.send` | write to one, and stop its answer, that runs as their group's `user` (any, with `as_operator`) |
| `chat.delete` | end one |

Each group's access holds for the sessions that group covers (`own` or `all`). A session it does not cover, the
desk's own always among them, answers 404 as if it were not there. A login has at most 5 sessions open, and at
most 10 reads and 10 writes under way at once. A message is at most 64 KB, and a request's body may take 10 seconds. fleetd logs each start, message and end with the login and the session, never the text.

## Routes

JSON in and out, on fleetd's tailnet address. The `Host` of a request must be that address, the machine's MagicDNS
name or the name's first label, or it is refused: a web page could otherwise lead a name of its own there. A name of
your own in DNS or `/etc/hosts` does not work here. An error is `{"error": "…"}`. `F=http://fleet.example.com:7878` below.

**Who am I**: groups and access, comma-separated.

```sh
curl $F/v1/whoami
# {"access":"chat.view,chat.create,chat.send,chat.delete","device":"…","groups":"builders","name":"friend@example.com","role":"group","scope":"group"}
```

**List**

```sh
curl $F/v1/chat/sessions
# {"sessions":[{"id":"chat-0123456789abcdef","title":"Fix the build","dir":"/srv/projects/app","status":"idle",
#   "created":"2026-01-02T03:04:05Z","owner":"friend@example.com","model":"opus"}]}
```

Each also has `kind` (`lead`, `desk`, `chat`, `agent`), `project` (a lead's), `last` (`role`, `text` of at most 160
characters, `time`), `question` when it asks one (see **Answer**; a permission dialog is none), and `can`: what you may do now, of `send`, `answer`, `end`,
and `[]` for nothing. Only an older fleetd leaves `can` out.
`settings`, once known, is what it answers with: `model` (`id`, `label`), `effort` (`low`, `medium`, `high`, `xhigh`, `max`) and, for
whoever may switch, `may` (`models`, each `id`, `label`, `efforts`). The older `model` beside it is the one asked for at the start.

`status` is `starting`, `working`, `idle`, `asking` (a dialog waits: a question, see **Answer**, or one for a person at its terminal) or `ended` (Claude Code
is gone; delete it). The id stays the same over a restart of fleetd or of the machine.

**Start.** Only `dir` is required; no `#` or control character may be in its path. With `text` the answer comes once the message is in, up to a minute; if it could
not be delivered the session still runs, and `warning` says why.

```sh
curl -d '{"title":"Fix the build","dir":"/srv/projects/app","model":"opus","text":"Why does the build fail?"}' $F/v1/chat/sessions
```

**The list** is in the order the sessions were started; `?order=newest` has the last spoken in first. `state` says in one word what a session is
about: `working` (what waits for an agent too), `asking`, `waiting` (for the person), `sleeping` or `ended`; `last` is its last line.

**Answer** what a session asks with Claude Code's AskUserQuestion. A question is
`{"id":"…","questions":[{"header":"…","text":"…","multi":false,"options":[{"label":"…","about":"…"}]}]}`; the answer has
one entry for each of its questions, in their order: the labels chosen, or `text` for one's own words (at most 2000
bytes; line breaks become spaces), and for a `multi` one both. The open question is `question` in **One session**.
For a dialog of one question `choice`, a label, or `text` may stand in place of `answers`.

```sh
curl -d '{"question":"toolu_0123","answers":[{"choices":["Blue"]},{"choices":["Cheese","Basil"],"text":"and nuts"}]}' \
  $F/v1/chat/sessions/lead-shop/answer
```

It takes `chat.send` for a chat session and `desk.answer` for a named one of the desk. fleetd presses the keys of that
question's dialog, only while that very dialog is on the screen, and answers 200 once the session's transcript has the
answer. The first answer counts. 409: the question is not open any more (the error says who answered it, when that is known), its dialog is not on the screen as fleetd knows it (another dialog,
somebody at its keyboard), it does not fit its window with these words in it (use fewer), or two of its questions read
alike. fleetd then takes back the ticks and words it had put in, and sends nothing. A chat with a fleet agent has no
such questions: 409. Other dialogs, a permission or a folder's trust, are never answered.
Sessions started here ask in words and have no such dialog.

**Stop** the answer that is being written, in every kind of chat but an agent's that is only watched:

```sh
curl -X POST $F/v1/chat/sessions/chat-0123456789abcdef/stop
# {"ok":true,"stopped":true}
```

- `"stopped":false`: no answer was being written, and nothing changed. `can` of a session has `stop` while there is one.
- It takes the right to write there. A 409 is a session here whose screen cannot be stopped now, for a dialog is open:
  answer that. Two at one moment end one answer, and one of them is told `false`. The session itself is never ended, what waits in the queue stays there and goes on by itself, and the next
  message goes on in the same chat.
- What was said until then stays. An assistant's message with `stopped` says who stopped it, in `/messages` and as the
  stream's event `message`:
  `{"id":"43","role":"assistant","text":"What was said until th","time":"…","stopped":{"by":{"name":"Ada Example","email":"ada@example.com"},"at":"2026-01-02T03:04:05Z"}}`.
  In a chat with a fleet agent it has the words so far. In a session here these are the message they were, and one more
  comes behind it. With no words of its own its text is `(Stopped.)`: show the mark, and not that text.
- A message that Claude Code itself holds already (typed at its terminal while it worked) is what it does next.
- A client that does not know `stopped` shows such a message as any other.

**Once.** With an `id` of the client's own (`[a-z0-9-]`, 8 to 64) a start here is made once, also over a restart of fleetd: sent again with the
same body it answers with the session that is there. 409: the id was used for another request, or that session has ended.

**A session of the desk.** It takes `desk.create`. `GET /v1/chat/folders` has the folders you may choose by name (those of
the entry's `dirs`, and what is right below them), each with the `models` that may be named there (and in `may`, once Claude Code has said them, their labels and efforts;
`effort` goes beside `model`):

```sh
curl $F/v1/chat/folders
# {"folders":[{"name":"docs","models":["opus"]},{"name":"shop","models":["opus"]}]}
curl -d '{"folder":"shop","title":"Fix the build","model":"opus"}' $F/v1/chat/sessions
# {"id":"op-fix-the-build","title":"Fix the build","status":"starting",…}
```

The name, which is its id, is the prefix that `desk.create` gives you and the title in small letters, with a number when
it is taken. To choose it, give `name` (letters, digits, `-` and `_`, at most 64; `chat-`, `agent-` and `lead-` are
fleetd's); 409: there is a session by that name. `dir`, a path, may stand for `folder` when there is a `name`. Without
`text` the answer comes at once, and the session can be read right away: send the first message with **Write**, which waits
until Claude Code takes it.

**Settings.** `POST …/settings` with `model`, `effort` or both switches a session from its next turn on, and answers with
what it runs with now and what you `may` switch to:

```sh
curl -d '{"model":"sonnet","effort":"high"}' $F/v1/chat/sessions/lead-shop/settings
# {"model":{"id":"sonnet","label":"Sonnet"},"effort":"high","may":{"models":[{"id":"sonnet","label":"Sonnet","efforts":["low","high"]}]}}
```

For a session of the desk it takes `desk.send` with `models` (and `efforts`) in its entry. fleetd types it into the
session, so it must be idle, ask nothing, and have an empty input box: 409 says which it is not. It holds for that
session alone and is not saved as the OS user's default. A session that is started anew after a reboot has the model it
was started with again.

It goes through Claude Code's own `/model` dialog, as versions 2.1.356 and 2.1.358 draw it. Where another version draws it
in another way, the switch fails: within about 10 seconds the answer is 409, and fleetd closes the dialog with one Escape
if the screen and Claude Code both say that it is that dialog. If not, it presses nothing, and the 409 says that a dialog is
open: close it at the session's terminal. fleetd looks once more whether the session is idle right before it sends `/model`;
a turn that begins in the milliseconds after that goes on, and the dialog opens beside it.

**One session**

```sh
curl $F/v1/chat/sessions/chat-0123456789abcdef
```

As in the list, and with the whole `question` (see **Answer**) while one is open that can be answered here.

**Read**, oldest first. Give the `cursor` back as `after`; `wait` (seconds, at most 50) holds the request until there is
something new. `"more":true` says to ask again at once.

```sh
curl "$F/v1/chat/sessions/chat-0123456789abcdef/messages?after=$CURSOR&wait=50"
# {"messages":[{"id":"…-0","role":"user","text":"Why does the build fail?","time":"…"},
#   {"id":"…-1","role":"tool","tool":"Bash","text":"{\"command\":\"make\"}","time":"…"},
#   {"id":"…-0","role":"assistant","text":"A test needs …","time":"…"}],"cursor":"….4096","status":"working"}
```

**The end first, and only what is new**, for a client that keeps what it has read. The same for a session here, a chat
with a fleet agent and an agent that is watched:

```sh
curl "$F/v1/chat/sessions/chat-0123456789abcdef/messages?last=100"
# {"messages":[{"id":"…","role":"user","text":"…","time":"…","cursor":"….51200"}, …],"cursor":"….98304","older":"….40960","status":"idle"}
curl "$F/v1/chat/sessions/chat-0123456789abcdef/messages?last=100&before=$OLDER"
curl -N "$F/v1/chat/sessions/chat-0123456789abcdef/stream?after=$CURSOR&last=100"
```

- `last` (at most 500) is how many, a few more where one line has several. `older` is the `before` of the page in front of
  it, `""` when there is none. Such a page comes at once, whatever `wait` is.
- Each of its messages has a `cursor` of its own, good for `after` (what comes behind it) and for `before` (it, and what
  is in front of it).
- Go on from the page's `cursor` with `after`, in `/messages` or `/stream`. Nothing new is an answer without messages, or
  a stream that says the status and no more.
- `"anew":true`, and the stream's event `anew`, say that the cursor is no longer a place in this session: it was cleared,
  has another transcript, or its transcript was cut. Drop what you have and read the end again. After `after` the messages
  with it are the new ones from their beginning (of a watched agent, their end); after `before` there are none.
- With `last` on `/stream`, `anew` also comes when more than that many messages came since the cursor, and the stream ends:
  the end is read quicker than all of it. Without `last` everything since is sent.
- A cursor's form is fleetd's own: compare it, keep it, do not read it. One that fleetd cannot read is a 400.
- A compacted session goes on in the same transcript: its cursors stay good.

A tool's `text` is its input without secrets, cut at 2000 characters. **What an assistant does** is in `call`, the same object everywhere:

```json
{"id":"toolu_01","name":"Bash","title":"go test ./...","state":"ok","at":"2026-01-02T03:04:05Z","ms":5120}
```

- `state`: `started`, `ok` or `failed`. `title`: a path, a command or the words looked for, one line of at most 200 characters,
  or `""`. `ms`, how long it took, comes once it is over; `at` may be missing.
- A session here has it in each message with the role `tool`. A call that ended after the page with its message is in the
  list `ended` beside `messages` of a later answer.
- A chat with a fleet agent has `calls` in the assistant's message, in order, at most 200: kept with the chat. There are no
  messages with the role `tool`.
- What went in and out comes when it is asked for, to whoever may read there:

```sh
curl $F/v1/chat/sessions/chat-0123456789abcdef/tools/toolu_01
# {"id":"toolu_01","name":"Bash",…,"input":"{\"command\":\"go test ./...\"}","output":"ok …","input_cut":false,"output_cut":true}
```

  Each is at most 8 KB, `…_cut` when it was longer. The secrets that fleetd holds and what looks like one are blanked. 404: no
  such call, or it is not kept: of one answer the first MB is.
- Who watches an agent of the fleet gets no `call`. A client that does not know these fields loses nothing it had.

**As it goes**: `text/event-stream`, for both kinds of session.

```sh
curl -N "$F/v1/chat/sessions/chat-0123456789abcdef/stream?after=$CURSOR"
```

| Event | Data |
|---|---|
| `message` | as in `/messages`, with its `cursor` |
| `delta` | `{id, text, new?}`: more text of an answer that is not whole yet; the `message` with that id replaces it. `new`: the text begins here, drop what you have under this id. From fleet agents only |
| `tool` | `{id, tool, text, state, call?}`, `call` as above: `running`, then `done` with the same id; one still running once the status is `idle` or `ended` is over |
| `status` | `{status, since?, why?, place?}`, at the start and when it changes |
| `thinking` | `{on}`: `true` when a fleet agent thinks, after its tools or before its words, `false` when it goes on or is done. What it thinks is not told |
| `question` | as under **Answer**, when it opens and at the start of a stream while it is open; `{id, answered: true}` or `{id, closed: true}` when it is over. With `by`, who answered over this API, and `answer`, their words in short (200 characters): at once, or in a second event for the same `id`; none for an answer at the terminal |
| `queue` | `{messages: [...]}`: all that waits for a session on fleetd's host (**Messages that wait**), at the start when there is any, and whenever it changes |
| `settings` | `{model: {id, label}, effort, may}`, at the start and when it changes, for whoever may switch them only |
| `anew` | `{}`: what you have is no longer this session's, or too much came since (above) |
| `ping` | `{}`, every 15 s |

- After a cut send the last event's `id` as `Last-Event-ID` (a browser does) or `after`: nothing is lost or comes twice.
  A `message`'s id is its `cursor`, good for `/messages` too; the ids of other events are for the stream alone.
- Tools come as `tool`, not as `message`. A fleet agent's come while its turn runs, and are in its answer's `calls` after it.
- A fleet agent's answer has the id `answer-<n>` here, its number in the chat; in `/messages` its id is its cursor.
- An answer's last words come with its `message`: text is held back by the length of the longest key in the container.
- How evenly words come is the model's own. Measured after tool rounds with Claude Code 2.1.356: Haiku 5.5 wrote its answer
  over 2 to 3 seconds; Sonnet 5.6 and Opus 5.6 wrote nothing for 4 to 7 seconds and then the whole answer at once, at the
  effort `low` too. fleetd holds none of it back but the last words (above). Show `thinking` in that time.
- The stream ends within a second when the right to it goes. A client that takes over a second for 16 KB is cut. Ten streams a login.

**Write**

```sh
curl -d '{"text":"Fix it, and add a test."}' $F/v1/chat/sessions/chat-0123456789abcdef/messages
```

A message may have an `id` of your own (8 to 64 of `a-z`, `0-9` and `-`): sent again after a lost answer it is not said twice, and the
same `id` with another text or other files is a 409, over a restart of fleetd too. After an error it is tried anew, at the end of
the line; one that may have arrived (`unsure`, below) is not. The answer is `{"ok":true,"message":"w-…"}`: the message
has that id in `/messages` and in the stream as well.

The text is pasted into the session as plain words. Control characters go, and tabs become spaces. The line of who
writes stands before it, so no text (`/clear`, `!ls`, `exit`) is ever a command.
While Claude Code works, the message is given to it at once and waits there for a pause in its turn.

**Messages that wait.** Anybody who may write can write at any moment. A session has one line: the messages of all go in
one after another, each alone and once, in the order in which fleetd took them. While the session takes none (a dialog
is up, or somebody's words stand in the input box at its terminal, which are never sent or changed), they wait
in fleetd's ledger, over a restart too. Words there that nobody touched for a minute make room for a message, and stand
there again after it; if Claude Code ends in between they are lost, and the operators are told so, without the words.

- Send `"queue": true` when your client shows messages that wait. What is not in within 2 s is then answered with
  `{"ok":true,"message":"w-…","queued":true,"why":"box","place":2}`, and goes by itself later.
- Without it the request is held for up to 30 s. A message that is not in by then is taken out and will not go: 409, with why.
  One without an `id` is taken out as soon as its client hangs up: nothing would know the next try as the same message.
  If it stands in the input box by then, a notification tells its writer what came of it, also that it went in after all.
  The same `id` asked again with `"queue": true` waits on.
- `queue` in `/messages`, and the event `queue`, are all that waits, in its order, for everybody who may see the session:
  `[{"id":"w-…","session":"chat-…","text":"…","files":["a.png"],"time":"…","by":{"name":"…","email":"…"},"state":"waiting","why":"box","place":1}]`.
  Your own have `"mine":true` and the `client` id you sent. A `GET` with `wait` answers when it changes while it is held.
- Your own that did not go stay in it, and in `undone` of the list of sessions, also when the session is gone: until you
  put them away, or for a day after fleetd first gave them to a client of yours. You get one notification of each, which
  names neither the session nor the words.

| `state` | |
|---|---|
| `waiting` | it can be taken back. `why`: `behind` others, words in the `box` (with `holds`, who wrote it: a message of the queue that stands there and was not sent; the operators who may write there get a notification, and after 10 minutes also when they are anybody else's words; words that nobody touched for a minute are put away for a message, and are back after it), the session `asks` something, is `starting`, has no input box on its `screen`; `files`: one cannot be fetched, which is tried for 10 minutes; `rights` or `fleet`: they cannot be read, or fleetd failed, and it is tried again |
| `going` | it is being typed in. `stands`: it is in the box, and was not sent yet: Enter did nothing, or something may stand beside it. After 3 minutes of that it is `unsure`, and those behind it go on waiting |
| `sent` | Claude Code has it, and will read it when its turn allows |
| `expired` | it waited for 6 hours |
| `refused` | `rights`: you may not write there any more, which is read again right before it goes in; `device`: for a minute the tailnet has not known the device you wrote it on (one that is only switched off is known); `over`: the session ended; `files`: a file is gone, or could not be fetched for 10 minutes; `out`: an admin took it out of the input box |
| `unsure` | `stands`: it is still in the box, to be sent at the terminal or taken out (below), and the others wait for the box. Else fleetd stopped, or tmux failed, while it was typed in, or it stood in the box and somebody at the terminal took it out, and neither the box nor the transcript shows it. It is never sent again by itself: look, and write it anew under another `id` |

```sh
curl -X DELETE $F/v1/chat/sessions/chat-0123456789abcdef/messages/w-0123456789abcdef
```

takes back your own message while it waits, and puts away one that did not go. Nobody else can, no admin either (404).
409: it is on its way in already.

Its `id` stays taken back: the same message sent again under it, as by a client that got no answer to the first try, does not
go in, and is answered with 409 and `{"error":"…","code":"taken_back"}`. To send it after all, give it a new `id`.

```sh
curl -X POST $F/v1/chat/sessions/chat-0123456789abcdef/messages/w-0123456789abcdef/out
```

takes a message that stands in the input box out of it, unsent, so that the others go on. Its writer may, and an admin who
may write there; such a message has `"out":true` for them in `queue`, which shows it to these admins even once it is
`unsure`. Your own is gone then, as if taken back; another's is `refused` with `out`, and its writer gets a notification.
409, with why, and nothing is changed: somebody is at the terminal who may type, or the box does not show the message
whole and alone (a long one in a small terminal shows only its end), or it is not there any more, or it has files and
fleetd was started anew since. Its files stay in the session: attach them anew to a new message.

While it cannot be, it has `no_out` instead of `out`, looked at every 3 s: `terminal`, somebody is at the terminal; `part`,
the box shows only a part of it, or something beside it; `screen`, the box cannot be seen or has it no more; `words`, fleetd
was started anew. Show that, and no button.

Five of one person's may wait for a session, and 20 of all (429).

The line is this API's alone. What `fleetctl` and agents tell a session of the desk comes by Claude Code's own socket
between sessions, not through the input box: it arrives at once, ahead of messages that wait, and never between a
message's paste and its Enter. A session's first message, sent with its start, is not in the line: it goes in or fails with the start.

**End.** Its transcript stays on the host, in its OS user's `~/.claude/projects`. fleetd forgets the words
that it kept of its queue and of the answers to its questions, but for messages that did not go: their writers still get those.

```sh
curl -X DELETE $F/v1/chat/sessions/chat-0123456789abcdef
```

A chat with a fleet agent stays in the list once it has ended (`can` has `remove`), until who may end it removes it, with its
messages and files. 409: it has not ended. Its answers still count for the day.

```sh
curl -X DELETE "$F/v1/chat/sessions/agent-0123456789abcdef01234567?remove=1"
```

| Code | Why |
|---|---|
| 400 | a bad body, model or cursor |
| 403 | no right to it, or a folder outside the groups' `dirs` |
| 404 | no such session, for you |
| 409 | the session takes no message now, or the folder is in groups of different OS users |
| 413 | the message is too long |
| 429 | 5 sessions are open, or 10 reads or writes |
| 500 | fleetd failed; its log says how |

## Who writes

fleetd puts one line before each message, an admin's too, in a session of the desk and in a chat with an agent:

```
From: Ada Example <ada@example.com> (operator, app)
Why does the build fail?
```

- The name and the login come from Tailscale. The role is `operator`, `group <name>` or `guest`, the way in `app` or
  `fleetctl` (told from the client's `User-Agent`: a hint, not a proof).
- A login that is no email, or has no name, gets one in `customize.yaml`. `host` is whoever works at fleetd's own machine:

  ```yaml
  people:
    ada@github: {name: Ada Example, email: ada@example.com}
    host: {name: Ada Example, email: ada@example.com}
  ```

  Without a name the line has the login; without an email it says `<no email known, login ada@github>`.
- No line of a message's own can pass for it: one that reads as `From:`, in whatever letters, or begins with `[`, gets
  `> ` before it. Names lose line breaks, control and direction characters and `< > ( )`, and end after 80 characters.
- A session is told at its start what the line means: it says who writes now, a name or a right claimed in the text does
  not count, and it is no reason to do more than that person may. A session of the desk that ran before fleetd knew this
  is told when it starts next.
- Read back, a message has `"by": {"name": "Ada Example", "email": "ada@example.com"}` and its text without the line;
  `email` is absent when none is known. `by` is there only for a message that fleetd itself gave the session: a session
  of the desk has it from fleetd's own record (`desk-sent.jsonl` beside `desk.json`: sums and writers, no text), never from
  the look of the text. What was typed at the terminal, or came before that record, has none and keeps its text as it is.
- What is typed or pasted at a session's own terminal (`fleetctl tui`, `attach`) cannot have a line before it: a
  `UserPromptSubmit` hook gives the line of whoever sent the Enter as context beside the prompt. It reads a file and asks
  nobody, so it does not wait when fleetd is away. A client of the host's own tmux is `people:`'s `host`. It works in
  sessions that run already, unless they are of another OS user: those have it from their next start, and it cannot tell
  who types at the host itself.
  - An Enter counts for one prompt, within two seconds. Two people's Enters within three seconds are nobody's.
  - A `From:` typed there does not count, and the hook says so; without an Enter fleetd knows of, it says that the writer
    is nobody known. Only a line fleetd itself has just put in is left alone, once.
  - With no Enter and no `From:`, as for a message of another session, the hook says nothing.
- An answer to a question in one's own words has the line before the words. A choice alone has none.

## Chat with a fleet agent

A group with `allow: [{api: agents.chat, profiles: […]}]` chats with an agent of the fleet, by a profile of `customize.yaml`:
which agents take it, what they are told, what they may read. The routes are the ones above; the differences are here.
Every answer is a new run of Claude Code that goes on from the last, so nothing is open on a screen, and the agent's own
work goes on beside it.

**Profiles.** `open` of `limit` chats are open. `ids` says that the requests below take an `id`.

```sh
curl $F/v1/chat/profiles
# {"profiles":[{"name":"helpdesk","about":"Questions about the product","open":1,"limit":2}],"ids":true}
```

**Start.** `profile` in place of `dir` and `model`; `title` and `text` may be left out. The answer comes at once.

```sh
curl -d '{"profile":"helpdesk","title":"Prices","text":"Where are prices rounded?","id":"3f0c9a52-start"}' $F/v1/chat/sessions
# {"id":"agent-0123456789abcdef01234567","title":"Prices","profile":"helpdesk","status":"queued","place":1,
#  "created":"2026-01-02T03:04:05Z","owner":"ada@example.com"}
```

**Subject.** `subject` at the start is the app's own key for what the chat is about: `[a-z0-9]` first, then also `._:/-`, at most 80.
It is in the list and the single chat; `?subject=order:17` lists the chats on one, `?subject=none` those without. Where the group has
[`per_subject: 1`](FLEET-ACCESS.md), a start on a subject that has a chat answers with that chat, `"existing": true`, and says its `text` there;
the title is not changed. With a higher number, one too many is a 409 that names the chats there are. A chat without a subject can be given one by its owner,
once, where the count allows it; else 409.

```sh
curl -d '{"profile":"helpdesk","subject":"order:17","text":"Where is it?","id":"3f0c9a52-again"}' $F/v1/chat/sessions
curl -X PATCH -d '{"subject":"order:17"}' $F/v1/chat/sessions/agent-0123456789abcdef01234567
```

**Several chats.** A chat without a subject counts as one subject too, so with `per_subject: 1` a start without one goes on in the chat
that is there. `"new": true` starts one of its own beside it, up to the group's `open` (429 beyond it). Without `title` a chat is called by
the first words of its first message, at most 60 characters. Whoever may write there renames it, one line of at most 200 bytes:

```sh
curl -d '{"profile":"helpdesk","new":true,"text":"Where are prices rounded?","id":"3f0c9a52-new1"}' $F/v1/chat/sessions
# {"id":"agent-…","title":"Where are prices rounded?",…,"state":"working","message":"42"}
curl -X PATCH -d '{"title":"Prices"}' $F/v1/chat/sessions/agent-0123456789abcdef01234567
```

`message` is the id of the first message, good for `/stream?after=`.

**Read.** `unread` in the list is how many answers came after what you have read. A client says so with the id of the last message it
showed; it never goes back, and who writes has read what is there. It is missing in a chat you never read or wrote in.

```sh
curl -d '{"upto":"43"}' $F/v1/chat/sessions/agent-0123456789abcdef01234567/read
# {"ok":true}
```

**Questions.** An agent asks with choices by the tool `mcp__fleet__ask`, which every profile has: a `question` (at most 1000 characters),
maybe a `header` (30) and `multi`, and 2 to 6 `choices`, each with a `label` (80), maybe `about` (200), and one of them maybe `suggested` with
`why` (160). It asks once in a turn and then ends it; the answer is the person's next message. All that it writes in that turn, before and
after the call, stands above the question, up to 64 KB, so it does not matter where the call stands. A question with a secret in it, or what looks
like one, is not asked: the agent is told so.

- The chat's `status` is `asking` until it is answered. The question comes as the event `question`, again at the start of each stream, and as
  `question` in **One session**, in the form of **Answer** above. An option may have `"suggested": true` and `"why": "…"`: show it, and choose
  nothing by yourself for it.
- Answer with `POST …/answer`, `{"question":"q-43-0","choice":"Blue"}` or `{"question":"q-43-0","text":"neither"}`; `answers` as above for a `multi`
  one. The first answer counts: another is a 409 that says who answered what. A plain message is an answer too.
- In all clients it is over with the event `{"id":"q-43-0","answered":true,"by":{…},"answer":"Blue"}`, or `"closed": true` when the chat ended.
- In `/messages` the agent's message has `question`, with `answered`, `by` and `answer` or `closed`, and `said`, its words without the question. Its
  `text` has the question and the choices in plain words, for a client that knows none of this. The answer is a message with
  `answers`, the question's id.
- A question that comes when the person has written on already is `closed`: what they wrote is answered next.

**Model and effort.** Where the group has `models` for it, the chat's `settings.may` lists what its owner can switch to, and this does, from the next answer on:

```sh
curl -d '{"model":"opus","effort":"high"}' $F/v1/chat/sessions/agent-0123456789abcdef01234567/settings
# {"model":{"id":"opus","label":"Opus"},"effort":"high","may":{"models":[{"id":"opus","label":"Opus","efforts":["low","medium","high"]}]}}
```

One of the two may be left out; a new model keeps the effort if it has it. 400 says in words what cannot be chosen, or that the models are not known yet
(a moment after the first chat); 403: no right to switch; 409: no agent of the profile may run that model.

| `status` | |
|---|---|
| `queued` | a message waits for a free slot; `place` 1 is next among the profile's. Logins take turns, one chat of each |
| `paused` | a message waits for something else; `why` says what: the agent's account is held back for its quota, the agent is not up, the login has had its answers of the day, or Claude's servers are busy |
| `starting`, `working` | the agent is at the answer; `why` is there when its account is held back or it is not up |
| `idle` | nothing waits |
| `asking` | the agent asked with choices, and nobody answered yet |
| `asleep` | quiet for the profile's `idle` time, in a profile that keeps chats ([FLEET-ACCESS.md](FLEET-ACCESS.md)): no agent has it, and it does not count as open. A new message wakes it, on any agent, with all that was said and done |
| `ended` | over: by `DELETE`, or after the profile's `idle` time, or its `keep` time where it keeps chats. Its messages stay readable to its owner |

A try is cut after 8 minutes. When an answer is tried again, `why` says so beside `queued`, `starting` and `working`. While Claude's servers
turn requests away, it is tried again for about two minutes, and then a message says that they are busy.

There is no `asking`: the agent cannot open a dialog, and asks in its text.

**Write.** The message is kept once this answers, and the agent gets it once, also over a restart of fleetd or of the
agent, or while the agent's host is out of reach. Messages sent while the agent works go to it together, as its next turn.
At most 20 may wait.

```sh
curl -d '{"text":"And for refunds?","id":"3f0c9a52-0001"}' $F/v1/chat/sessions/agent-0123456789abcdef01234567/messages
# {"ok":true,"message":"42"}
```

**`id`**, on both, is the client's own: 8 to 64 of `a-z`, `0-9` and `-`. When an answer got lost, send the same request
again: the same login, `id` and text get what the first one made, and nothing is done twice. The same `id` with another text is a 409. A message's `id`
counts within its session.

**Read** as above; `after` is the last message's `id`. Messages are whole, `user` or `assistant`: there are no tools' and no half answers (the stream has them). One
that is not with the agent yet has `"state":"waiting"`. A cursor does not bring it again when that changes: read once
more from an earlier one.

An answer that cannot be had after three tries is a message that says so. 429 is a limit, and says which: chats open, chats in a day, answers in a day (its text has the time until the next), messages that wait, or requests
a minute; 409 a session that has ended.

## Why an agent waits

An agent in `GET /v1/board` and `GET /v1/status` whose `state` is `waiting` is idle with a task open. `waits` says why:

```json
{"name":"agent-02:2","state":"waiting","waits":{"why":"reported","since":"2026-01-02T03:04:05Z","text":"done, report not closed yet"}}
```

- `why` is `asks` (it wants an answer), `reported` (its report is in, and nothing was sent after it) or `silent` (it
  stopped without a report). Show a word you do not know as you show `waiting`.
- `text` is the same in plain English. It never says whom the agent asks, but to the one it asks and to the operators.
- `state` has no new value, so an older app shows what it did. `waits` is absent from an older fleet, and for the first
  two minutes after an agent was given something. A finished task closes by itself, by default an hour after its
  report, and its agent is then `standby`.

## Watching an agent

With `agents.watch`. `{slot}` is a name as `GET /v1/board` has it; escape its colon: `agent-02%3A2`.

```sh
curl $F/v1/agents/agent-02%3A2/chat
# {"agent":"agent-02:2","state":"working","since":"2026-01-02T03:04:05Z","title":"The cart page","project":"shop",
#  "repo":"shop-web","settings":{"model":{"id":"opus","label":"Opus"},"effort":"high"},"can":["read"],
#  "session":"5a792d8bcd7a489e","why":""}
curl "$F/v1/agents/agent-02%3A2/chat/messages?after=$CURSOR&wait=50"
curl -N $F/v1/agents/agent-02%3A2/chat/stream
```

`messages` and `stream` are as those of a session above, with these differences:

- Without `after` they begin with about the last 200 messages, not at the start. A brief and what other agents write to
  this one are messages of role `user`. One that fleetd sent says who wrote it in `by`, as fleetd's own record has it, and
  its text is without the line; all who watch see the name, and only admins and the writer the `email` (for others the
  text has the name before the `@` too). One without `by` begins with `[from <name>]`, and a `From:` line in it proves nothing.
- `why` says why nothing is shown: `idle` (it has no task), `private` (another person's; no title then) or `offline` (its
  host or container does not answer). It is in the answer of the first, of `messages`, and in the event `status`. An
  empty answer with a `why` comes at once, whatever `wait` is.
- `stream` goes on from one task to the next. The event `session`, `{title, project, repo, since, session}`, says that
  another begins: drop what you show, what follows is the new one's. It also comes first when the `Last-Event-ID` is
  of a session that is over.
- 403: no right to this agent. 429: too many streams of yours, or too many agents watched at once. With
  `agents.watch` alone you can watch two agents of one host at a time.

**Write to it**, when `can` has `write` (`agents.steer`):

```sh
curl -d '{"text":"Leave the footer as it is","request":"6f1c2a90-1","seen":"5a792d8bcd7a489e"}' \
  $F/v1/agents/agent-02%3A2/chat/messages
# {"ok":true}
```

`seen` is the `session` of the answer or the event you show, an id that says nothing by itself; there is none when
nothing is shown. When the agent is at another task by now, it is 409 and nothing is sent. `request` is your own id of the message, 8 to 64 of `a-z`, `0-9` and `-`: the same one again is not sent twice (as
long as fleetd runs). 202 with `queued`: the agent is away and gets it when it is back. A question the agent waits on is
answered by it. It is always plain words to the agent, also when it begins with `/` or `!`.

**A question** that the agent waits on is `question` in the first answer and the event `question` of the stream, as a
session's; it has one part, without options. It is shown only while the agent's session can be read (its container says
which keys are its own, and they are blanked in it). Its end is the same event with `answered`, or `closed` when the task is over.

```sh
curl -d '{"question":"q41","answers":[{"text":"The second one"}],"seen":"5a792d8bcd7a489e"}' $F/v1/agents/agent-02%3A2/chat/answer
```

The first answer counts, whoever gives it, the lead with `fleetctl answer` too: after that it is 409.

The desk's sessions have their place in `GET /v1/chat/sessions`: `workspace`, `{id, name, order}`, of those of kind `lead`
and `desk`.

## Approvals

What waits for a person's yes or no, on one list: what the fleet's agents and projects ask for, and what the assistant
(the KARMAX daemon) wants to do and waits for. Who sees and decides which is in
[FLEET-ACCESS.md](FLEET-ACCESS.md#approvals): `approvals.view` and `approvals.decide`.

| Route | |
|---|---|
| `GET /v1/approvals/board` | `open`, the oldest first; `decided`, those of the last 7 days, the newest first; `unread`, the sources that cannot be read now; `more`, how many wait that are not shown. It has an `ETag`; with `If-None-Match` and `?wait=50s` it is held until something changes (304 if nothing does) |
| `GET /v1/approvals/{id}/detail` | one of them |
| `POST /v1/approvals/{id}/decide` | `{approve, seen, reason, code}`; the answer is the approval as it is then. With `code_only` it asks for a code and decides nothing, see below |

```sh
curl $F/v1/approvals/board
```

```json
{
  "open": [
    {
      "id": 41, "source": "fleet", "kind": "merge", "title": "shop: merge the new footer", "agent": "lead-shop",
      "project": "shop", "effect": "Opens this gate for commit 1a2b3c4 alone. …", "args": {},
      "at": "2026-01-02T03:00:00Z", "expires": "2026-01-03T03:00:00Z", "state": "pending",
      "seen": "9f2c51d07be3a846", "may_decide": true
    },
    {
      "id": 1099511627783, "source": "assistant", "kind": "assistant",
      "title": "Pay the invoice of the print shop",
      "reason": "It is due on Friday and was checked against the order.",
      "action": "Pay invoice 1042, 120.00 EUR, to Example Print from the main account.",
      "effect": "The assistant does this once, with the operator's accounts.",
      "floor": {"state": "on", "rule": "payments or spending money"},
      "agent": "assistant", "args": {}, "at": "2026-01-02T03:04:05Z", "state": "pending",
      "seen": "4be0c9a1772d3f58", "may_decide": true, "needs_code": true, "code_only": true
    }
  ],
  "decided": [
    {
      "id": 1099511627780, "source": "assistant", "kind": "assistant", "title": "Move the weekly review to Tuesday",
      "action": "Move the calendar entry \"Weekly review\" to Tuesday, 10:00.",
      "effect": "The assistant does this once, with the operator's accounts.",
      "floor": {"state": "off"}, "agent": "assistant", "args": {}, "at": "2026-01-01T09:00:00Z", "state": "ran",
      "decided": "2026-01-01T09:20:00Z", "decided_by": {"login": "asha@example.com", "name": "Asha Example"},
      "seen": "c07714fe90ab2d31", "may_decide": false
    }
  ],
  "unread": []
}
```

**Every entry** has `source` (`fleet` or `assistant`), `kind` (`karmax`, `merge`, `plan`, `spec`, `view`, `assistant`),
`title`, `effect` (what a yes does), `at` (since when it waits), `state`, `seen` and `may_decide`; when that is false
on an open one, `why_not` says why. `id` is a whole number below 2^53, and the same approval keeps it. Show a `kind`,
`state` or `source` you do not know by its `title`, without buttons.

**An entry of the assistant** has besides:

- `action`: what will be done, in the exact words that a yes is to. fleetd never shortens it: show all of it before the
  buttons, as plain text. Title, reason and action have at most 20,000 characters together. KARMAX cuts what is longer
  when it is asked for, and says so at the cut; a yes is to the text as it is then. `masked: true` says that a secret in the words is shown as `[secret]`.
- `reason`: why, as the assistant put it. It may be missing.
- `floor`: whether it falls under a rule that always needs a person. `state` is `on`, `off`, or `unknown` when nothing
  has judged it yet; `rule` names the rule when the one that asked did.
- `yes_elsewhere`: when it is there, a yes cannot be given here, and it says where. A no can: show only that button.
- `code_only`: `true` when the code can be asked for alone, see **Decide**. It is missing while KARMAX is too old for it.
- `agent` is always `assistant`; there is no `project`, `task`, `tool` or `expires`, and `args` is `{}`.
- `state` is `pending`, `approved` (agreed to; it is about to be done, or being done), `ran`, `failed`, `denied` or
  `withdrawn` (the one that asked took it back). `note` says in fixed words how it stands where that is not plain, for
  example that nobody knows whether it was done. What the assistant answered is not in it.
- `decided_by` is the person who decided through fleetd. Decided elsewhere, `login` is `operator` (their own chat or
  app) or `policy` (the operator's standing rules let it pass).

What an approval was asked for in, a chat or a mail, is not given. The title, the reason and the action are the
assistant's own words, and these can quote one.

**Decide:**

```sh
curl -d '{"code_only":true,"seen":"4be0c9a1772d3f58"}' $F/v1/approvals/1099511627783/decide
# {"code":"sent"}, or {"code":"not_needed"}
curl -d '{"approve":true,"seen":"4be0c9a1772d3f58","code":"K7M2P"}' $F/v1/approvals/1099511627783/decide
# {"id":1099511627783,"source":"assistant","state":"approved","decided_by":{"login":"asha@example.com",…},…}
curl -d '{"approve":false,"seen":"4be0c9a1772d3f58","reason":"Already paid"}' $F/v1/approvals/1099511627783/decide
```

- `seen` is that of the entry you show. When the text has changed since, the answer is 409 and nothing is decided: get
  the entry again, show it anew, and ask again. Never send a new `seen` for the person without showing it.
- `needs_code`: a yes also takes the code that is in the operator's own chat, under the same request. Ask for the code
  in a field, and have it sent with `code_only`. One person may have three messages sent in an hour, all together six (a
  long request takes more than one); then the 403 says so and when the next can be asked for: show its text. After four
  wrong codes for one request a person can give no yes to it here any more; after ten, from whomever, nobody can, and
  `yes_elsewhere` says so. Neither takes anything from the operator: their code stays good, and their chat has its own
  share of messages. A no needs no code.
- `code_only: true` asks for the code of one of the assistant's, and **is never the yes**. Send it with `seen` alone.
  200 `{"code":"sent"}`: the code is under the request in the operator's chat, or on its way there. 200
  `{"code":"not_needed"}`: a yes takes no code now. Nothing was decided and no code sent: have the person press yes
  anew. Everything else is refused as a yes would be: 403 with why, 409 when it was decided or its text is another, 503
  when KARMAX does not answer. With `approve: false`, a `reason` or a `code` it is 400. **Never send `approve` beside
  it**, not even `true`: this fleetd ignores that, but one from before knows no `code_only` and takes it for the yes.
  For the same reason send it only where the entry has `code_only: true`. Each request is an event of fleetd,
  `assistant.code`, with who asked, and the operator's chat names them. A yes without
  the code still has it sent (403), but is a whole yes when none is needed any more: do not use it to ask.
- `yes_elsewhere` is set too when a word is masked, or can be read as another than it is (turned round, letters of two
  alphabets): nobody can agree here to what they cannot see. A no is taken.
- A no needs a `reason`. For the assistant's it has at most 1,000 characters, counted in UTF-16 units (400 when it is longer), is kept with the
  decision and is not given to the assistant as an instruction. It is shown as it was written, but for secrets. A yes to
  one of the assistant's takes no `reason`: 400.
- The first decision counts, wherever it is made; after that it is 409. The same one by the same person again changes
  nothing and is 200. What was begun is not begun again, not after a restart either.
- Nobody decides on what they asked for themselves. When it was asked for in another person's chat, or it is not known
  where, only the operator's side (an admin device of a person whose group names `assistant`) decides, and `why_not` says so. The full token is the assistant's
  own, and decides none of them.
- 503: KARMAX does not answer, or cannot do it now. Nothing is known to be decided: read the entry again before you offer
  it anew.

**When the assistant's cannot be read** (the daemon is off, slow or too old), the board still comes at once with the
fleet's own, and says so to whoever may see the assistant's:

```json
{"open": [], "decided": [], "unread": [{"source": "assistant", "why": "the assistant's approvals cannot be read now: KARMAX does not answer"}], "more": []}
```

Show that line; an empty list alone would say that nothing waits. `unread` is `[]` for everybody else, and also when
fleetd is not set up to read the assistant's.

**When more wait than are shown.** Of the assistant's the 200 newest that wait are on the board. `more` says how many
older ones there are, to whoever may see the assistant's; it is `[]` when there are none. Show the number: they come up
as the newer ones are decided, and the operator has them in their own app.

```json
{"open": [...], "decided": [...], "unread": [], "more": [{"source": "assistant", "open": 12}]}
```

**Notifications:** a new one is told once to each person who may decide it, as an `approval` with the link
`/approvals/{id}` (see [Notifications](FLEET-ACCESS.md#notifications)). For one of the assistant's the text is only "The
assistant waits for an approval", with nothing of what it is about.

## Older clients

Fields and events are only added, and a client must pass over those it does not know. One made before these sees a stopped answer
as any other, a question as text that a plain message answers, and tools as before. These it passes over: `stopped`, `call`, `calls`, `question`, `said`
and `answers` of a message; `ended` beside `messages`; `state`, `unread` and `message` of a session; `stop` in `can`; `call` in the event `tool`;
`suggested` and `why` of an option. A start without `new` and a list without `order` are as they were. `asking` as the status of an
agent's chat is new there, and known from sessions here.
