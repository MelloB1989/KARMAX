# Conversations: one Claude Code session per conversation

Every person or thread the orchestrator talks with gets its own Claude Code
session, on every channel, through one rule in core. The router and the
agent never switch on the channel. They ask the event which conversation it
belongs to, and route the turn to that conversation's session.

Before this, every agent turn went to one session, `agent:<id>`, whoever it
was for. Unrelated chats shared one context and polluted it, each chat
waited behind the others, and when that session idled out or was cut over,
the agent could greet someone it had been talking to minutes before.

## The identity: `bus.Conversation`

```go
type Conversation struct {
    Channel string // "gchat", "gmail", "github", "whatsapp", "slack", "call", ...
    ID      string // the conversation within the channel, per account
    Person  string // who wrote this message (informational, not keyed)
}
```

It travels in the event payload field `conversation`
(`bus.PayloadConversation`). It is set with `bus.WithConversation(evt, c)` and
read with `bus.ConversationOf(evt)`. Reading works both in process and after
the event log's JSON round trip, which is how parked and interrupted turns
come back. `Conversation.Key()` is `conv:<channel>:<id>`. It is stable across
restarts. An id that is long or has unusual characters is shortened, with a
hash of the whole id appended.

An event without a conversation (a scheduled job, a loop's ask, an alarm, a
webhook) belongs to none, and keeps the agent's own session, `agent:<id>`.

## Who sets it: one place per emitter

| Emitter | Where | Conversation id |
|---|---|---|
| Every comms channel (WhatsApp, Slack app, webhook chat, ...) | `comms.MessageConversation`, in `comms.Manager` | `<karmax channel id>/<chat id>`; channel = the message's channel type |
| Google Chat | `gchat.Conversation` | `<account>/<space>` for a DM or group chat; `<account>/<thread>` in a space (each thread is its own) |
| Gmail | `gmail.Conversation` | `<account>/<thread id>` |
| GitHub | `github.Conversation` | `<owner/repo>#<number>`, the same whichever account was notified; `<repo>/thread/<id>` for a notification about no numbered item |
| Google Calendar | `gcal.Conversation` | `<account>/<event id>` |
| Slack (source) | `slack.Conversation` | `<workspace>/<channel>` for a DM; `<workspace>/<channel>/<thread ts>` in a channel |
| Calls and meetings | the voice delegate in `runtime/voicehost.go` | channel `call`, the call id |
| A background delegation's result | `agent.ConversationKeyOf` | the conversation of the session that started it (`origin_session`) |

A source sets `sources.Event.Conversation`, and `BusEvent` carries it. The app
chat (`/api/chat/stream`) already has one session per conversation, keyed
`chat:<conversation id>`. Workflows that call `harness.send` with their own
keys (for example `chat:<jid>` for monitored WhatsApp chats) keep those
keys: this does not change them.

## How sessions are keyed

`agent.ConversationKeyOf(evt)` gives the conversation key. The agent passes
it with the turn's call (`agent.WithConversationKey`). The harness brain
sends the turn to

```
agent:<agent id>:conv:<channel>:<id>
```

(`agent.ConversationSessionKey`, `agent.SplitConversationSessionKey`). A
conversation's session has everything the agent's own session has:

- the same kind, model and effort;
- the same system prompt (`--append-system-prompt`), persona, skills, MCP
  servers and guard;
- the same working directory (`harness.Supervisor.WorkdirFor("agent:<id>")`),
  so project files and transcripts sit in one place.

Per-turn context is still injected on every turn: the clock, retrieved
memory, guidance, the screen's verdict and recent actions.

Any `Agent.ChatDetailed` caller can put a turn in a conversation with
`agent.WithConversationKey(ctx, key)`, as the voice delegate does.

## Ordering and parallelism

The agent's mailbox orders turns per conversation (`mailbox.conversationKey`
uses the conversation first). Two messages in one conversation are answered
in order. Two conversations run side by side, up to the cap below.

## Resume, persistence and recaps

- The mapping from conversation to Claude Code session id is the daemon's
  `harness_sessions` table, keyed by the session key. It survives restarts.
  Nothing else is needed.
- A conversation's session closed by idling out, the cap, a deploy or a crash
  is **resumed** (`--resume <id>`) by its next message, so its history comes
  back.
- If the CLI cannot resume because the transcript is gone ("No conversation
  found"), the supervisor starts the conversation over once under a new id.
  It also starts over past the kind's `max_turns`. In both cases the first
  turn carries a **recap** (`harness.Options.OnFresh`): the conversation's
  last exchanges, oldest first, shortened. The runtime keeps the recap in the
  store's KV (`harness-conversation-recap`, the last 8 exchanges, 30 days) as
  turns complete.

## Limits

```yaml
harness:
  conversations:
    enabled: true   # default; false: every turn shares agent:<id>
    max_live: 4     # conversation sessions running, and conversation turns in flight
    idle: 30m       # close a quiet conversation's session; empty: the agent kind's idle
```

- **Turns in flight.** At most `max_live` conversation turns run at once. A
  turn waits for a slot, bounded by its own deadline. A turn that runs out of
  time waiting is not sent (`harness.ErrTurnNotSent`). It is not an outage:
  in exclusive mode it is parked and retried.
- **Sessions running.** Opening a session for a new conversation at the cap
  closes the least recently used idle one (`Supervisor.MakeRoom`). The closed
  session stays resumable. The cap is soft: a session mid-turn is never cut
  off. The global `harness.max_live` still applies to every session.
- **Idle.** `harness.conversations.idle` sets `Supervisor`'s `KeyIdle` for
  `agent:<id>:conv:`. Closing is cheap because resuming brings the history
  back.

`GET /api/busy` reports `conversations`, the conversation sessions running.
`karmax session` lists them with every other session.

## Background work and late replies

A session's process gets `KARMAX_HARNESS_SESSION=<its key>`. The `karmax`
CLI sends it as `X-Karmax-Harness-Session` on tool calls, and the API puts it
in the call's context (`tools.CallerSession`). A background `claude_code.call`
journals it, and announces it as `delegation.completed`'s `origin_session`.
That event's turn then runs in the conversation that asked for the work, in
that conversation's order.

The rest of a turn that finishes after its caller gave up (late reply) goes
back to its event as before. A background turn on a conversation's session is
reported through its agent (`agentOfSession`).

## Adding a channel

1. Where the channel turns an inbound message into an event, set its
   conversation once. For a source, set `sources.Event.Conversation`. For
   anything else, wrap the event in `bus.WithConversation`. For a comms
   channel, do nothing: `comms.Manager` already does it.
2. Choose the id so that one conversation always gives the same id, and two
   conversations never share one. Include the receiving account when the
   channel can serve several accounts.
3. Add a constructor test asserting `bus.ConversationOf` on its event.
   `TestEveryMessageSourceSetsAConversation` (`internal/sources`) parses
   `internal/` and fails for any function that builds a `sources.Event` or a
   `comms.message` without a conversation. The only exceptions are listed
   non-message events.

## Not covered

- A Google Chat space's threading mode is not known to the source. Every
  space is keyed per thread, so a new top-level message in an inline-threaded
  space starts a new conversation.
- The recap is KARMAX's own record of the exchanges. It does not re-read the
  channel's history from the source.
- Resuming against a real Claude Code CLI depends on its transcript store
  (`~/.claude/projects/<workdir>/`). Moving the sessions' root loses the
  transcripts; the recap then covers the gap.
