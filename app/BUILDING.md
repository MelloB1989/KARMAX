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
the addresses the phone will try. Scan the QR code with the iPhone camera: it
opens KARMAX, which pairs and lands on **config**. Or, in the app, **config →
pair this phone**, and paste the link or type the code.

Then in **config**:

1. **share location** → allow "While Using", then "Change to Always Allow"
   when iOS offers it (or Settings → KARMAX → Location → Always).
2. **send test ping** → a notification arrives; tapping it opens config.

Manage phones:

```bash
karmax device ls            # paired phones, last seen
karmax device revoke <id>   # refuse its token and drop its push tokens
karmax device ping --screen inbox --message "hello"
```

## 4. Reaching the daemon away from home

The phone tries, in order: anything in `api.device.urls` in `karmax.yaml`, the
daemon's LAN address, `karmax.local`, its tailnet address and its MagicDNS
name — the one that worked last first. Away from home it needs Tailscale on
the phone, logged in to the same tailnet. Nothing is opened to the internet.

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

Then pair again (or reconnect: the app refreshes its address list from the
daemon each time it connects).
