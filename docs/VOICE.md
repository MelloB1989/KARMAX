# Voice: calls, and the integrations that carry them

KARMAX decides what a call says. It never touches audio. An *integration*
holds the call (the ring, the media, transcription, synthesis, turn-taking)
and crosses into KARMAX with text: what the caller said, and what to say
back. That boundary is `internal/voice`, and it is the same for every
integration, so the brain that answers a WhatsApp call answers any other.

Today there is one integration: WhatsApp calling through wacli. This page is
what the next one (a telephony provider, a hosted voice agent) plugs into.

## The conversation standard

One call is one conversation: a stream of `voice.Message` values each way.

From the integration:

| type | when | fields |
|---|---|---|
| `start` | once, first | `call_id`, `peer`, `peer_name`, `direction` (`incoming`/`outgoing`), `language`, `brief` (why an outgoing call was placed), `provider`, `unverified` |
| `utterance` | a turn it takes as finished | `id` (rising), `text`, `interrupted` (said over a reply), `provisional` |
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
