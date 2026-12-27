import assert from 'node:assert/strict';
import { afterEach, beforeEach, mock, test } from 'node:test';
import type { Attempt, Pair } from './device-flow';
import type { Account, Keychain, Lock } from './keychain';
import { createSignIn } from './sign-in';

type Whose = { login: string };
const HOUR = 3600;

/** What the made-up GitHub answers next, and what it was asked. */
let answers: Record<string, unknown>[] = [];
let asked: Record<string, string>[] = [];
const realFetch = globalThis.fetch;

const pairOf = (n: number, hours = 8) => ({
  access_token: `access-${n}`,
  expires_in: hours * HOUR,
  refresh_token: `refresh-${n}`,
  refresh_token_expires_in: 4000 * HOUR,
});
const CODE = {
  device_code: 'device',
  user_code: 'ABCD-1234',
  verification_uri: 'https://github.com/login/device',
  expires_in: 900,
  interval: 5,
};

beforeEach(() => {
  answers = [];
  asked = [];
  mock.timers.enable({ apis: ['setTimeout', 'Date'], now: 1_800_000_000_000 });
  globalThis.fetch = (async (_url: string, init: { body: string }) => {
    const fields = init.body.startsWith('{')
      ? (JSON.parse(init.body) as Record<string, string>)
      : Object.fromEntries(new URLSearchParams(init.body));
    asked.push(fields);
    const next = answers.shift();
    if (!next) throw new Error('no network');
    return new Response(JSON.stringify(next), { status: 200 });
  }) as unknown as typeof fetch;
});
afterEach(() => {
  mock.timers.reset();
  globalThis.fetch = realFetch;
});

function fakeKeychain(lock: Lock) {
  const kept: { pair?: Pair; attempt?: Attempt; takes: boolean; face: boolean } = {
    takes: true,
    face: true,
  };
  const keychain: Keychain<Whose> = {
    readAccount: () => undefined,
    clearToken: async () => void (kept.pair = undefined),
    keepPair: async (pair, whose) => {
      if (lock !== 'none') kept.pair = pair;
      return { ...whose, lock };
    },
    replacePair: async (pair, account: Account<Whose>) => {
      if (!kept.takes) throw new Error('full');
      kept.pair = pair;
      return account;
    },
    readPair: async () => {
      if (!kept.face) return { ok: false, why: 'locked' };
      return kept.pair ? { ok: true, pair: kept.pair } : { ok: false, why: 'gone' };
    },
    keepAttempt: async (attempt) => void (kept.attempt = attempt),
    clearAttempt: async () => void (kept.attempt = undefined),
    readAttempt: async () => kept.attempt,
  };
  return { kept, keychain };
}

const words = {
  failed: 'failed',
  'not-allowed': 'not allowed',
  denied: 'denied',
  expired: 'expired',
  'no-client': 'no client',
  'not-kept': 'not kept',
};

function app(lock: Lock = 'face', accepts = true) {
  const { kept, keychain } = fakeKeychain(lock);
  const signIn = createSignIn<Whose>({
    clientId: () => 'Iv1.example',
    keychain,
    accept: async () =>
      accepts ? { ok: true, whose: { login: 'ram' } } : { ok: false, reason: 'somebody else' },
    words,
    leastLeftMs: 5 * 60_000,
  });
  return { ...signIn, kept, state: () => signIn.useStore.getState() };
}

/** Lets what waits go on, with the clock running. */
async function pass(seconds: number) {
  for (let i = 0; i < seconds; i += 1) {
    mock.timers.tick(1000);
    for (let j = 0; j < 10; j += 1) await Promise.resolve();
    await new Promise((resolve) => setImmediate(resolve));
  }
}

async function signedIn(lock: Lock = 'face', hours = 8) {
  const one = app(lock);
  answers = [CODE, pairOf(1, hours)];
  assert.deepEqual(await one.start(), { code: 'ABCD-1234', url: CODE.verification_uri });
  await pass(7);
  assert.equal(one.state().account?.login, 'ram');
  return one;
}

test('signs in once the person has typed the code, and no state holds a token', async () => {
  const one = await signedIn();
  assert.equal(one.state().signIn.phase, 'idle');
  assert.equal(one.kept.pair?.access, 'access-1');
  assert.equal(one.kept.attempt, undefined);
  assert.doesNotMatch(JSON.stringify(one.state()), /access-1|refresh-1/);
});

test('keeps nothing when the app does not accept whose it is', async () => {
  const one = app('face', false);
  answers = [CODE, pairOf(1)];
  await one.start();
  await pass(7);
  assert.deepEqual(one.state().signIn, { phase: 'error', reason: 'somebody else' });
  assert.equal(one.kept.pair, undefined);
});

test('a cancelled attempt cannot finish later', async () => {
  const one = app();
  answers = [CODE, pairOf(1)];
  await one.start();
  one.cancel();
  await pass(10);
  assert.equal(one.state().account, undefined);
  assert.equal(one.kept.pair, undefined);
});

test('goes on with an attempt the phone interrupted', async () => {
  const one = app();
  one.kept.attempt = {
    deviceCode: 'device',
    code: 'ABCD-1234',
    url: CODE.verification_uri,
    until: Date.now() + 600_000,
    pauseS: 5,
  };
  answers = [pairOf(1)];
  void one.resume();
  await pass(7);
  assert.equal(one.state().account?.login, 'ram');
});

test('renews a token near its end once, also for two who ask at the same time', async () => {
  const one = await signedIn('face', 0.5);
  asked = [];
  answers = [pairOf(2)];
  const read = await Promise.all([one.inTurn(one.readToken), one.inTurn(one.readToken)]);
  assert.deepEqual(read, [
    { ok: true, token: 'access-2' },
    { ok: true, token: 'access-2' },
  ]);
  assert.deepEqual(
    asked.map((fields) => fields.refresh_token),
    ['refresh-1'],
  );
});

test('a new pair the phone does not take is kept before the next read', async () => {
  const one = await signedIn('face', 0.5);
  answers = [pairOf(2)];
  one.kept.takes = false;
  assert.deepEqual(await one.inTurn(one.readToken), { ok: true, token: 'access-2' });
  assert.deepEqual(await one.inTurn(one.readToken), { ok: false, why: 'locked' });
  one.kept.takes = true;
  assert.deepEqual(await one.inTurn(one.readToken), { ok: true, token: 'access-2' });
  assert.equal(one.kept.pair?.refresh, 'refresh-2');
});

test("GitHub's own no ends the sign-in; no answer does not", async () => {
  const one = await signedIn('face', 0.05);
  assert.deepEqual(await one.inTurn(one.readToken), { ok: false, why: 'no-answer' });
  assert.equal(one.state().account?.login, 'ram');
  answers = [{ error: 'bad_refresh_token' }];
  assert.deepEqual(await one.inTurn(one.readToken), { ok: false, why: 'signed-out' });
  assert.equal(one.state().ended, true);
  assert.equal(one.kept.pair, undefined);
});

test('a sign-out while the token is renewed wins', async () => {
  const one = await signedIn('face', 0.5);
  answers = [pairOf(2)];
  const read = one.inTurn(one.readToken);
  await Promise.resolve();
  await Promise.resolve();
  await one.signOut();
  assert.deepEqual(await read, { ok: false, why: 'signed-out' });
  assert.equal(one.kept.pair, undefined);
  assert.equal(one.state().account, undefined);
});

test('without any lock the token is gone when the app is left', async () => {
  const one = await signedIn('none');
  assert.equal(one.kept.pair, undefined);
  assert.deepEqual(await one.inTurn(one.readToken), { ok: true, token: 'access-1' });
  one.leave();
  assert.deepEqual(await one.inTurn(one.readToken), { ok: false, why: 'signed-out' });
});
