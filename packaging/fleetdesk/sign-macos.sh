#!/bin/bash
# Signs one macOS program with the Developer ID in the environment and has
# Apple notarize it, as the release does with karmax. Without a certificate
# there it leaves the program as Go's linker signed it (ad hoc).
#   packaging/fleetdesk/sign-macos.sh <program>
set -euo pipefail
[[ -n ${MACOS_CERTIFICATE:-} ]] || { echo "no MACOS_CERTIFICATE: $1 stays signed ad hoc"; exit 0; }
tmp=$(mktemp -d)
keychain=$tmp/fleetdesk.keychain-db
trap 'security delete-keychain "$keychain" 2>/dev/null || true; rm -rf "$tmp"' EXIT
password=$(uuidgen)
echo "$MACOS_CERTIFICATE" | base64 --decode >"$tmp/cert.p12"
security create-keychain -p "$password" "$keychain"
security set-keychain-settings -lut 21600 "$keychain"
security unlock-keychain -p "$password" "$keychain"
security import "$tmp/cert.p12" -k "$keychain" -P "$MACOS_CERTIFICATE_PWD" -T /usr/bin/codesign
security set-key-partition-list -S apple-tool:,apple: -k "$password" "$keychain" >/dev/null
# shellcheck disable=SC2046 # one word per keychain
security list-keychains -d user -s "$keychain" $(security list-keychains -d user | sed 's/"//g')
codesign --force --timestamp --options runtime --keychain "$keychain" --sign "$MACOS_SIGN_IDENTITY" "$1"
codesign --verify --strict --verbose=2 "$1"
echo "$MACOS_NOTARY_KEY" | base64 --decode >"$tmp/notary.p8"
ditto -c -k "$1" "$tmp/fleetdesk.zip"
xcrun notarytool submit "$tmp/fleetdesk.zip" \
	--key "$tmp/notary.p8" --key-id "$MACOS_NOTARY_KEY_ID" --issuer "$MACOS_NOTARY_ISSUER_ID" --wait
