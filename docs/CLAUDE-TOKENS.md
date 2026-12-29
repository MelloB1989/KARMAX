# Claude tokens: a person's own, kept by fleetd

fleetd can keep a Claude token for each person: one that they made with `claude setup-token` on a seat of the company's. Their own
devpod ([DEVPODS.md](DEVPODS.md)) then runs on it, before any account of the fleet. Without `claude_tokens` in `fleet.yaml`
nothing of this is there, and everything is as before.

```yaml
claude_tokens:
  required: false            # true: clients ask each person for a token
  orgs: []                   # the only organization ids whose tokens are taken; empty: any Claude account's
  pool: false                # true: clients tell people that their token does shared work too
  pool_min_left_5h: 50       # percent
  pool_min_left_week: 40     # percent
  owner_quiet: 30m
```

- `required` decides whether a client asks, not whether a token may be given: with the section there, anybody may give one.
- `orgs` is what tells the company's accounts from private ones. fleetd compares the organization id that Anthropic answers with, when
  a token is given and at each later check. Name it, or a private account's token is taken too: `fleetd -check` warns when
  `required` is true and `orgs` is empty. A change of `orgs` counts at once for the tokens that are there. When it is set and
  Anthropic's answer names no organization, a new token is not taken.
- With the section taken out, no token is used any more; those that are kept stay until an admin removes them.

# The routes

A person is who the tailnet says is behind the address. A name in a body is not read.

| Route | Who | Answer |
|---|---|---|
| `GET /v1/claude-tokens/me` | the person: an admin, or a member of a group | their token |
| `PUT /v1/claude-tokens/me` | the same | their token; it takes the place of the one before |
| `GET /v1/claude-tokens` | admins | `{"tokens": [...], "orgs_checked": true}`, each token with `pool_told` |
| `DELETE /v1/claude-tokens/{login}` | admins | `{"ok": true}` |

`PUT` takes `{"value": "<token>", "account": "asha@example.com", "pool_told": false}`, at most 4 KiB. `account` is what the person's
client says of itself; it is shown, and proves nothing. `pool_told` says that the person was told that the token does shared work too.

A token is `{"login", "state", "saved_at", "last_good_at", "expires_at", "account"}`; a person without one has a login and the
state `needed` alone. `expires_at` is 365 days after it was given. The states:

| State | |
|---|---|
| `needed` | there is none; or `pool` is on and the person was not told (`pool_told`): then the times and the account are there, and the token goes on serving their own devpod |
| `ok` | |
| `ending` | it ends in 30 days or less |
| `refused` | Anthropic takes it no more, or its organization is not in `orgs` |
| `ended` | |

`GET /v1/whoami` has the state as `claude_token` when `required` is true, and `claude_pool: true` when `pool` is on. fleetd sends
nobody a message about any of this.

Refusals have a text in `error` and, where a client must know them apart, a word in `code`:

| | `code` | |
|---|---|---|
| 400 | `bad_token` | not a setup token, or a body that cannot be read |
| 403 | `wrong_account` | an account of another organization |
| 403 | `not_you` | a machine that is shared or tagged, or fleetd's own |
| 403 | | anybody else who may not: a guest, an agent, a web page |
| 404 | `no_token` | `DELETE`: there is none under that name |
| 404 | | `me`: `fleet.yaml` has no `claude_tokens` |
| 422 | `refused` | Anthropic refused it |
| 429 | | more than 6 tries in 10 minutes; `Retry-After` says how long |
| 502 | `claude_away` | Anthropic could not be asked, or did not say |
| 503 | | the vault or the ledger cannot be used now |

# How a token is kept and used

- `PUT` asks Anthropic first, with the request that reads an account's windows (one token of Haiku), and keeps nothing unless all is well.
- It is sealed by the key of the secrets, in a table of its own. It is no secret of `fleetctl secret`: no grant, route or command
  gives it out, to admins neither. Each use is filed in the ledger before the token is opened (`claude_token_uses`: when, whose, for
  which task, what for). In messages and logs it is blanked, as `[secret:claude-token]`.
- fleetd checks each token every 6 hours, and at once when a turn failed on it. It is `refused` when two checks in a row, a minute
  or more apart, are refused; no answer changes nothing. A refused one is checked every 10 minutes for a day, then every 6 hours, so one that is taken again is `ok` again.
- A devpod with its person's token is no part of `per_account`, and never waits for an account of the fleet. When the token's limit
  is reached, or it is refused or ended, the devpod goes on with an account of the fleet, as it does when one of those runs out,
  and goes back to the token when that can be used again (after a limit: tried again half an hour later).
- A new token is used from the devpod's next turn.
- `DELETE` ends all use at once: the token is gone from the ledger, and a devpod that had it is destroyed, with the files in it. When
  its machine does not answer, that is done as soon as it does.

- What runs in a devpod can read the login in it, so only its owner writes in its chats ([DEVPODS.md](DEVPODS.md)).
  What somebody else wrote before a chat had a devpod, and that still waits, is not run: the chat says so. A devpod from before
  that rule may have what somebody else left in it: end those that run (`fleetctl devpods end`) before you set `claude_tokens`.

**What it does not do.** A person can read their own token in their devpod. Who runs fleetd or the devpods' machine can get at it too. A token that was removed or replaced is still good at Anthropic until its owner deletes it at claude.ai, and fleetd no longer
knows it, so it is not blanked any more.

**Before you go back to a fleetd without this,** see whose tokens there are with `GET /v1/claude-tokens` and `DELETE` each, from an
admin's own computer: that also ends the devpods that have one. The older fleetd does not blank these values in messages and logs, has no
route to remove them, and leaves them in the devpods that have them. `GET /v1/devpods` must then show no `account` that begins with
`person:`; end those that do first. The sealed values of tokens that were not deleted stay in the ledger.

# A token as the login of an agent

An admin can make a person's token the fixed login of one agent, a new one or in place of the login that one has:

```sh
fleetctl claude-tokens                              # whose there are, their states, and which agent has which
fleetctl claude-tokens use asha@example.com agent-03
fleetctl render && fleetctl up                      # on fleetd's machine: from then on agent-03 logs in with it
fleetctl claude-tokens free asha@example.com        # agent-03 has its own token_env again, after the next render and up
```

`claude-tokens` is for an admin's own computer, not fleetd's machine, as the other routes for admins are: `PUT /v1/claude-tokens/{login}/agent` with
`{"agent": "agent-03"}`, and `DELETE` on the same, both answer `{"ok": true, "agent": "agent-03"}`. In `GET /v1/claude-tokens` a token has
`agent`, and `agent_waits: true` while that agent's last render does not have it. `up` refuses until a render was made after such a change.

- One token serves one agent, and one agent has one token. fleetd compares the token itself, not the name it is stored under, with what every
  other agent and the orchestrator were given, were rendered with, or have in the env file. Its owner's devpod may use it at the same time.
- Only the token of a person who was told goes to an agent (`pool_told`, so `pool: true` while people give theirs), and only one in state
  `ok` or `ending` and of an organization in `orgs`.
- The agent must have an account to itself in `fleet.yaml` (`account`, by default its name), for its windows are kept by the account. A
  sandbox gets none. A new agent is in `fleet.yaml` first, and fleetd is restarted for it as always.
- What works on that agent can read its login, as with every agent: whoever gives it tasks could have it read the token.
- No devpod of another person gets the login of such an agent.
- fleetd writes the value to `claude-logins/<agent>` in its state folder, 0600, for the render, which puts it into the agent's env file as it
  does every login. A command, a message or a log never has it. A backup of the state folder has these files.
- A token that is replaced: the agent gets the new one with the next render and up. One that is removed, or whose owner gives a new one
  without being told, is taken from the agent, which then logs in with its own `token_env`. fleetd tells the admin who gave it, and
  the one who removed it, with the name of the agent. **A token that is taken away ends at once in its owner's devpod, and on an agent at the
  next `render` and `up`:** `DELETE` does not end it there.
- An agent whose token is taken away and that has no `token_env` of its own shows as signed out at once and gets no new tasks; a task that
  runs on it goes on. `render` leaves it out, with a line that says so, and renders all others as before; `up` leaves its container and its
  volumes as they are, **with the old token in it** until you remove the container or give the agent a login and run `render` and `up`. An
  agent that never had a person's token must have its `token_env`, as before, or the render fails.
- When Anthropic refuses the token, the agent is signed out as with any login that is dead.

# Shared work

`pool: true` has clients tell each person that their token does shared work too, and ask those again who were not told. It gives nothing to
an agent by itself. `pool_min_left_5h`, `pool_min_left_week` and `owner_quiet` are checked when `fleet.yaml` is read, and nothing uses them.
