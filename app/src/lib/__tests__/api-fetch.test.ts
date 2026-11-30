import { describe, expect, test } from 'bun:test';

import { ApiError, ResponseUnverified, apiFetch, setNonceSourceForTests, setSleepForTests, streamChat } from '../api';
import { encodeCred, endSignature, lineSignature, requestToSign, responseSignature } from '../signing';
import { fromHex, hmacSha256, toHex, utf8 } from '../hmac';

const KEY = '000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f';
const CRED = encodeCred({ id: 'dev-1', key: KEY });

type Seen = { url: string; headers: Record<string, string>; body: string; method: string };

// withFetch replaces global fetch for one test with a fake daemon.
async function withFetch(handler: (req: Seen) => Response, run: () => Promise<void>) {
  const orig = globalThis.fetch;
  globalThis.fetch = (async (url: string, init: RequestInit) =>
    handler({
      url,
      headers: (init.headers as Record<string, string>) ?? {},
      body: typeof init.body === 'string' ? init.body : '',
      method: init.method ?? 'GET',
    })) as typeof fetch;
  try {
    await run();
  } finally {
    globalThis.fetch = orig;
  }
}

let n = 0;
setNonceSourceForTests(() => (++n).toString(16).padStart(64, '0'));

function signedResponse(req: Seen, status: number, body: string): Response {
  const nonce = req.headers['X-Karmax-Nonce'];
  return new Response(body, { status, headers: { 'X-Karmax-Signature': responseSignature(KEY, nonce, status, body) } });
}

describe('apiFetch', () => {
  test('a redirect is refused by the app itself', async () => {
    for (const status of [301, 302, 307, 308]) {
      await withFetch(
        () => new Response(null, { status, headers: { Location: 'http://192.0.2.66/' } }),
        async () => {
          let err: unknown;
          try {
            await apiFetch('http://192.0.2.10:9091/api/ping');
          } catch (e) {
            err = e;
          }
          expect(err instanceof ApiError).toBe(true);
        },
      );
    }
  });

  test('signs instead of sending a token, and returns a verified answer', async () => {
    let seen: Seen | null = null;
    await withFetch(
      (req) => {
        seen = req;
        return signedResponse(req, 200, '{"ok":true}');
      },
      async () => {
        const res = await apiFetch('http://h:9091/api/device/location?x=1', {
          method: 'POST',
          headers: { Authorization: `Bearer ${CRED}`, 'Content-Type': 'application/json' },
          body: '{"a":1}',
        });
        expect(await res.json()).toEqual({ ok: true });
      },
    );
    const s = seen as unknown as Seen;
    expect(s.headers.Authorization).toBeUndefined();
    const want = toHex(
      hmacSha256(
        fromHex(KEY),
        utf8(requestToSign('POST', '/api/device/location?x=1', s.headers['X-Karmax-Time'], s.headers['X-Karmax-Nonce'], '{"a":1}')),
      ),
    );
    expect(s.headers['X-Karmax-Signature']).toBe(want);
  });

  test('an unsigned or forged answer is not believed, not even a 401', async () => {
    for (const make of [
      () => new Response('{"error":"unauthorized"}', { status: 401 }),
      () => new Response('{"urls":["http://192.0.2.66"]}', { status: 200, headers: { 'X-Karmax-Signature': 'ab'.repeat(32) } }),
    ]) {
      await withFetch(make, async () => {
        let err: unknown;
        try {
          await apiFetch('http://h:1/api/device/me', { headers: { Authorization: `Bearer ${CRED}` } });
        } catch (e) {
          err = e;
        }
        expect(err instanceof ResponseUnverified).toBe(true);
      });
    }
  });

  test('a signed clock-skew answer corrects the clock and retries once', async () => {
    const serverTime = Math.floor(Date.now() / 1000) + 3600;
    const times: number[] = [];
    await withFetch(
      (req) => {
        times.push(Number(req.headers['X-Karmax-Time']));
        if (times.length === 1) return signedResponse(req, 409, JSON.stringify({ error: 'clock skew', server_time: serverTime }));
        return signedResponse(req, 200, '{}');
      },
      async () => {
        const res = await apiFetch('http://h:1/api/device/me', { headers: { Authorization: `Bearer ${CRED}` } });
        expect(res.status).toBe(200);
      },
    );
    expect(times).toHaveLength(2);
    expect(Math.abs(times[1] - serverTime)).toBeLessThanOrEqual(2);
  });
});

describe('streamChat', () => {
  test('passes on only the signed lines, and says when a stream was forged', async () => {
    const lines = ['{"kind":"message","text":"hi"}', '{"kind":"done"}'];
    await withFetch(
      (req) => {
        const nonce = req.headers['X-Karmax-Nonce'];
        const body =
          `${lines[0]}\n${JSON.stringify({ kind: 'sig', seq: 0, sig: lineSignature(KEY, nonce, 0, lines[0]) })}\n` +
          '{"kind":"message","text":"injected"}\n' +
          `${lines[1]}\n${JSON.stringify({ kind: 'sig', seq: 1, sig: lineSignature(KEY, nonce, 1, lines[1]) })}\n` +
          `${JSON.stringify({ kind: 'end', count: 2, sig: endSignature(KEY, nonce, 2) })}\n`;
        return new Response(body, { status: 200, headers: { 'X-Karmax-Signature': 'lines', 'X-Karmax-Nonce': nonce } });
      },
      async () => {
        const { events, complete } = await streamChat('http://h:1', CRED, 'hi');
        expect(events).toEqual([{ kind: 'message', text: 'hi' }]);
        expect(complete).toBe(false);
      },
    );
  });
});

describe('clock skew', () => {
  test('a mark far ahead: the phone waits at most the window, signs at not_before, and is answered', async () => {
    const st = Math.floor(Date.now() / 1000);
    const nb = st + 121; // the daemon's clamp: at most window + 1 ahead
    const slept: number[] = [];
    setSleepForTests(async (ms) => {
      slept.push(ms);
    });
    const times: number[] = [];
    await withFetch(
      (req) => {
        times.push(Number(req.headers['X-Karmax-Time']));
        if (times.length === 1) return signedResponse(req, 409, JSON.stringify({ error: 'clock skew', server_time: st, not_before: nb }));
        return signedResponse(req, 200, '{}');
      },
      async () => {
        const res = await apiFetch('http://h:1/api/device/me', { headers: { Authorization: `Bearer ${CRED}` } });
        expect(res.status).toBe(200);
      },
    );
    expect(times[1]).toBe(nb);
    expect(slept).toEqual([2000]);
  });

  test('a not_before further ahead than the window is not followed', async () => {
    const st = Math.floor(Date.now() / 1000);
    const slept: number[] = [];
    setSleepForTests(async (ms) => {
      slept.push(ms);
    });
    let calls = 0;
    await withFetch(
      (req) => {
        calls++;
        return signedResponse(req, 409, JSON.stringify({ error: 'clock skew', server_time: st, not_before: st + 3601 }));
      },
      async () => {
        const res = await apiFetch('http://h:1/api/device/me', { headers: { Authorization: `Bearer ${CRED}` } });
        expect(res.status).toBe(409);
      },
    );
    expect(calls).toBe(1);
    expect(slept).toHaveLength(0);
  });
});
