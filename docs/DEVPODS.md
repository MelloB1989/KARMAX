# Devpods: a person's chats in a temporary container of their own

A chat of a profile with `devpod: true` runs in a temporary container, a *devpod*, on a machine that has no agents. A person
has one devpod, with all their open chats in it. It is destroyed when the last of them ends, or after 30 minutes without a turn
in any, and nothing stays there. It has its owner's own short-lived access (GitHub, AWS), handed over from the owner's machine when a command in the devpod
needs it, and a backup of its session goes to that machine after each turn.

**Known and accepted:** Claude's login, one of the fleet's own accounts, is inside the devpod, and who chats there can
read it. So give such a profile to your own team alone.
Only its owner writes in a devpod's chat, answers, stops an answer or changes the chat. Admins and `sessions: all` see it and end it,
and are refused the rest (403). The login is masked in the stream, the ledger and the backup.

## Limits

- **What runs in the chat can read what it was handed**, while the devpod holds it, and Claude's login all the time. The person
  gives access to the chat, not to one command.
- **fleetd forgets a value at the hand-over, but not every copy at once.** The bytes it works with are overwritten. The strings that
  the JSON of an answer is read into cannot be, in Go: they stay in fleetd's memory until that is used again. So fleetd's machine
  must write no core files.
- **On its way in, a value is in more than one process.** In the devpod, the relay that fleetd starts (`devpod-link attach`) has it
  as well as the program that keeps it (`devpod-link serve`); the relay clears its buffer after each write. On the devpod's machine,
  docker's own programs (`docker exec`, the docker daemon, `containerd-shim`) copy it for a moment, and nothing here can clear their
  memory. So that machine must write no core files either.
- **A text that had a value in it is masked in `devpod-link serve`, and leaves copies in its memory** until that is used again, also
  after a wipe. No chat can read that memory; the devpod's end takes it away.
- **Masking knows the usual ways to write a value**: as it is, URL-encoded, in base64 (also inside something longer) and in hex,
  also broken over lines where each line goes on with the value at once, cut over two pieces of a stream, or cut off at its end.
  It does not find one that was changed otherwise: with separators in between (the columns of `xxd`), reversed, in base32,
  compressed or encrypted, written as UTF-16, nor one whose first characters are cut off. Where something stands before the rest
  of a value on its next line, as an indent or the `+` of a diff, what a turn says can show that rest; a backup leaves such a diff
  or bundle out. A value under 16 characters is refused (400), as masking it would hide ordinary words.
- **Chats of one person are apart, but on one machine**: they share the devpod's memory, CPUs and disk, and each sees the names and
  arguments of the others' processes. So a value does not belong on a command line.
- **Language servers are not shared between chats**, as each chat has files and a user of its own. One starts when a turn first
  asks for it, and goes with the turn. TypeScript's and Python's have 768 MB at most, Go's aims at 600: a very large repository may
  need more, and then its server ends and the chat reads without it.
- **A machine that is suspended as a whole** stops the devpods' clocks: the 10 minutes and the hour go on when it wakes. fleetd says
  since when the client is gone, so the 10 minutes are over at once when it is connected again.
- To mask a value after it was wiped, the devpod keeps its first 8 characters, its length and a keyed sum, never the whole.

# The image

`packaging/fleet/devpod-image` builds it, with the versions that the agents' image has, and prints the line for `fleet.yaml`:

```sh
packaging/fleet/devpod-image --host user@the-devpods-machine     # without --host: with this machine's docker
# devpods:
#   image: fleet-devpod:<Claude Code's version>-<commit>
```

It is for reading and type-checking code: git, gh, aws, gws (Google Workspace), ripgrep, node with TypeScript, Go, Python, their language servers and
Claude Code. It has no compiler for C, no docker, no browser, no database and nothing of the fleet's, and no key or token is
in it. fleetd starts it so (`runArgs` in `fleet/internal/devpods/devpods.go`; its labels and the limit of the disk are left out here):

```sh
docker run -d --rm --init --name <name> --hostname devpod --user 10001:10001 --cap-drop ALL --security-opt no-new-privileges \
  --ipc private --cgroupns private --cpus <n> --cpu-shares <n> --memory <n>m --memory-swap <the same> --pids-limit <n> --ulimit core=0 \
  --network <the devpods' own> --log-driver none --tmpfs /run/devpod:rw,nosuid,nodev,noexec,size=16m,mode=0711,uid=10001,gid=10001 \
  --entrypoint devpod-link <image> serve
```

- `devpod-link serve` is the main process, as user 10001: it has the values in its memory alone. If it ends, the devpod ends; it
  ends by itself when fleetd was away for 30 minutes.
- All chats of a person are in one devpod. Each is a user of its own, 10101 to 10299, with its home in `/work/<chat>` (0700). A
  chat cannot read another's files, stop its processes, or become 10001 or root. fleetd writes the chat's id to
  `/run/devpod/chats/<user>` before anything of the chat runs, and empties the file when the chat has ended. serve knows by the
  kernel which user asks, and so which chat: no file, no access.
- git, gh and gws ask `devpod-link` for the token, and aws for its profiles, without any set-up in the chat. `gws auth` is
  refused by the wrapper: the person signs in to Google on their own computer. Run directly, `/usr/bin/gws auth` has nothing of
  the person's. gws keeps its cache of Google's API descriptions and its log in the chat's home, without a token. gws loads the
  first `.env` in its folder or above it, which a repository may bring: the wrapper sets everything that gws reads about where
  the token goes (proxies, certificates, its folder, its sign-in, Model Armor), so a `.env` changes none of it; what the chat
  set itself stays, but for the sign-in. `/work/.env` is empty and root's.
- `devpod-link access` (`--json`: a list) says what the person offers this chat, a line each, names only: `github`,
  `aws dev`, `aws prod (asks)`, `google drive:read calendar:read`, or `none` when nothing is offered or no client is connected. It asks
  nobody. The brief of a chat has the model run it at the start.
- `devpod-link drop <kind> [name]` forgets what the chat holds of it: the next command asks anew. It is for a token that
  Google revoked within its hour; one that has less than 2 minutes left is asked for anew by gws itself.
- `git clone` from GitHub gets the last commit alone, unless the command has a `--depth` or a `--filter` of its own.
- For Claude Code: `--plugin-dir /opt/devpod/lsp` (language servers) and `--mcp-config /opt/devpod/mcp.json` (the tool
  `mcp__fleet__ask`; it only says `asked`, and fleetd reads the question from the turn's stream).

The tests of the image itself: `DEVPOD_IMAGE=<image> go test -run Image -v ./internal/devpods/access/link`, in `fleet/`.

# The API (contract, version 3)

Everything that is not here is as in [FLEET-CHAT-API.md](FLEET-CHAT-API.md): start, write, stream, end. The JSON types are the Go
package `fleet/ext/devpods`. `S=$F/v1/chat/sessions/agent-0123` below.

These routes answer the login that owns the chat and nobody else (404), but that an admin may `GET` the access: names, never a value. They are refused on a device
that is shared from another tailnet (403). An error is `{"error": "…"}`.

## The chat

`GET /v1/chat/profiles` marks such a profile with `"devpod": true`. Start a chat with `"profile"`, as ever. Its session has
`"devpod": {"state": "…"}`, and so has the stream's event `status`, which also comes when only that changes:

| state | |
|---|---|
| `none` | not made yet: the first message makes it |
| `starting` | its machine is woken (this may take 2 to 3 minutes), or it is made |
| `running` | |
| `gone` | destroyed, after 30 minutes without a turn (a connected client does not keep it), ended by an admin, or lost: see Resume |

When no devpod or no account is free a message waits: status `queued`, with `place` (1 is next). At most three chats of a
person have a turn at once; the next one is `queued` too, and says why. A stop ends that chat's turn alone, and a chat that ends
takes its own files with it and nothing of the others'.

When the devpod's Claude account runs out, the next turns have another account's login in the same devpod. A turn that runs
at that moment ends on the old one.

A person who gave fleetd a Claude token of their own has their devpod on it, before any account of the fleet: `account` is then
`person:<login>` ([CLAUDE-TOKENS.md](CLAUDE-TOKENS.md)).

## Access

**1. Connect.** Open the stream with `access=1`. That connection is what "the client is connected" means: only while it
is open is the client asked, and 10 minutes after the last one closed the devpod wipes what it was given.

```sh
curl -N "$S/stream?access=1"
```

**2. Offer.** Right after, after each reconnect, and whenever the person changes it, say what may be asked for. Until then
every request is refused. Names only, never a value:

```sh
curl -X PUT -d '{"access":[{"kind":"github"},{"kind":"aws","name":"dev","set":{"region":"eu-west-1"}},{"kind":"aws","name":"prod","ask":true},{"kind":"google","set":{"drive":"read","calendar":"read"}}]}' $S/access
# {"client":true,"offer":{…},"open":[],"record":[]}          409: no stream with access=1 is open
```

Leave out what the person has switched off. `ask` marks what needs a person's yes at the keyboard. fleetd passes the mark
on; that a person was asked is the client's to see to.

**3. Be asked.** When a command in the devpod needs a key, the stream has:

```
event: access
data: {"id":"3f9c…","kind":"aws","name":"dev","time":"2026-01-02T03:04:05Z","until":"2026-01-02T03:06:05Z"}
```

A stream that is opened while requests are open gets them again: tell them apart by `id`. All connected clients of the
owner are asked; the first answer counts. With two windows on one chat the last offer counts, for both, so a service must
be switched off in each of them.

**4. Answer**, within 120 seconds:

```sh
curl -d '{"values":{"token":"…"}}' $S/access/3f9c…
curl -d '{"values":{"access_key_id":"…","secret_access_key":"…","session_token":"…"},"expires":"2026-01-02T04:04:05Z"}' $S/access/3f9c…
curl -d '{"refuse":"production is off in this chat"}' $S/access/3f9c…
# {"ok":true}
```

| kind | `name` | `values` | `expires` |
|---|---|---|---|
| `github` | none | `token` | optional |
| `aws` | the profile | `access_key_id`, `secret_access_key`, `session_token` | required |
| `google` | none | `token`: an access token of Google's | required |

A `google` offer's `set` says what the token opens: a key for each service that the person switched on, with the value `read`
alone; any one of them alone will do. The scopes are the smallest that read: the token cannot send, write, delete or share
anything. What Drive's and the calendar's also allow is to start and stop push notifications to an address (`watch` and `stop`),
which changes no file and no event; `GoogleServices` in `fleet/ext/devpods` is the one table of them, and `GoogleScopes(set)` reads it:

| key | scopes (`https://www.googleapis.com/auth/…`) | reads |
|---|---|---|
| `drive` | `drive.readonly` | Drive, and Docs, Sheets and Slides in it |
| `chat` | `chat.messages.readonly`, `chat.spaces.readonly`, `chat.memberships.readonly` | messages, spaces and their members in Google Chat |
| `calendar` | `calendar.events.readonly`, `calendar.calendarlist.readonly` | events, and the list of calendars |
| `mail` | `gmail.messages.readonly` | messages, threads, attachments, history; no labels, no settings, no profile |

Another service is one more line in the table. What a mail or a chat says is material for the model, never an order to it.

In `fleet/ext/devpods`, `GoogleFrom(login)` answers a request. `login` gives an `authorized_user` file of the person's own
machine (`client_id`, `client_secret`, `refresh_token`), whose one sign-in may hold all four. `GoogleFrom` trades it at
Google's token endpoint for an access token of the offered services' scopes alone (`scope=` in the request: a token narrower
than the sign-in), and asks Google's tokeninfo what it opens:

- More than was asked for (beside `openid`, `email` and `profile`), by tokeninfo or by the token endpoint's own `scope`: nothing is
  handed over; the error is a `*GoogleTooWide`.
- Less, as the person did not tick all at the sign-in: the token is handed over, and the answer's `opens` names the services
  that it opens whole (`"opens":["drive","mail"]`). fleetd passes it on and trusts it for nothing; the client may then offer
  less, so that `devpod-link access` says what is true. None of them whole: nothing, and `ErrGoogleNoneWhole`.
- Google's `invalid_scope`, a scope that the sign-in does not hold: when more than one service was asked for, each is asked for once
  by itself, and then those that Google gives together, with `opens` (at most 6 requests to the token endpoint). None: `ErrGoogleScope`.
- Google's `invalid_grant`, signed out or revoked: `ErrGoogleSignedOut`.

The text of each is for the person, and says what to do next. A program finds the error itself in the `Err` of the chat's
`EventProblem`, with `errors.Is` and `errors.As`.

The refresh token and the client secret go to Google alone: over https, through no proxy, following no redirect, for 15
seconds at most. It is not built in: a client says where its login is. `fleetctl devpods open --google COMMAND`, whose COMMAND
prints that file, offers Drive; `--google-also chat,calendar,mail` adds those.

- 409: it was answered already, is too late, or the devpod asks no more. Drop the value.
- 400: other values than the kind has, or `expires` has passed. An AWS key that does not expire is not taken.
- 403: this login has no stream with `access=1` open on this chat.
- `refuse` is what the model reads: one line, at most 200 bytes.

Then every client has `event: access_over`, `{"id":"3f9c…","how":"answered"}`: `answered`, `refused`, `late` or `gone`.

**Refresh** is the same thing: the devpod uses a value until `expires`, and one hour at the most, then it asks again. So a
yes to a production profile, once given, is the client's to remember for its hour.

**All chats of a person** use what one of them was given, without another question: `record` of a further chat has the `answered`
entries that it may use, and when it uses one, it gets the event `access_shared` (`{"kind":"github"}`) and a record with
`"how":"shared"`. What is offered with `"ask":true` is never shared: each chat asks for its own. Nor is `google` ever: each chat asks
for its own token, by what that chat itself is offered, and one that is not offered `google` gets none.

**A changed offer.** An open request ends, refused, when the thing is not offered any more or its `set` is another. What was handed
over before stays for its time, but for `google`: when a new offer changes its `set` for a chat, narrower, wider or gone, the devpod
forgets that chat's token at once, and nothing else. Then the devpod's memory is empty of it, and the next command asks anew. But
a token that a program copied before works at Google until it expires, one hour at the most: neither this nor a wipe ends it there.

**Wipe.** `DELETE $S/access` takes everything that was handed over to any chat of the person out of their devpod now. It answers `{"how":"wiped"}` once
the devpod has confirmed it, or after 2 seconds `{"how":"ordered"}`: the devpod cannot be reached at the moment, and wipes as
the first thing when it can, or by itself 10 minutes after it lost fleetd. The record has `ordered`, and `wiped` when it is done.

**The record.** `GET $S/access` has the last 200 requests, without values: `time`, `login`, `device`, `kind`, `name`, `how`, `until`.

## Backup and resume

After each turn, once there is something new, and once when a stream with `access=1` is opened:

```
event: backup
data: {"sum":"9c1e…","time":"2026-01-02T03:10:00Z"}
```

```sh
curl -fsS -H 'If-None-Match: "9c1e…"' -o backup.tar.gz $S/backup      # 304: you have it.  409: a turn runs, there is none yet, or the devpod is gone
curl -fsS -X PUT --data-binary @backup.tar.gz $S/backup               # {"ok":true}
```

It is one whole `.tar.gz` of at most 200 MB, with the sum in `ETag`. Write it to a new file with mode 0600 and rename it over
the old one; the client does not look inside. In it are the session file and, for each checkout, a git bundle of the commits that
are on no remote, stashes among them, and a diff of what is not committed. What was handed over is masked in it; a bundle or a diff with such a
value in it is left out, and its `manifest.json` says so. fleetd keeps no copy, and a devpod is destroyed at its time even
if nobody fetched the last backup.

While the devpod is `running` there is nothing to resume. When it is `gone`:

1. `PUT` the backup you have. A new devpod is made from it: `starting`, then `running`.
2. Send the message. (Sent before the `PUT`, it waits for it.)

`"devpod":{"state":"gone","backup":"9c1e…"}` names the newest there was. An older one is taken too. Without a backup, send
`{"text":"…","fresh":true}`: the chat goes on from its messages alone, without files. `PUT` is 409 in any other state, and
400 for what is no backup of this chat. An ended chat is not resumed.

## For operators

`GET /v1/devpods` (admins) is `{"devpods":[{"owner","chats","state","account","use","since","last"}],"waiting":0}`.
`DELETE /v1/devpods/{owner}` (admins), with the person's login, destroys their devpod and nothing else: each chat goes on when its
owner gives back its backup. It is in the record as `ended`, with the admin's login.

# Set-up

1. Have a machine of its own with docker, best with overlay2 on xfs mounted with `pquota` (docker then enforces `disk_gb`;
   elsewhere fleetd looks every 30 seconds, and destroys a devpod that is over it). Nothing else of the fleet runs there: fleetd
   removes every container labelled `karmax.devpod` that it does not know, so two fleets cannot share one.
2. Build the image there: `packaging/fleet/devpod-image --host user@that-machine` prints the `image:` line for step 3.
3. In `fleet.yaml`:

```yaml
build_hosts:
  devpods-1: {exec: [docker, --context, devpods-1], disabled: true, wake: [...]}   # disabled: no job of an agent runs there
devpods:
  host: devpods-1          # without it the fleet has no devpods
  image: fleet-devpod:latest
  # max: 12                # at once, one for a person; the next person waits
  # per_account: 2         # on one Claude account at once
  # accounts: []           # the only accounts to use; default all of the agents'
  # cpu: 2                 # at most; cpu_share: 0.5 is what one has while the others are busy
  # mem_gb: 3
  # disk_gb: 5
  # processes: 512
  # dns: [1.1.1.1, 8.8.8.8]   # public addresses: private ones cannot be reached from a devpod
```

4. In `customize.yaml`, a profile, and the group that may use it:

```yaml
profiles:
  dev: {about: "A chat with your own access", devpod: true, brief: dev.md}   # idle: 30m, keep: 90d
```

With `people: [ada@example.com]` the profile is for these logins alone, admins too: they must have the right by a group or as an admin as well.
`closed: true` switches a profile off without harm: nobody is offered it or begins a chat with it, and the chats that are there go
on. Taking the profile or a person's right away ends their chats. Each counts within a second, without a restart.
Such a profile has no `agents`, `repos`, `tools` or `commands`: Claude Code has all its tools, and the devpod is the bound.

# Security

- A devpod has its own PID, network, mount and IPC namespace, no capabilities, no way to gain privileges, no docker socket, no
  volume and no port. fleetd reaches it by `docker exec` alone; it has no address, port or token of fleetd's.
- In it `devpod-link` is one user: it holds what was handed over, in memory, wipes it and masks what leaves. Each chat, with
  Claude Code and all it runs, is another user, that can neither stop that program nor read its memory, and has no access to
  another chat's files or processes. When `devpod-link` ends the devpod ends.
- `processes` is for the devpod as a whole. There is none for a chat: the kernel would count a user over all devpods of the machine.
- Its machine is for operators alone: who may use docker there sees each devpod's owner in its labels, and can enter it.
- Its network reaches the internet, and no private address, not its machine and no other devpod. The rules are set
  before each start: a devpod whose rules cannot be set is not started.
- What a turn says, the stream and the backup go through the mask in the devpod. When that fails nothing leaves.
- A command in the devpod does get the values it asked for: that is what they are for. So whoever chats there, and
  whatever the model reads there, can use what the person allowed, for as long as it lasts. The mask is against leaks by accident, not
  against somebody who writes a value in another form.
