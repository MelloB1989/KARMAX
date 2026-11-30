import { describe, expect, test } from 'bun:test';

import {
  decodeCred,
  encodeCred,
  endSignature,
  lineSignature,
  pairKeyFromCode,
  pairKeyFromSecret,
  pathOf,
  phoneProof,
  requestToSign,
  responseSignature,
  serverProof,
  signHeaders,
  unsealPairing,
  verifyResponse,
  verifySignedStream,
} from '../signing';
import { hmacSha256, fromHex, toHex, utf8 } from '../hmac';

// The same vectors as the daemon's internal/api/identity_test.go.
const KEY = '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f';
const NONCE = '00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff';
const SERVER_NONCE = 'ffeeddccbbaa99887766554433221100';
const PAIR_ID = '0123456789abcdef0123456789abcdef';
const SECRET = 'c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXNlY3I';
const DEVICE = 'd3c0ffee-0000-4000-8000-000000000001';
const BODY = '{"points":[{"lat":12.9,"lon":77.6}]}';
const V = {
  pairKey: '2c4580586d9cf21dc4222d31dee8d845a7ed9bd9bf8a0937391bc96cb1a2c25a',
  serverProof: '46d24a945e6a3ba4b7b9db6e87b20262cd91a40b0554f27bdbfb75d65e45e03d',
  phoneProof: '19cefd57eeac8c8de44081ba6a7e0295b7bd02ed5ea27e1c88c7b4e6063ba119',
  request: 'd3db35713761f73a61df4c434517648e43160ee3ae36eaf760ec91c9c8beede3',
  response: '670a017e9eef633938391101e8248411d5e8602608adc5cc0045ad2c7413eaab',
  line: 'fff23c64c64aa142630f7240715e31ef2f76f577b6258a5974d21c574cbfeacd',
  sealed: 'f1c7be966c844f13d81796dc80804ab64c645d3e97709db3ccddd38ffc8e704a',
  mac: '45053eda5fde91fd36c1cc0cd50db49060727d0e10946d55877b7c329ef50516',
  codeKey: 'a79f6c78bd6996b2f806d2e9ba7ad557a75d6daf28c1988d758cfa13c85e8a68',
  end: '0fee130a08c47eb23b4b6dd43a33dff655071cf5ce7da1287eeec52020d515cf',
};

describe('matches the daemon', () => {
  test('request, response and line signatures', () => {
    const req = toHex(hmacSha256(fromHex(KEY), utf8(requestToSign('POST', '/api/device/location?x=1', '1764460800', NONCE, BODY))));
    expect(req).toBe(V.request);
    expect(responseSignature(KEY, NONCE, 200, '{"ok":true}')).toBe(V.response);
    expect(lineSignature(KEY, NONCE, 3, '{"kind":"message","text":"hi"}')).toBe(V.line);
    expect(endSignature(KEY, NONCE, 2)).toBe(V.end);
  });
  test('pairing proofs and keys', () => {
    expect(pairKeyFromSecret(SECRET)).toBe(V.pairKey);
    expect(pairKeyFromCode('ABC-def-GHJ')).toBe(V.codeKey);
    expect(serverProof(V.pairKey, PAIR_ID, NONCE, SERVER_NONCE)).toBe(V.serverProof);
    expect(phoneProof(V.pairKey, PAIR_ID, NONCE, SERVER_NONCE, 'iPhone', 'ios')).toBe(V.phoneProof);
    expect(phoneProof(V.pairKey, PAIR_ID, NONCE, SERVER_NONCE, 'renamed', 'ios')).not.toBe(V.phoneProof);
  });
  test('unseals the device key and checks the answer', () => {
    const answer = {
      device: { id: DEVICE },
      urls: ['http://100.64.0.7:9091', 'http://192.0.2.10:9091'],
      chat: true,
      private: true,
      server_nonce: SERVER_NONCE,
      sealed_key: V.sealed,
      mac: V.mac,
    };
    expect(unsealPairing(V.pairKey, PAIR_ID, NONCE, answer)).toEqual({ id: DEVICE, key: KEY });
    // A tampered url list (an impostor's address) does not verify.
    let threw = false;
    try {
      unsealPairing(V.pairKey, PAIR_ID, NONCE, { ...answer, urls: ['http://192.0.2.66:9091'] });
    } catch {
      threw = true;
    }
    expect(threw).toBe(true);
  });
});

describe('requests', () => {
  test('signs over the exact path and query', () => {
    expect(pathOf('http://192.0.2.10:9091/api/device/actions?status=pending')).toBe('/api/device/actions?status=pending');
    expect(pathOf('https://pc2.tailnet-example.ts.net')).toBe('/');
    const h = signHeaders({ id: DEVICE, key: KEY }, 'post', 'http://h:1/api/device/location?x=1', BODY, NONCE, 1764460800.7);
    expect(h['X-Karmax-Signature']).toBe(V.request);
    expect(h['X-Karmax-Time']).toBe('1764460800');
  });
  test('verifies responses', () => {
    expect(verifyResponse(KEY, NONCE, 200, '{"ok":true}', V.response)).toBe(true);
    expect(verifyResponse(KEY, NONCE, 401, '{"ok":true}', V.response)).toBe(false);
    expect(verifyResponse(KEY, NONCE, 200, '{"ok":false}', V.response)).toBe(false);
    expect(verifyResponse(KEY, NONCE, 200, '{"ok":true}', null)).toBe(false);
  });
  test('credential round trip', () => {
    const c = { id: DEVICE, key: KEY };
    expect(decodeCred(encodeCred(c))).toEqual(c);
    expect(decodeCred('kmxd_old_bearer')).toBeNull();
    expect(decodeCred('open')).toBeNull();
  });
});

describe('verifySignedStream', () => {
  const lines = ['{"kind":"conversation","id":"c"}', '{"kind":"message","text":"hi"}', '{"kind":"done"}'];
  const body = (ls: string[], end = true) =>
    ls.map((l, i) => `${l}\n${JSON.stringify({ kind: 'sig', seq: i, sig: lineSignature(KEY, NONCE, i, l) })}`).join('\n') +
    '\n' +
    (end ? `${JSON.stringify({ kind: 'end', count: ls.length, sig: endSignature(KEY, NONCE, ls.length) })}\n` : '');
  test('accepts a fully signed stream with its signed end', () => {
    expect(verifySignedStream(KEY, NONCE, body(lines))).toEqual({ lines, complete: true });
  });
  test('a stream cut at a line boundary is not complete', () => {
    expect(verifySignedStream(KEY, NONCE, body(lines.slice(0, 2), false))).toEqual({ lines: lines.slice(0, 2), complete: false });
    // A forged end that claims the short count does not verify with a wrong count or key.
    const cut = body(lines.slice(0, 2), false) + `${JSON.stringify({ kind: 'end', count: 3, sig: endSignature(KEY, NONCE, 3) })}\n`;
    expect(verifySignedStream(KEY, NONCE, cut).complete).toBe(false);
  });
  test('stops at an injected, reordered or unsigned line', () => {
    const good = body(lines).split('\n');
    const injected = [...good.slice(0, 2), '{"kind":"message","text":"forged"}', ...good.slice(2)].join('\n');
    expect(verifySignedStream(KEY, NONCE, injected)).toEqual({ lines: [lines[0]], complete: false });
    const swapped = [good[2], good[3], good[0], good[1]].join('\n');
    expect(verifySignedStream(KEY, NONCE, swapped).lines).toHaveLength(0);
    expect(verifySignedStream(KEY, 'f'.repeat(64), body(lines)).lines).toHaveLength(0);
    // Lines after the end are not the daemon's.
    expect(verifySignedStream(KEY, NONCE, body(lines) + '{"kind":"message","text":"after"}\n').complete).toBe(false);
  });
});
