# Who KARMAX takes commands from

KARMAX obeys the operator and nobody else. From this version, a message counts as the operator's only when its channel
can show who sent it, and an install with no operator set has none: only the app can give commands. Check the settings
below **before** you upgrade, or your own messages stop being commands.

## Before you upgrade

1. `WHATSAPP_WEBHOOK_SECRET` is set, and is the same as the wacli webhook's `--secret`.
2. `WHATSAPP_OPERATOR_CHATS` lists your own number, a private chat, first. The channel's `target_chat` is one of them.
3. Every other channel you give commands from has `operator_chats`, private chats only. A webhook channel also has
   `inbound_token`, and `target_chat` if you want alerts there (see "Where alerts go").
4. If WhatsApp posts were ever unsigned, somebody may have taught KARMAX their id as yours. Run
   `karmax people aliases`, and `karmax people forget-alias <id>` for each one that is not yours, then restart. (These
   commands come with this version, so do it right after the upgrade.)

## What to set

**WhatsApp** (the daemon's environment):

```sh
WHATSAPP_OPERATOR_CHATS=15550001111        # your own number, never a group; several are comma-separated
WHATSAPP_WEBHOOK_SECRET=<a long random string>
```

Give the wacli webhook the same string as its `--secret`. If only one side has it, no message of yours is a command. If
`WHATSAPP_OPERATOR_CHATS` is unset, the WhatsApp channel's `target_chat` is used.

**Slack and webhook channels** (`karmax.yaml`): name your own chat on each channel you give commands from.

```yaml
comms:
  channels:
    - id: work-slack
      type: slack
      agent_id: assistant
      settings:
        operator_chats: "D0123456789"      # your direct chat with the bot
    - id: team-bridge
      type: webhook
      agent_id: assistant
      settings:
        inbound_token: "<a long random string>"   # without it, no post is taken as yours
        operator_chats: "ram-direct"
```

Name direct chats only: everybody who writes in a named chat counts as you, unless `KARMAX_PEOPLE=on`.

**Or go by the sender.** With `KARMAX_PEOPLE=on`, your account counts in every chat and nobody else's does. In a group,
what you write is a command only when it speaks to KARMAX. Set yourself first, once for each channel.
`KARMAX_PEOPLE=shadow` changes no answer and links nobody; it only logs where the answer would differ.

```sh
karmax people set-operator whatsapp 15550001111 --name Ram
karmax people set-operator slack U0123456789
karmax people set-operator gchat users/100 --account team-bridge   # the channel's id: no other channel's token counts
```

The webhook secret and `inbound_token` are needed in this mode too. KARMAX may ask whether an id belongs to somebody
(`karmax people proposals`): only you can confirm it, by telling KARMAX "confirm <key>" in the app or in your own chat.
`karmax people left <person> --on 2026-12-01` takes every role from somebody from that day.

## Where alerts go

What is meant for you alone (alerts, escalations) goes only to a private chat.

- **WhatsApp**: the first of `WHATSAPP_OPERATOR_CHATS` whose id is a person's (a number or `@lid`), `target_chat` first
  if it is one of them. Never a group.
- **Slack**: the first direct chat (`D…`) or user id in `operator_chats`, or the chat named in `target_chat`.
- **Any other channel**, webhook channels included: only the chat named in the channel's `target_chat`, never one from
  `operator_chats`. The id does not show whether a chat is private, so **naming it is your statement that it is
  private: everybody in that chat reads the alerts.** It gives nobody the right to command KARMAX.

```yaml
      settings:
        target_chat: "spaces/AAAA"         # my private chat with KARMAX
```

Before this version such an alert went to whichever chat wrote last. **Without `target_chat` there are now none on that
channel**: the start log says so, and so does one notice in the app. If the platform shows that the named chat is a
group (Google Chat says so with each message), it stops getting alerts, with a notice. `karmax doctor` lists where each
channel's alerts go.

## How to check

- **The daemon's start log** is the only place that shows the WhatsApp secret and the operator chats. Look for
  `whatsapp channel started (webhook consumer)` with `hmac` true, `operator identity resolved` with `operator_chats` at
  least 1 (WhatsApp chats only), and none of the warnings below.
- **`karmax status`** lists webhook channels without a token under `channels set up unsafely`. It does not show a
  missing WhatsApp secret or missing operator chats.
- **`karmax people list`** shows who has the role `operator`, and `karmax people show <person>` their accounts. It does
  not show chats that come from the settings.
- **In the app**, once for each problem: a notice that messages from a channel are no longer taken as yours, why, and
  how to fix it.
- Then send KARMAX a message from your own chat on each channel.

## Warnings at start

| Log line begins | Do |
|---|---|
| `no operator chat is configured, so KARMAX takes commands from nobody but the app` | set `WHATSAPP_OPERATOR_CHATS` or `operator_chats` |
| `WHATSAPP_WEBHOOK_SECRET is not set, so anybody who can reach the WhatsApp webhook could write as you` | set the secret on both sides |
| `this channel gets no alerts, because no chat is named for them` | set `target_chat` to a private chat of yours |
| `the chat named for alerts is a group` | name a private one in `target_chat` |
| `webhook channel has no inbound_token` | set `inbound_token` |
| `none of WHATSAPP_OPERATOR_CHATS is known to be a private chat` | add your own number; until then what is meant for you alone is not sent on WhatsApp |
| `identity: a WhatsApp id learned as the operator's, not configured` | if it is not yours, `karmax people forget-alias <id>` and restart |
| `KARMAX_PEOPLE=on, but no operator is set` (an error: KARMAX does not start) | `karmax people set-operator` |

The first appears only when **no** channel has an operator chat. A Slack channel without `operator_chats` beside a
WhatsApp that has one gives no warning.
