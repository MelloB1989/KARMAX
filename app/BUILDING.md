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
  tailnet or https address. A typed code is accepted only over the tailnet,
  https (`tailscale serve`) or on the daemon's own machine — never over
  plain LAN http — because a short code is guessable from a recorded
  exchange.

A link does nothing while the phone is already paired.

After pairing the phone holds a device key, not a token: it signs every
request (method, path, body, time, a fresh nonce) and believes only answers
the daemon signed (`internal/api/identity.go`). There is nothing on the wire
that can be replayed or reused.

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

A paired phone tries, in order: the address that last proved itself, then
https URLs (`api.device.urls`), then the tailnet address and MagicDNS name,
then the daemon's LAN addresses. It never looks for `karmax.local` once
paired, and never falls back from an https URL to http for the same host.
Away from home it needs Tailscale on the phone, logged in to the same
tailnet. Nothing is opened to the internet.

**What someone on the same network can and cannot do.** Over plain http on a
LAN they can read what the phone and the daemon say (chat text, location,
contact names, approvals travel unencrypted) and can drop or delay it. They
cannot: pair a phone of their own (the QR secret never crosses the wire, a
typed code is refused on the LAN); impersonate the daemon to the phone or
the phone to the daemon (every request and answer is signed with a key that
never crosses the wire after pairing); replay or alter a request (a fresh
nonce, a two-minute window, the body in the signature); make the phone
unpair (only a signed 401 does that); or lock you out of pairing (limits are
per address). On the tailnet (WireGuard) or over https they cannot read it
either, so prefer those away from home and on networks you do not control.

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

Behind `tailscale serve` every request reaches the daemon from 127.0.0.1. The
daemon treats a request carrying proxy headers (X-Forwarded-For, Tailscale-*)
as not local, so the loopback-only `/debug/goroutines` stays closed to tailnet
peers, and the pairing limiter counts the forwarded client address.
