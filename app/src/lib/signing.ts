// The phone's half of the daemon's device protocol (internal/api/identity.go):
// requests signed with the device key instead of a bearer token, responses
// checked against it, and pairing through the QR link's secret. Pure (no
// React Native imports); __tests__/signing.test.ts pins it to the same
// vectors as the Go side.
import { equalHex, fromHex, hmacSha256, sha256, toHex, utf8 } from './hmac';

export type DeviceCred = { id: string; key: string }; // key: 64 hex

const CRED_PREFIX = 'kmxs:';

// A device credential is kept and passed around as one string.
export function encodeCred(c: DeviceCred): string {
  return `${CRED_PREFIX}${c.id}:${c.key}`;
}

export function decodeCred(s: string | null | undefined): DeviceCred | null {
  if (!s || !s.startsWith(CRED_PREFIX)) return null;
  const rest = s.slice(CRED_PREFIX.length);
  const i = rest.lastIndexOf(':');
  if (i <= 0) return null;
  const id = rest.slice(0, i);
  const key = rest.slice(i + 1);
  return /^[0-9a-f]{64}$/.test(key) ? { id, key } : null;
}

function hmacHex(keyHex: string, msg: string): string {
  return toHex(hmacSha256(fromHex(keyHex), utf8(msg)));
}

function hmacTextKey(key: string, msg: string): string {
  return toHex(hmacSha256(utf8(key), utf8(msg)));
}

function bodyHash(body: string): string {
  return toHex(sha256(utf8(body)));
}

export function requestToSign(method: string, path: string, ts: string, nonce: string, body: string): string {
  return `karmax-req|v1\n${method.toUpperCase()}\n${path}\n${ts}\n${nonce}\n${bodyHash(body)}`;
}

// pathOf is the request target the daemon signs over: path and query,
// exactly as sent.
export function pathOf(url: string): string {
  const m = /^https?:\/\/[^/?#]+([^#]*)/i.exec(url);
  const p = m?.[1] ?? '/';
  return p.startsWith('/') ? p : `/${p}`;
}

export function signHeaders(
  cred: DeviceCred,
  method: string,
  url: string,
  body: string,
  nonce: string,
  nowSec: number,
): Record<string, string> {
  const ts = String(Math.floor(nowSec));
  return {
    'X-Karmax-Device': cred.id,
    'X-Karmax-Time': ts,
    'X-Karmax-Nonce': nonce,
    'X-Karmax-Signature': hmacHex(cred.key, requestToSign(method, pathOf(url), ts, nonce, body)),
  };
}

export function responseSignature(keyHex: string, nonce: string, status: number, body: string): string {
  return hmacHex(keyHex, `karmax-resp|v1\n${nonce}\n${status}\n${bodyHash(body)}`);
}

export function verifyResponse(keyHex: string, nonce: string, status: number, body: string, sig: string | null): boolean {
  return !!sig && /^[0-9a-f]{64}$/i.test(sig) && equalHex(sig.toLowerCase(), responseSignature(keyHex, nonce, status, body));
}

export function lineSignature(keyHex: string, nonce: string, seq: number, line: string): string {
  return hmacHex(keyHex, `karmax-line|v1\n${nonce}\n${seq}\n${bodyHash(line)}`);
}

// ---- Pairing ----

// pairKeyFromSecret is the key the pairing proofs use: SHA-256 (hex) of the
// QR link's secret.
export function pairKeyFromSecret(secret: string): string {
  return toHex(sha256(utf8(secret.trim())));
}

// pairKeyFromCode is the same for a typed code.
export function pairKeyFromCode(code: string): string {
  return toHex(sha256(utf8(code.toUpperCase().replace(/[\s-]/g, ''))));
}

export function serverProof(pairKey: string, pairId: string, nonce: string, serverNonce: string): string {
  return hmacTextKey(pairKey, `karmax-pair|v2|S\n${pairId}\n${nonce}\n${serverNonce}`);
}

// phoneProof covers the name and platform the phone pairs under, so nobody
// relaying the pairing can rename the device.
export function phoneProof(
  pairKey: string,
  pairId: string,
  nonce: string,
  serverNonce: string,
  name: string,
  platform: string,
): string {
  return hmacTextKey(pairKey, `karmax-pair|v2|P\n${pairId}\n${nonce}\n${serverNonce}\n${name}\n${platform}`);
}

export type PairAnswer = {
  device: { id: string };
  urls: string[];
  chat: boolean;
  private: boolean;
  server_nonce: string;
  sealed_key: string;
  mac: string;
};

// unsealPairing checks the pairing answer's MAC — so a urls list or a device
// id nobody with the secret wrote is never believed — and recovers the
// device key. Throws on anything that does not verify.
export function unsealPairing(pairKey: string, pairId: string, nonce: string, a: PairAnswer): DeviceCred {
  const mac = hmacTextKey(
    pairKey,
    `karmax-pair|v2|R\n${pairId}\n${nonce}\n${a.server_nonce}\n${a.device.id}\n${a.sealed_key}\n${a.urls.join(',')}\n${a.chat}\n${a.private}`,
  );
  if (!equalHex(mac, (a.mac ?? '').toLowerCase())) throw new Error('the pairing answer did not verify');
  const pad = hmacSha256(utf8(pairKey), utf8(`karmax-pair|v2|K\n${pairId}\n${nonce}\n${a.server_nonce}`));
  const sealed = fromHex(a.sealed_key);
  if (sealed.length !== 32) throw new Error('the pairing answer did not verify');
  const key = new Uint8Array(32);
  for (let i = 0; i < 32; i++) key[i] = sealed[i] ^ pad[i];
  return { id: a.device.id, key: toHex(key) };
}

export function endSignature(keyHex: string, nonce: string, count: number): string {
  return hmacHex(keyHex, `karmax-end|v1\n${nonce}\n${count}`);
}

// verifySignedStream reads a line-signed stream: the daemon follows each line
// with {"kind":"sig","seq":n,"sig":…} and closes the stream with
// {"kind":"end","count":n,"sig":…}. It returns the lines that verified, in
// order, and stops at the first line that is unsigned, out of order or
// forged: whatever follows is not the daemon's. complete is true only when
// the signed end arrives with the right count, so a stream cut short —
// even at a line boundary — is reported as such.
export function verifySignedStream(keyHex: string, nonce: string, text: string): { lines: string[]; complete: boolean } {
  const raw = text.split('\n').filter((l) => l.length > 0);
  const out: string[] = [];
  const parse = (l: string): { kind?: unknown; seq?: unknown; count?: unknown; sig?: unknown } | null => {
    try {
      return JSON.parse(l) as { kind?: unknown; seq?: unknown; count?: unknown; sig?: unknown };
    } catch {
      return null;
    }
  };
  let seq = 0;
  let i = 0;
  while (i < raw.length) {
    const head = parse(raw[i]);
    if (head?.kind === 'end') {
      const ok =
        i === raw.length - 1 &&
        head.count === seq &&
        typeof head.sig === 'string' &&
        equalHex(head.sig.toLowerCase(), endSignature(keyHex, nonce, seq));
      return { lines: out, complete: ok };
    }
    const line = raw[i];
    const sig = raw[i + 1] === undefined ? null : parse(raw[i + 1]);
    if (
      !sig ||
      sig.kind !== 'sig' ||
      sig.seq !== seq ||
      typeof sig.sig !== 'string' ||
      !equalHex(sig.sig.toLowerCase(), lineSignature(keyHex, nonce, seq, line))
    ) {
      return { lines: out, complete: false };
    }
    out.push(line);
    seq++;
    i += 2;
  }
  return { lines: out, complete: false }; // no signed end: cut short
}
