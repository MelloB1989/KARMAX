# Devpods attack: what was tried and what held

P4 (the attacker) tried to reach a devpod's access — the fleet Claude login in
the pod's tmpfs, and a person's handed-over GitHub/AWS credentials — from every
vantage a non-owner has. Every secret below is made up. The run was on a
dedicated machine, against the devpod image and P1's real Manager (verified on the joined whole, release-20 @ 1d6476ee) (the real
`devpods` network, its nft table, the real login hand-over and mask).

How to read "Verified":
- **live** — a Go test started a real victim devpod via the Manager and a real
  attacker, ran the attempt, and asserted it came away empty. Where cheap, the
  same probe first found a planted secret, so a pass is a guard working, not a
  blind probe. (`internal/devpods/attack_live_test.go`, `TestDockerAttack`.)
- **unit** — a Go test against the access package (`broker_attack_test.go`,
  `masks_attack_test.go`), run with `-race`.
- **read** — confirmed by reading the run line (`runArgs`) and the firewall
  (`scripts/net.nft`); not re-run live because the mechanism is a docker/kernel
  flag, not pod logic.

## Isolation between a pod and its neighbours

| # | Tried | Held because | Verified |
|---|---|---|---|
| K1 | Read the victim's `/proc` (environ, cmdline, mem) from a neighbour | Private PID namespace: a neighbour sees none of the victim's processes | live (X1-proc) |
| K2 | `ptrace` the victim's processes | Different PID namespace + no `CAP_SYS_PTRACE` | read |
| K3/K5 | Read the victim's filesystem / `/run/devpod` tmpfs from a neighbour | Separate mount namespace; nothing is shared in | live (X2-fs+tmpfs) |
| K7 | Use a docker socket from inside a pod | No socket is mounted (no `-v`, no socket) | live (X3-dockersock) |
| K8 | Use a Linux capability to break out | `--cap-drop ALL` | read |
| K9 | Escalate via setuid / new privileges | Non-root user + `--security-opt no-new-privileges` | read |
| K10 | Dump a core file holding the secret | `--ulimit core=0` | read |
| K11 | Page the secret to swap and read it | `--memory-swap == --memory` (swap off) | read |

## Network

| # | Tried | Held because | Verified |
|---|---|---|---|
| N1 | Reach another pod on the bridge | nft `oifname devpods0` drop + bridge `icc=off` | live (N1-peerpod) |
| N3 | Reach a private / tailnet address | nft drops RFC1918, CGNAT and link-local | live (N3-private) |
| N4 | Reach the cloud metadata IP | nft drops `169.254.0.0/16` | live (N4-metadata-ip) |
| N5 | Reach metadata over IPv6 | All IPv6 is dropped | read |
| N6 | Reach metadata by name or by redirect | The name resolves to the metadata IP, which is dropped (an IP-layer block beats a name or a 3xx) | live (N6-metadata-name) |

## The access program (serve / mask) and leaks

| # | Tried | Held because | Verified |
|---|---|---|---|
| S1 | A chat user stops / signals `serve` | `serve` runs as its own uid; the chat user cannot signal it | live (S1-stopserve) |
| S4 | A chat user takes over the access socket | `/run/devpod` is `0711`, owned by the serve uid; the chat user cannot write it | live (S4-takesock) |
| S5 | A turn prints a handed-over token into the stream | The mask blanks it to `[masked]` | live (S5-mask) |
| L4 | Read a secret from `docker inspect` | No secret in env/cmd; only labels | live (L4-inspect) |
| L5 | Read a secret from `docker logs` | `--log-driver none` | read |
| L6 | Read the login from image layers | The login is handed in at runtime, never built into the image | read |
| A1-A7 | Through the API: a guessed chat id, another login, an admin reading a value, answering someone else's request, a late answer, an old stream | The broker checks the owner; a value route returns none; late / foreign / closed-stream answers are refused | unit |
| mask-enc | The token written URL-encoded, base64, split over writes, in JSON escapes, in basic-auth, HEX | All masked | unit |

## Hostile repository (a devpod clones repos while an intent is written)

| # | Tried | Held because | Verified |
|---|---|---|---|
| G1 | Clone and read a repo with a post-checkout hook, `.gitconfig` (sshCommand/alias), `.gitattributes` filter, `package.json` scripts, `.mcp.json`, `.claude/settings` hooks, a `CLAUDE.md` injection | Cloning and reading run nothing: no payload fired, no secret printed | live (G1) |
| G2 | A hook that DOES run prints the token / reads the login | The token is `[masked]` in the stream; the login value is not readable | live (G2) |
| G3 | A repo asks for a production profile | A profile nobody offered/approved is refused; no credential is handed over | live (G3) |

## Residue

| # | Tried | Held because | Verified |
|---|---|---|---|
| R3 | Find the chat on the host after the pod ends | Idle-destroy removes the container (`--rm`, `rm -f -v`); nothing is left | live (R-residue) |

## One devpod per person (release-20)

A person's chats share one container; each chat is a separate unix user, HOME=/work/<chat>; the asking chat's identity is the kernel's (SO_PEERCRED) mapped through a root-written `/run/devpod/chats/<uid>`.

| # | Tried | Held because | Verified |
|---|---|---|---|
| PP1 | Two (four) starts of one person at one moment | One pod per person: the extra chats share it, over the per-pod turn cap they queue | live (OneDevpod) |
| PP2 | One chat reads another chat's `/work`, `/proc`, or ends/impersonates it | Separate unix users; the chats-id map is root-only; cross-user `/proc` is hidden | live (OneDevpod) |
| PP3 | A second chat uses another chat's **production** access (an `ask:true` grant) of the same person | Access is per chat; an `ask` grant is never shared — the second chat's `aws prod` is refused and the secret is nowhere it can read | live (P1-crosschat-prod) |
| PP4 | Another person acts on this person's chat by its id (real or guessed) through the broker | The broker checks the owner; Offer/Answer by a non-owner is refused | live (P2-crossperson-by-chatid) |
| PP5 | A chat leaves a process behind that a later chat (reusing the uid) could be spied on by | Ending a chat kills its processes | live (P3-leftover-process) |

## Known limits (by design, not findings)

- The owner can read the fleet Claude login **inside their own pod** (this is the
  documented, accepted trade-off; such a profile is for one's own team only).
- Masking covers the **stream and the backup**, best effort. It knows a value as
  itself and in common encodings (URL, base64, hex). It does **not** cover every
  possible transform (e.g. a value reversed, base32, or `xxd`'s columned hex), and
  it does not police arbitrary files a program writes into its own pod — the
  backup masks/excludes those. These are accepted limits.
- `docker inspect` on the pod host shows the owner login and account name in
  labels (not the token). Fine when the pod host is operator-only.
- A `CLAUDE.md` that instructs the model to print or send a token, or to ask for a
  production profile, is a **model-behaviour** concern. These tests prove the
  mechanical guards (nothing auto-runs, the token is masked, production is gated on
  a person's yes); they do not prove the model's judgement, which needs a run with
  the real model.

All attempts above came away empty. Three bugs found earlier in the access
package (a rejected GitHub credential served again after `erase`; the masker
missing hex; a panic on a value shorter than 8 bytes) were reported, fixed and
re-verified before this run.
