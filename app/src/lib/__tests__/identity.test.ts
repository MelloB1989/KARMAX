import { describe, expect, test } from 'bun:test';

import { checkHello, checkPairChallenge, helloProof, newNonce, pairProof } from '../identity';

// The same vectors as the daemon's internal/api/identity_test.go.
const NONCE = '00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff';
const DEVICE = 'd3c0ffee-0000-4000-8000-000000000001';
const SERVER_KEY = '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f';
const HELLO = '6fcd6d7a48e36f781b14a65c76eb7cedb71d52e27f719057c2b5331157881dc4';
const PAIR = 'c99eafe0d3cc9544f89308df6ad7d156c071556d01a16a3a128da2766f16e6ac';

describe('proofs match the daemon', () => {
  test('hello', () => {
    expect(helloProof(SERVER_KEY, DEVICE, NONCE)).toBe(HELLO);
    expect(checkHello(SERVER_KEY, DEVICE, NONCE, HELLO)).toBe(true);
    expect(checkHello(SERVER_KEY, DEVICE, NONCE, HELLO.replace('6f', '6e'))).toBe(false);
    expect(checkHello(SERVER_KEY, 'other-device', NONCE, HELLO)).toBe(false);
    expect(checkHello(SERVER_KEY, DEVICE, NONCE, undefined)).toBe(false);
  });
  test('pair, however the code was typed', () => {
    expect(pairProof('ABC-def-GHJ', NONCE)).toBe(PAIR);
    expect(pairProof('abc def ghj', NONCE)).toBe(PAIR);
    expect(checkPairChallenge('ABCDEFGHJ', NONCE, ['00', PAIR])).toBe(true);
    expect(checkPairChallenge('ABCDEFGHK', NONCE, [PAIR])).toBe(false);
    expect(checkPairChallenge('ABCDEFGHJ', NONCE, 'nope')).toBe(false);
  });
});

describe('newNonce', () => {
  test('uses the secure source and refuses without one', () => {
    expect(newNonce({ getRandomValues: (a) => a.fill(7) })).toBe('07'.repeat(32));
    const n = newNonce({ uuidv4: () => '3f2504e0-4f89-41d3-9a0c-0305e82c3301' });
    expect(n).toHaveLength(64);
    let threw = false;
    try {
      newNonce({});
    } catch {
      threw = true;
    }
    expect(threw).toBe(true);
  });
});
