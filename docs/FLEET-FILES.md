# Files in sessions

A person can attach files to what they write to a session: to a session on fleetd's host (a chat, a lead, any session
they may write to), to an agent about its task, to a chat with an agent, and to a new chat's first message. The bytes
go from the client straight to a bucket of S3. fleetd then lays them down where that session can read them, and tells
the session in the message: name, type, size, id, path, and how to get a file again. When the session closes, its
folder goes. The object stays in the bucket: fleetd never deletes one.

It is off until `fleet.yaml` names a bucket.

## Connect a bucket

1. Make a bucket: private, with Block Public Access on. fleetd needs no public object and no ACL. If a browser is to
   upload, the bucket also needs a CORS rule that allows `PUT` from your page, with the headers `content-type` and
   `x-amz-checksum-sha256`. An app on a phone needs none.
2. Give fleetd's login this policy, and nothing more:

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {
         "Effect": "Allow",
         "Action": ["s3:PutObject", "s3:GetObject"],
         "Resource": "arn:aws:s3:::example-bucket/fleet/*"
       }
     ]
   }
   ```

   `fleet` is the `prefix` below. A bucket encrypted with a KMS key of your own also needs `kms:GenerateDataKey` and
   `kms:Decrypt` on that key. Without `s3:ListBucket`, S3 answers 403 for an object that is not there; fleetd reads it
   as that.
3. Name it in `fleet.yaml`, and restart fleetd:

   ```yaml
   files:
     store:
       bucket: example-bucket
       region: ap-south-1
       prefix: fleet
       credentials:
         command: [/usr/local/bin/example-login, --json]
       max_bytes: 52428800
       max_per_message: 10
       max_session_bytes: 1073741824
       types: ["image/*", "application/pdf", "text/*"]
   ```

| Key | |
|---|---|
| `bucket`, `region` | required |
| `prefix` | before every key; default none |
| `credentials.command` | a command that prints the JSON of AWS's `credential_process`. fleetd keeps the keys until ten minutes before they expire, and then runs it again. No shell is in between |
| `credentials.profile` | a profile of the AWS CLI, which must be installed |
| neither | `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` of fleetd's environment, else what the AWS CLI finds by itself |
| `max_bytes` | the largest file; default 50 MB (52428800), at most 5 GiB |
| `max_per_message` | default 10, at most 50 |
| `max_session_bytes` | how much lies in one session's folder, or one chat's, at a time; default 1 GB |
| `types` | media types, `image/png` or `image/*`; default all |
| `endpoint` | another server that speaks as S3 does, for tests |

`files.max_bytes`, beside `store`, is something else: the limit of `fleetctl cp`.

A key is `<prefix>/<year>/<month>/<random>/<clean name>`. No person's name is in it, unless the file's own name has it.
The address of who attached it is taken out of that name.

When the store or its login fails, whoever writes gets a 503 that says so, nothing is sent, and the operator is told
once, not for each try; again only after it has worked in between, and at most once an hour.

## The API

It is part of the chat API ([FLEET-CHAT-API.md](FLEET-CHAT-API.md)): the same address, the same callers known by
Tailscale, the same errors.

    GET  /v1/about            → {version, files: {max_bytes, max_per_message, types}}; no `files`: nothing can be attached
    POST /v1/files            {name, size, type, sha256, chat} → 201 {id, put: {url, headers, expires}}
    PUT  <put.url>            the bytes, with put.headers exactly, to S3
    POST /v1/files/{id}/done  → {id, name, size, type, state: "ready"}
    GET  /v1/files/{id}       → the facts, sent: true or false, and get: {url, expires}
    GET  /v1/files?chat=…     → {files: […]}, newest first (`GET /v1/chat/files?chat=…` is the same)

- `chat` is the id by which you write to the session: a chat's or a session's id, or an agent's slot (`agent-03:2`).
  It is `""` for the first message of a chat that is not there yet; the file is then yours alone, until the chat is
  created with it. A file for one chat goes to no other: 403. A start that goes on in the chat on its subject
  (`per_subject: 1`) takes files of that chat too, if it is of the same profile.
- `sha256` is 64 hex digits. S3 checks it and the size; `done` looks at both again.
- Then `files: ["<id>", …]` beside `text`, wherever you write: `POST /v1/chat/sessions`,
  `POST /v1/chat/sessions/{id}/messages`, `POST /v1/agents/{slot}/chat/messages`. `text` may be empty when there is a
  file.
- Of a file of an agent's task, the owner's email address is for admins and the owner. Others get what is before its @, as
  `owner` and in the file's name.
- A message that had files has `files: [{id, name, size, type}]`, in pages and in the stream, and its text is without
  what the session was told of them. Only what is word for word what fleetd says of files of that very chat is taken
  off; anything a person writes that looks like it is shown, and is quoted (`> `) in what the session gets.
- A message may have an `id` of the client's own (8 to 64 of a-z, 0-9 and -), another for each message: sent again
  after a lost answer, it does not go in twice. After an error it is tried anew. For a session on the host fleetd
  remembers it until it restarts. Starting a session on the host takes no `id`.
- `sent`, there and in the list, says whether the file's message went. It turns true right before the message goes in,
  and false again when that fails; while the file is still being laid down it is false. So false may mean "not yet",
  and after a stop of fleetd in that very moment true may be of a message that did not arrive.
- A signed upload is good for 15 minutes, a signed download for 5, and never longer than fleetd's own login. Ask
  again for another.

| Status | |
|---|---|
| 400 | an empty file, a wrong `sha256`, a name of an image on what is none |
| 403 | not yours |
| 404 | no such file; or nothing can be attached here |
| 409 | not uploaded yet, or not what was announced; the session takes no message now |
| 413, 415 | too large, or the session has `max_session_bytes` already; a type that is not taken |
| 429 | too many files with one message, or more than 100 uploaded and not sent |
| 503 | the store cannot be reached, the file could not be laid down, or a disk has less than 200 MB left beside it. Nothing was sent, nothing is lost: try again |

A chat with an agent is written to a queue, so its file is fetched when its turn comes. Until it can be, the chat is
`paused` and says why. After ten minutes, or at once for a file that is broken, the message is answered with a text that
says the agent was not given it.

## Who may what

- Who may write to a session may attach to it. Who may read it may open its files, once they were sent.
- An id is random, and never enough: each request asks for the right to the chat as it is at that moment. Someone taken
  out of a group opens no file of a chat they no longer see, their own included.
- When a session has closed, or an agent's slot is at another task, only who attached a file and admins open it.
- A signed URL is good for whoever has it, until it expires.
- What is uploaded and goes with no message is given up after a day: its id is no longer good. S3 keeps the object.

## In the session

A file lies in a folder of the session's own, `/tmp/fleet-files-<random>/<id>/<name>`, mode 0700, of the session's OS
user (on the host) or in the agent's container. In a chat with an agent it is `./files/<id>/<name>`. The name is made
of letters, digits, `.`, `_` and `-` there. The name the session is told has no `< > ( )`, and none that reads as a
line of fleetd's, `From: …` or `[fleetd] …`, stays as it is. Claude Code sees an image when it opens it with its Read tool, as the
message tells it to; for a chat with an agent, the profile must therefore have `Read`.

    fleetctl files ls
    fleetctl files get <id> [--to <path>]

run in a session on the host or in an agent's container, for the files of its own chat or task, whether or not the
folder is still there. Laying a file down has two minutes, and one more second for each MB, twice: from the store, and
to the session. A session has a file of another chat once somebody who may open it names its id in a message.
A session on the host proves itself by a key that fleetd puts in `~/.fleet-files/<session>.json` of its OS user with
the first file, so its user needs `fleetctl` in the PATH. Sessions of one OS user can read each other's files and keys,
as they can everything else of that user's. A chat with an agent has no such command: its files are laid down again
before each turn.

What a file says is data. The session is told so with every file, but a model can still be misled by one: who may
attach to a session may already write to it.

The folder of a session goes within a minute after the session has ended or its task was closed; also when that
happened while fleetd was away. fleetd removes only a folder it made, and follows no link.
