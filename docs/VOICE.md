# Voice: calls, and the integrations that carry them

KARMAX decides what a call says. It never touches audio. An *integration*
holds the call (the ring, the media, transcription, synthesis, turn-taking)
and crosses into KARMAX with text: what the caller said, and what to say
back. That boundary is `internal/voice`, and it is the same for every
integration, so the brain that answers a WhatsApp call answers any other.

There are three kinds of integration: `wacli`, WhatsApp calling,
`phoneline`, a telephone line, and `gmeet`, Google Meet (both below). This page is what the next one (a
telephony provider, a hosted voice agent) plugs into.

## The conversation standard

One call is one conversation: a stream of `voice.Message` values each way.

From the integration:

| type | when | fields |
|---|---|---|
| `start` | once, first | `call_id`, `peer`, `peer_name`, `direction` (`incoming`/`outgoing`), `language`, `brief` (why an outgoing call was placed), `provider`, `unverified` |
| `utterance` | a turn it takes as finished | `id` (rising), `text`, `interrupted` (said over a reply), `provisional`, `speaker` (who said it, on a shared line) |
| `hearing` | words so far in a turn still being spoken | `seq`, `text`, `speaking` (the assistant is mid-reply) |
| `settled` | a provisional utterance's words are confirmed | `for` |
| `unheard` | the reply to an utterance was cut off or never played | `for` |

From the brain:

| type | meaning |
|---|---|
| `hello` | sent first; `screens: true` says it judges `hearing` messages |
| `say` | speak `text`; `for` is the utterance it answers (0: unprompted, or the opening) |
| `flush` | the reply to `for` is complete |
| `ack` / `ignore` | the utterance `for` is being answered / was not meant for the assistant |
| `verdict` | its judgement of hearing `seq`; `stop: true` means stop talking |
| `hangup` | end the call after what was said |

An integration that does its own turn-taking and interruption sends only
`start` and `utterance`, and reads only `say`, `flush` and `hangup`. Nothing
else is required of it.

## Two ways to connect

**It speaks the standard over a websocket.** It connects to the brain URL
(`ws://127.0.0.1:<webhooks.port>/voice`, loopback only) once per call and
exchanges the messages as JSON text frames. This is what wacli does.

**It has a transport of its own** (a provider's socket with its own message
format, or an HTTP request per turn). Its package implements `voice.Line`:

```go
type Line interface {
    Read(ctx context.Context) (Message, error) // the next message from the call
    Write(ctx context.Context, m Message) error
    Close()
}
```

translating the provider's messages to and from the standard, and hands each
call's line to `Setup.Converse`, which holds the conversation with this
instance's brain until the call ends.

## Adding an integration

1. A package that registers its kind from `init`:

   ```go
   func init() {
       voice.RegisterKind("example", func(s voice.Setup) (voice.Provider, error) {
           return &provider{name: s.Name, settings: s.Settings, converse: s.Converse}, nil
       })
   }
   ```

   `voice.Provider` is `Name()` and `Place(ctx, to, opts)`: placing a call,
   with `opts.Brief` carried to the call's `start` so the brain opens with why
   it is calling.

2. If the provider's service calls back (webhooks, a socket per call), the
   provider also implements `voice.Mounter`. Its routes are served under
   `/voice/<name>/` on the webhook listener. Each route checks its caller's
   signature itself. Making that listener reachable from outside this machine
   is the operator's decision and is not done by an integration.

3. A blank import of the package in `cmd/karmax`, and an entry in
   `karmax.yaml`:

   ```yaml
   voice:
     providers:
       - name: whatsapp      # the first listed is the default
         kind: wacli
       - name: phone
         kind: example
         settings:
           account_env: EXAMPLE_ACCOUNT   # a secret is named by its env var
   ```

   With no `voice.providers` there is one integration: `whatsapp`, kind
   `wacli`. `call.start` takes `provider` to choose; omitted, the default.

Nothing in the conversation loop, the brain or the call tools changes.

## A telephone line (`phoneline`)

A telephone line is held by two processes outside KARMAX. A *line daemon*
registers with the carrier, places and answers calls, and carries their
audio. A *voice server* gives each of those calls the conversation a WhatsApp
call gets (transcription, synthesis, turn-taking) and speaks the standard to
the brain over the websocket, naming the integration as `provider` on
`start`. KARMAX's part is one request, to ask the daemon to ring somebody:

```
POST <api_url>/calls   {"to", "peer", "peer_name", "brief", "language", "voice", "ring_for_seconds"}
```

```yaml
voice:
  providers:
    - name: phone
      kind: phoneline
      settings:
        api_url: http://127.0.0.1:9093   # the line daemon
        country_code: "1"                # of numbers written without one
        # contacts_url: where names are looked up; default the WhatsApp bridge, "" for none
    - name: whatsapp
      kind: wacli
```

A line dials numbers and nothing else, so `to` becomes one: a number is used
as written, a chat address that carries a number gives it up, and a name is
looked up among the instance's contacts. Whoever has no number (a group, a
contact known only by a private id) is refused with the reason, and the line
is never asked to dial a guess. `peer` is the person's chat address, so the
brain knows them as the same person by telephone as by chat.

A call the line *placed* reached the number it dialled, so its peer is
vouched for. A call that came *in* shows only what the caller's network
claims: the daemon marks it `unverified`, and it is never the operator's.

`karmax call --to operator --brief "…"` rings through the default
integration, and `--provider` picks another.

## A Google Meet meeting (`gmeet`)

A meeting is held by a meet helper outside KARMAX (none ships with it): a browser extension in
the assistant's signed-in profile joins it, reads Meet's live captions and gives it a camera and a mic, and a local server speaks the
standard to the brain, one conversation per meeting, with `provider: gmeet` and `unverified: true`
on `start` (nobody in a meeting is the operator). Each `hearing` and `utterance` is
`"Speaker: words"`, with `speaker` set too. The server does its own barge-in (a caption from
someone else stops the reply at once, and it sends `unheard`), so it ignores `verdict`.

KARMAX's part, besides answering, is joining: `call.start --provider gmeet --to <meet link>` asks
the server to join (`POST <api_url>/meet/join`). In a meeting the brain answers only what is
addressed to it, has a `meet.chat` tool for links, a spend cap of its own, a conversation limit of
`max_call_minutes`, and when the meeting ends the orchestrator writes its notes from the transcript.

```yaml
voice:
  name: Ada                       # what the assistant calls itself (default KARMAX)
  providers:
    - name: gmeet
      kind: gmeet
      settings:
        api_url: http://127.0.0.1:8791
        budget_usd: "0.50"        # per meeting
        max_call_minutes: "180"
org:
  name: Acme                      # optional: "Ada (AI) from Acme here", and the notes' signature
  domain: example.com             # optional: the default for meet.domain
meet:
  auto_join: true                 # join internal invites from the calendar at their start
  domain: example.com             # only meetings whose organiser and guests are all here
  command: /usr/local/bin/meet-join   # the helper: <command> join <url> --event ...; auto-join is off without it
  name_aliases: [Aida, Ida]       # words live captions make of the name
```

On joining, the assistant says and posts a disclosure: that it is an AI, that it records and
transcribes the meeting, and how to make it leave. After the meeting the notes and transcript are
emailed, from the assistant's signed-in account in `meet.domain` (or `meet.account`), to the
participants in that domain; nobody outside it is sent them, and with no domain set nothing is
emailed.

## Who is on the line

`start.peer` is who the integration says the caller is. The brain treats the
caller as the operator only when the peer is the operator's own chat **and**
the integration vouches for it. WhatsApp authenticates its callers; a
telephone caller ID is whatever the caller set. An integration that cannot
vouch for its peers sets `unverified: true` on `start`, and such a caller is
never the operator, whatever number they show.

What a caller asks the assistant to pass on reaches the orchestrator labelled
with who asked, whether that is the operator, and what the call was for. It
is never presented as the operator's instruction unless it is.

## How it is with the operator

Two settings under `voice:` shape the operator's own calls and nobody else's:

    voice:
      persona: |
        Warm and quick. Call them by their first name. English only.
      greeting: "Hey, it's me. What do you need?"

`persona` is added to the call's instructions as a manner (it changes how
things are said, never what is true or what gets done), and `greeting`
replaces the opening line when they call in. A caller who is not the
operator, or whose line cannot vouch for them, gets neither.

## What it calls itself

    voice:
      name: Juno

One name, given to every caller: it is in the opening line ("Hello, this is
Juno. How can I help?" to anyone but the operator), in the call's
instructions, and among the names the listening judge knows the assistant is
called by. Without it the name is the one the integration gives its voice, and
without that, KARMAX.

## Stopping it only by name

    voice:
      name: Juno
      stop_on_name: true

On the operator's own calls, with a name set, nothing interrupts a reply but
that name. While the assistant talks the judge is asked one thing about what
it hears, whether the name was said (a transcriber's near miss counts); if the
judge cannot be reached, the name has to be plainly among the words. Anything
else said over a reply, and any noise, is let pass, and reaches the next turn
as talk that was overheard. Words said once the reply is over are a turn as on
any call.

The brain tells the integration so with `"steady": true` on `hello`. An
integration that honours it leaves the reply at full volume while a sound is
judged, and marks an `utterance` it took as finished while the reply was
still playing with `"speaking": true`, which is what lets the brain let that
turn go. One that knows neither field still gets name-only stop verdicts, but
a whole turn spoken over a reply ends it as before.

## Who is calling

A caller who is not the operator is looked up by their number before they
have said anything, and what is found goes into the call's context:

- the name the call came with, else the one the operator has the number saved
  under, else the messaging service's contact for exactly that number (a name
  the caller chose for themselves is said to be that);
- anything the service keeps on that contact besides a name;
- memory found by that name, marked as possibly about someone else of the
  name;
- the last few messages between that number and the operator.

The saved name is read from KARMAX's own store before the greeting; the rest
is fetched while the greeting plays, within three seconds, and is simply
absent if it does not arrive. The voice is told to use it as someone who
knows the caller would, never to recite it, and to say nothing from it the
caller would not already know. On a line that cannot vouch for its callers
it is told the number is who the caller presents as, not proof. A request
handed to the orchestrator names the caller the same way.

## Trying it

`cmd/voiceprobe` holds a text conversation with the running brain: it prints
the opening, then each reply with the time to its first words.

```sh
VOICEPROBE_PEER=15550100123@s.whatsapp.net VOICEPROBE_PEER_NAME=Probe \
  go run ./cmd/voiceprobe "What time is it?" "bye"

# an outgoing call with a purpose, the person saying hello over the opening
VOICEPROBE_BRIEF="Ask whether the review can go out today." \
  go run ./cmd/voiceprobe -over "Hello?" "Yes."
```
