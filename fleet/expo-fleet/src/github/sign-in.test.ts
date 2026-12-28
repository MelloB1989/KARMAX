import assert from 'node:assert/strict';
import { afterEach, beforeEach, mock, test } from 'node:test';
import type { Attempt, Pair } from './device-flow';
import type { Account, Keychain, Lock } from './keychain';
import { troubleOf, troubleOfError } from './lock-trouble';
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

function fakeKeychain(lock: Lock, asksToKeep: boolean) {
  const kept: {
    pair?: Pair;
    attempt?: Attempt;
    takes: boolean;
    face: boolean;
    /** What the phone says instead of taking the pair. */
    says?: string;
    /** Holds the phone's question open until it is called. */
    wait?: Promise<void>;
    lock: Lock;
  } = { takes: true, face: true, lock };
  const keychain: Keychain<Whose> = {
    readAccount: () => undefined,
    clearToken: async () => void (kept.pair = undefined),
    guardOfPhone: async () => ({ lock: kept.lock, asksToKeep }),
    keepPair: async (pair, whose) => {
      await kept.wait;
      if (kept.says) throw new Error(kept.says);
      if (kept.lock !== 'none') kept.pair = pair;
      return { ...whose, lock: kept.lock };
    },
    replacePair: async (pair, account: Account<Whose>) => {
      if (!kept.takes) throw new Error('full');
      kept.pair = pair;
      return account;
    },
    readPair: async () => {
      if (!kept.face) return { ok: false, why: 'locked', trouble: 'dismissed' };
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

function app(lock: Lock = 'face', accepts = true, asksToKeep = false) {
  const { kept, keychain } = fakeKeychain(lock, asksToKeep);
  const signIn = createSignIn<Whose>({
    clientId: () => 'Iv1.example',
    keychain,
    accept: async () =>
      accepts ? { ok: true, whose: { login: 'ram' } } : { ok: false, reason: 'somebody else', refusal: 'other' },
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
  // Where no question of the phone comes by itself, the screen says so first.
  if (lock !== 'face') await one.save();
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
  assert.deepEqual(one.state().signIn, {
    phase: 'error',
    reason: 'somebody else',
    refusal: 'other',
  });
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
  assert.deepEqual(await one.inTurn(one.readToken), {
    ok: false,
    why: 'locked',
    trouble: 'broken',
  });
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

/** GitHub has said yes, and the phone will ask for a finger to keep it. */
async function toKeep(lock: Lock = 'face') {
  const one = app(lock, true, lock === 'face');
  answers = [CODE, pairOf(1)];
  await one.start();
  await pass(7);
  assert.equal(one.state().signIn.phase, 'keep');
  asked = [];
  return one;
}

test('says what the phone will ask before it asks', async () => {
  const one = await toKeep();
  assert.deepEqual(one.state().signIn.keeping, {
    lock: 'face',
    asks: true,
    saving: false,
    trouble: undefined,
  });
  assert.deepEqual(Object.keys(one.kept).includes('pair'), false);
  assert.doesNotMatch(JSON.stringify(one.state()), /access-1|refresh-1/);
  await one.save();
  assert.equal(one.state().account?.login, 'ram');
  assert.equal(one.kept.pair?.access, 'access-1');
});

test('a dismissed question repeats the saving only, never GitHub', async () => {
  const one = await toKeep();
  one.kept.says = 'Could not Authenticate the user: User canceled the authentication. Cancel';
  await one.save();
  assert.equal(one.state().signIn.keeping?.trouble, 'dismissed');
  assert.equal(one.state().signIn.keeping?.saving, false);
  one.kept.says = undefined;
  await one.save();
  assert.equal(one.state().account?.login, 'ram');
  assert.deepEqual(asked, []);
});

test('what the phone has not taken is forgotten after a few minutes', async () => {
  const one = await toKeep();
  await pass(5 * 60);
  assert.deepEqual(one.state().signIn, {
    phase: 'error',
    reason: 'not kept',
    refusal: undefined,
  });
  await one.save();
  assert.equal(one.kept.pair, undefined);
});

test('a short way to the settings is allowed, and the phone is looked at again', async () => {
  const one = await toKeep('passcode');
  one.leave();
  await pass(60);
  one.kept.lock = 'face';
  one.comeBack();
  await pass(1);
  assert.equal(one.state().signIn.keeping?.lock, 'face');
  one.leave();
  await pass(121);
  one.comeBack();
  assert.equal(one.state().signIn.phase, 'error');
  await one.save();
  assert.equal(one.kept.pair, undefined);
});

test('the time in the background counts from the yes, when that came there', async () => {
  const one = app('face', true, true);
  answers = [CODE, pairOf(1)];
  await one.start();
  one.leave();
  await pass(7);
  assert.equal(one.state().signIn.phase, 'keep');
  await pass(121);
  one.comeBack();
  assert.equal(one.state().signIn.phase, 'error');
});

test('leaving the screen forgets it, also while the phone asks', async () => {
  const one = await toKeep();
  one.letGo();
  await one.save();
  assert.equal(one.kept.pair, undefined);
  assert.equal(one.state().signIn.phase, 'idle');

  const other = await toKeep();
  let answer = () => {};
  other.kept.wait = new Promise((resolve) => (answer = resolve));
  const saving = other.save();
  other.letGo();
  answer();
  await saving;
  assert.equal(other.kept.pair, undefined);
  assert.equal(other.state().account, undefined);
});

test('what the phone says is told apart', () => {
  const said = (words: string) => troubleOfError(new Error(words));
  const auth = 'Could not Authenticate the user: ';
  assert.equal(said(`${auth}User canceled the authentication. Cancel`), 'dismissed');
  assert.equal(said(`${auth}Timeout. Fingerprint operation timed out`), 'dismissed');
  assert.equal(said(`${auth}Unknown error (code: 5). Fingerprint operation cancelled.`), 'dismissed');
  assert.equal(said(`${auth}Lockout. Too many attempts. Try again later.`), 'locked-out');
  assert.equal(said(`${auth}Lockout permanent. Too many attempts.`), 'locked-out');
  assert.equal(said(`${auth}No biometrics enrolled. None`), 'not-enrolled');
  assert.equal(said(`${auth}No device credential. None`), 'no-lock');
  assert.equal(said('Could not encrypt the value'), 'broken');
  assert.equal(troubleOfError('no error at all'), 'broken');
  assert.equal(troubleOf('user_cancel'), 'dismissed');
  assert.equal(troubleOf('lockout'), 'locked-out');
  assert.equal(troubleOf('not_enrolled'), 'not-enrolled');
  assert.equal(troubleOf('passcode_not_set'), 'no-lock');
  assert.equal(troubleOf('unknown'), 'broken');
});
