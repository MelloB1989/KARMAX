# Chats in a pod of their own

A chat of a profile with `pod: true` runs in a container of its own (a *pod*), on a machine that has no agents. It has
its owner's own short-lived access to GitHub and AWS, handed over from the owner's machine when a command in the pod
needs it, and a backup of its session goes to that machine after each turn.

**Contract, version 1.** Everything else is as in [FLEET-CHAT-API.md](FLEET-CHAT-API.md): start, write, stream, end.
The types are in `fleet/internal/fleetapi/chatpods.go`. `S=$F/v1/chat/sessions/agent-0123` below.

The routes on this page answer the login that owns the chat and nobody else, an admin neither (404). They are refused
on a device that is shared from another tailnet (403). An error is `{"error": "…"}`.

## A chat with a pod

`GET /v1/chat/profiles` marks such a profile with `"pod": true`. Start a chat with `"profile"`, as ever. `ChatSession` has
`"pod": {"state": "…"}`, and the stream's event `status` has the same `pod` whenever it changes:

| state | |
|---|---|
| `none` | not made yet: the first message makes it |
| `starting` | its machine is woken (this may take 2 to 3 minutes), or it starts |
| `running` | |
| `stopped` | after 30 minutes without a turn or a client that is connected for access; the next message starts it, with all its files |
| `gone` | its files are lost: a message waits for the backup (below) |

When all pods are in use a message waits: status `queued`, with `place`.

## Access

**1. Connect.** Open the stream with `access=1`. That connection is what "the client is connected" means: only while it
is open is the client asked, and only then may the pod keep what it was given.

```sh
curl -N "$S/stream?access=1"
```

**2. Offer.** Right after, and whenever the person changes it, say what may be asked for. Until then every request is
refused. Names only, never a value:

```sh
curl -X PUT -d '{"gh":true,"aws":[{"name":"dev","region":"eu-west-1"},{"name":"prod","ask":true}]}' $S/access
# {"client":true,"offer":{…},"open":[],"record":[]}          409: no stream with access=1 is open
```

Leave out what the person has switched off. `ask` marks a profile that needs a person's yes at the keyboard. fleetd passes the mark
on; that a person was asked is the client's to see to.

**3. Be asked.** When `git`, `gh` or `aws` in the pod needs a key, the stream has:

```
event: access
data: {"id":"3f9c…","kind":"aws","profile":"dev","time":"2026-01-02T03:04:05Z","until":"2026-01-02T03:06:05Z"}
```

`kind` is `gh` or `aws`. A stream that is opened while requests are open gets them again: tell them apart by `id`. All
connected clients of the owner are asked; the first answer counts.

**4. Answer**, within 120 seconds:

```sh
curl -d '{"gh":{"token":"…"}}' $S/access/3f9c…
curl -d '{"aws":{"access_key_id":"…","secret_access_key":"…","session_token":"…","expires":"2026-01-02T04:04:05Z"}}' $S/access/3f9c…
curl -d '{"refuse":"production is off in this chat"}' $S/access/3f9c…
# {"ok":true}
```

- 409: it was answered already, is too late, or the pod asks no more. Drop the value.
- 400: the wrong kind, or an AWS key without `session_token` or with an `expires` that has passed. Long-lived keys are not taken.
- 403: this login has no stream with `access=1` open on this chat.
- `refuse` is what the model reads: one line, at most 200 bytes.

Then every client has `event: access_over`, `{"id":"3f9c…","how":"answered"}`: `answered`, `refused`, `late` or `gone`.

**Refresh** is the same thing: the pod uses a value until `expires`, and one hour at the most, then it asks again. So a yes
to a production profile, once given, is the client's to remember for its hour.

**Wipe.** `DELETE $S/access` takes everything out of the pod now. It also happens 10 minutes after the last client left
(by a timer in the pod, also when fleetd is down), when the pod stops and when the chat ends.

**The record.** `GET $S/access` has the last 200 requests, without values: `time`, `login`, `device`, `kind`, `profile`, `how`, `until`.

## Backup

After each turn, once there is something new:

```
event: backup
data: {"sum":"9c1e…","time":"2026-01-02T03:10:00Z"}
```

A stream that is opened gets the newest one at once.

```sh
curl -fsS -H 'If-None-Match: "9c1e…"' -o backup.tar.gz $S/backup      # 304: you have it.  409: a turn runs, or there is none yet
curl -fsS -X PUT --data-binary @backup.tar.gz $S/backup               # {"ok":true}
```

It is one whole `.tar.gz` of at most 200 MB, with the sum in `ETag`. Write it to a new file with mode 0600 and rename it over
the old one. The client does not look inside. In it are `manifest.json`, `session.jsonl`, `session/` (what
Claude Code's own subagents wrote), and for each checkout `git/<name>.bundle` (commits that are on no remote) and `git/<name>.diff`
(what is not committed). Values that were handed over are masked in it; a bundle or a diff with one in it is left out,
and `manifest.json` says so in `left_out`.

**Resume.** Do nothing when the pod is there. When its state is `gone`, a message waits: `PUT` the backup and it goes on
from there. Without one, send `{"fresh":true}` to `POST $S/messages` (with or without `text`): the chat then goes on from its messages alone.
`PUT` is 409 in any other state.
