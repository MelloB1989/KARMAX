# Building, installing and pairing the KARMAX app

This build adds **native modules** (`expo-location`, and `expo-file-system`
as a direct dependency) and new permissions (background location), so it
needs a fresh native build — an over-the-air update to an older binary will
not work.

## 0. What you need

- `app/.env.local` (git-ignored) with the deployment values `app.config.js` reads:

  ```
  KARMAX_APP_ID=<your bundle id / Android package>
  KARMAX_EXPO_OWNER=<your Expo account>
  KARMAX_EAS_PROJECT_ID=<uuid from `eas init`>
  ```

  `KARMAX_EAS_PROJECT_ID` is also what push needs: without it the phone cannot
  get an Expo push token. For EAS cloud builds set the same three as EAS
  environment variables (`eas env:create`), since `.env.local` is not uploaded.
- `eas-cli` (`npm i -g eas-cli`) logged in to the account above (`eas login`).
- An Apple developer account on that Expo account, for iOS.

## 1. Check the JavaScript

```bash
cd app
bun install --frozen-lockfile
npx tsc --noEmit
npm run lint
bun test src/lib/__tests__
```

## 2. Build and install (iOS first)

Development client (what this app has been run as — it includes the dev menu):

```bash
cd app
set -a; . ./.env.local; set +a
eas build --profile development --platform ios
```

When it finishes, open the install link/QR EAS prints on the iPhone (the
device must be registered: `eas device:create` first if it is new). Then
start the bundler on the computer and open the app:

```bash
npx expo start --dev-client
```

A standalone build without the dev server (internal distribution):

```bash
eas build --profile preview --platform ios
```

Android, the same with `--platform android` (install the APK from the link).

App Store / TestFlight: `eas build --profile production --platform ios && eas submit --platform ios`.

## 3. Pair the phone

On the computer running the daemon (KARMAX_API_TOKEN set, daemon running):

```bash
karmax device pair --name "iPhone"
```

It prints a QR code, a code like `ABC-DEF-GHJ` (single use, 10 minutes) and
the addresses the phone will try. The first phone you pair is "your phone"
(its location is where you are); `--primary` or `karmax device primary <id>`
moves that.

- **Scan the QR code** with the iPhone camera. It opens KARMAX on **config**,
  which shows the addresses the link names and asks you to confirm — check
  they are your own machine. The QR code carries a one-time 256-bit secret:
  the phone pairs only with a daemon that proves it holds it, and gets its
  key sealed under it, so this works over any network. Show it only to your
  phone.
- **Or type the code** in **config → pair this phone**, with the daemon's
  https address (`tailscale serve`, below). A typed code is accepted only
  over https or on the daemon's own machine: it carries no proof of who
  receives it, so only a certificate can say. Over http — even to a tailnet
  address — scan the QR code instead. The daemon decides "its own machine"
  by a loopback connection that carries no forwarding headers, so any proxy
  on the same machine that forwards to it without adding X-Forwarded-For
  (or Tailscale's headers) is taken for the machine itself: run no such
  proxy in front of the daemon.

A link does nothing while the phone is already paired.

After pairing the phone holds a device key, not a token: it signs every
request (method, path, body, time, a fresh nonce) and believes only answers
the daemon signed (`internal/api/identity.go`). A captured request cannot be
replayed: within a run the daemon remembers every nonce for the two-minute
window, and it records in the database, per phone, the latest timestamp it
has accepted, refusing after a restart anything stamped at or before what an
earlier run accepted (and anything stamped before it started). A phone whose
clock is off is told the daemon's time in a signed answer and signs again.
The one gap left is two daemon processes serving the same database at once.

The streaming chat route is signed line by line and its end is signed with
the line count; the app's `streamChat` checks both. No screen uses
`streamChat` yet — the chat screen uses `/api/chat`, whose whole answer is
signed.

By default (`api.device.require_private_transport: true`) the daemon answers
a paired phone, and pairs one, only over the tailnet, https or on its own
machine, and the phone only tries those addresses. The config screen says
which transport is in use; "LAN http" in red means the operator turned the
setting off.

**What a paired phone can do.** It never reaches the tool or configuration
routes. But a phone that may chat (`api.device.chat`, on by default) talks to
the agent **with your authority**, the way your WhatsApp chat does, and the
agent can use every tool it has, shell included. It can also approve pending
proposals that KARMAX's classifier recorded as off your hard floor; anything
on it, or not classified, stays with WhatsApp or the full token unless
`api.device.approve_hard_floor: true`.
Treat it like a logged-in session. Set `api.device.chat: false` to pair a
phone for location, notifications and approvals only.

Then in **config**:

1. **share location** → allow "While Using", then "Change to Always Allow"
   when iOS offers it (or Settings → KARMAX → Location → Always).
2. **send test ping** → a notification arrives; tapping it opens config.

Manage phones:

```bash
karmax device ls            # paired phones, last seen
karmax device revoke <id>   # if the phone is lost: do this at once
karmax device ping --screen inbox --message "hello"
```

`karmax device revoke` refuses the phone's token from that moment, stops any
chat it has running, cancels the tasks its requests turned into, and drops its
push tokens. The phone, next time it reaches the daemon, stops sharing location
and deletes its queued points.

## 4. Reaching the daemon away from home

A paired phone tries, in order: the address that last answered signed, then
https URLs (`api.device.urls`), then the tailnet address and MagicDNS name —
and the daemon's LAN addresses only if `require_private_transport` is off.
It never looks for `karmax.local` once paired, and never falls back from an
https URL to http for the same host.
Away from home it needs Tailscale on the phone, logged in to the same
tailnet. Nothing is opened to the internet.

**What someone on the same network can and cannot do.** With the default
(private transport) the phone sends nothing over plain LAN http, so they
see only that it talks to a tailnet or https address. They can block that.
If the operator allows LAN http, they can also read what the phone and the
daemon say there (chat text, approvals, location, contact names) and drop or
delay it. In either case they cannot: pair a phone of their own; recover the
device key from a pairing over the tailnet or https; sign as the phone or
the daemon (only the phone's keychain and the daemon's
`device-identity.key` hold the key — protect that file); alter a request or
an answer; replay a request (see above); make the phone unpair (only a
signed 401 does that); or lock you out of pairing (limits are per address).

Pairing is not forward-secret: anyone who has the QR code's secret and
recorded the pairing exchange can recover that phone's key. Show the QR
code only to your phone; over the tailnet or https nothing is recorded in
the clear. The daemon erases a pairing's secrets once it is used or expired.

For HTTPS on the tailnet, front the daemon with Tailscale's own certificate
and list that URL first:

```bash
tailscale serve --bg 9091      # https://<machine>.<tailnet>.ts.net -> localhost:9091
```

```yaml
api:
  device:
    urls: ["https://<machine>.<tailnet>.ts.net"]
```

Then reconnect: the app refreshes its address list from the daemon each time
it connects (after the daemon proves itself).

**Check the https path once** (nobody has run it through a real `tailscale
serve` yet; it depends on the headers that proxy adds). On a machine in the
tailnet, logged in as a person (Tailscale sets no user headers for a tagged
device), with the daemon running and `tailscale serve --bg 9091` set up:

```bash
H=https://<machine>.<tailnet>.ts.net
N=$(openssl rand -hex 32)
# 1. Through serve, over https: the channel is accepted, the code is not.
curl -sS -o /dev/stderr -w '%{http_code}\n' -X POST "$H/api/device/pair/code" \
  -H 'Content-Type: application/json' -d "{\"code\":\"WRONGCODE\",\"nonce\":\"$N\"}"
# 2. The same over plain http to the tailnet address: refused.
curl -sS -o /dev/stderr -w '%{http_code}\n' -X POST "http://<tailnet-ip>:9091/api/device/pair/code" \
  -H 'Content-Type: application/json' -d "{\"code\":\"WRONGCODE\",\"nonce\":\"$N\"}"
```

A pass: the first prints `{"error":"pairing code is invalid, used or
expired"}` and `401`; the second prints the "accepted only over https" error
and `403`. If the first also says 403, `tailscale serve` is not passing
`X-Forwarded-Proto: https` and `Tailscale-User-Login` through: typed codes
and the https transport will not work, and the phone should be paired by QR
over the tailnet address instead. (Each wrong code counts toward that
address's ten-failures-in-ten-minutes pairing limit.) A paired phone that
connects through it shows "https — encrypted" in config.

Behind `tailscale serve` every request reaches the daemon from 127.0.0.1. The
daemon treats a request carrying proxy headers (X-Forwarded-For, Tailscale-*)
as not local, so the loopback-only `/debug/goroutines` stays closed to tailnet
peers, and the pairing limiter counts the forwarded client address.
