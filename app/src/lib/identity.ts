// Checking that a host is the KARMAX daemon this phone paired with, before
// any secret goes to it. The daemon side, and what this does and does not
// protect against, is in the daemon's internal/api/identity.go. Pure (no
// React Native imports) so `bun test` checks it against the Go vectors.
import { equalHex, fromHex, hmacSha256, sha256, toHex, utf8 } from './hmac';

// helloProof is what the daemon must answer to GET /api/device/hello.
export function helloProof(serverKeyHex: string, deviceId: string, nonce: string): string {
  return toHex(hmacSha256(fromHex(serverKeyHex), utf8(`karmax-hello|v1|${deviceId}|${nonce}`)));
}

// pairCodeHash is how the daemon stores a pairing code (and keys its proof).
export function pairCodeHash(code: string): string {
  return toHex(sha256(utf8(code.toUpperCase().replace(/[\s-]/g, ''))));
}

// pairProof is the proof a daemon holding this pairing code gives for nonce.
export function pairProof(code: string, nonce: string): string {
  return toHex(hmacSha256(utf8(pairCodeHash(code)), utf8(`karmax-pair|v1|${nonce}`)));
}

export function checkHello(serverKeyHex: string, deviceId: string, nonce: string, proof: unknown): boolean {
  return typeof proof === 'string' && equalHex(proof.toLowerCase(), helloProof(serverKeyHex, deviceId, nonce));
}

export function checkPairChallenge(code: string, nonce: string, proofs: unknown): boolean {
  if (!Array.isArray(proofs)) return false;
  const want = pairProof(code, nonce);
  return proofs.some((p) => typeof p === 'string' && equalHex(p.toLowerCase(), want));
}

type RandomSource = { uuidv4?: () => string; getRandomValues?: (a: Uint8Array) => Uint8Array };

// newNonce is 32 random bytes as hex, from the platform's secure random
// source: Expo's native uuidv4 (SecRandom on iOS, SecureRandom on Android),
// or WebCrypto where there is one. Never Math.random: with no secure source
// it throws, and the caller does not connect.
export function newNonce(src: RandomSource = platformRandom()): string {
  if (src.getRandomValues) return toHex(src.getRandomValues(new Uint8Array(32)));
  if (src.uuidv4) {
    // Two v4 uuids carry 244 random bits.
    const hex = (src.uuidv4() + src.uuidv4()).replace(/-/g, '').toLowerCase();
    if (/^[0-9a-f]{64}$/.test(hex)) return hex;
  }
  throw new Error('no secure random source on this device');
}

function platformRandom(): RandomSource {
  const g = globalThis as unknown as {
    expo?: { uuidv4?: () => string };
    crypto?: { getRandomValues?: (a: Uint8Array) => Uint8Array };
  };
  const getRandomValues = g.crypto?.getRandomValues?.bind(g.crypto);
  return { uuidv4: g.expo?.uuidv4, getRandomValues };
}
