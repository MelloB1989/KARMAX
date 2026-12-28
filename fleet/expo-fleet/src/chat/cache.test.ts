import assert from 'node:assert/strict';
import { after, before, test, type TestContext } from 'node:test';
// The made-up fleet server of the chat module.
import { createFleet } from '../../../expo-chat/demo/server.mjs';
import { ChatCache, type ChatStore, type Kept, type KeptEntry } from './cache';
import { ChatLine } from './line';
import { removeChat } from './start';
import type { ChatState, FleetMessage } from './types';

const ME = { address: 'https://fleet.example.ts.net', login: 'ada@example.com' };
const many = (n: number, from = 0): Partial<FleetMessage>[] =>
  Array.from({ length: n }, (_, i) => ({
    role: (['user', 'tool', 'assistant'] as const)[i % 3],
    ...(i % 3 === 1 ? { tool: 'Read' } : {}),
    text: `${from + i}: ${'word '.repeat(40)}`,
  }));

const device = () => {
  const map = new Map<string, string>();
  const store: ChatStore = {
    get: (key) => map.get(key),
    set: (key, value) => void map.set(key, value),
    remove: (key) => void map.delete(key),
    keys: () => [...map.keys()],
  };
  const cache = new ChatCache(store);
  cache.use(ME);
  return { map, store, cache };
};

let fleet: ReturnType<typeof createFleet>;
let base = '';
before(async () => {
  const plain = ['reopen', 'clear', 'away', 'two', 'rights', 'odd'];
  fleet = createFleet({
    pace: 0.02,
    sessions: [
      ...plain.map((id) => ({ id, kind: 'lead', messages: many(301) })),
      ...plain.map((id) => ({ id: `${id}-today`, kind: 'lead', forward: true, messages: many(301) })),
      { id: 'agent', kind: 'agent', profile: 'helper', messages: many(301).filter(({ role }) => role !== 'tool') },
      { id: 'poll', kind: 'lead', old: true, messages: many(301) },
      ...[1, 120].flatMap((n) => [`failed-${n}`, `arrived-${n}`]).map((id) => ({ id, kind: 'lead', messages: many(301) })),
      { id: 'taken-120', kind: 'lead', messages: many(301) },
      { id: 'over', kind: 'agent', profile: 'helper', status: 'ended', can: ['remove'], messages: many(3) },
    ] as never,
    watched: [{ agent: 'agent-02:2', title: 'The report', messages: many(9) }],
  });
  base = await fleet.listen();
});
after(() => fleet.close());

/** Opens a chat and counts what comes over the wire. */
function open(session: string, cache?: ChatCache, watch = false, settled?: Promise<unknown>) {
  const wire = { bytes: 0, paths: [] as string[] };
  const looks = new Set<() => void>();
  const texts = new Map<string, string>();
  const get = async (path: string, init: RequestInit) => {
    const response = await fetch(base + path, init);
    const short = path.replace(/^\/v1\/(chat\/sessions|agents)\/[^/?]+/, '');
    wire.paths.push(short);
    const counted = response.body?.pipeThrough(
      new TransformStream<Uint8Array, Uint8Array>({
        transform(part, on) {
          wire.bytes += part.length;
          on.enqueue(part);
        },
      }),
    );
    return new Response(counted, { status: response.status, headers: response.headers });
  };
  const line = new ChatLine({
    session,
    watch,
    ids: session === 'agent',
    cache,
    settled,
    ask: (path, { method = 'GET', body, signal } = {}) =>
      get(path, { method, signal, ...(body ? { body: JSON.stringify(body) } : {}) }),
    open: (path, options) => get(path, options as RequestInit) as never,
    onChange: () => {
      for (const look of looks) look();
    },
    onText: (id, text, anew) => texts.set(id, (anew ? '' : (texts.get(id) ?? '')) + text),
  });
  const first = line.state;
  line.start();
  const until = (what: string, is: (state: ChatState) => boolean) =>
    new Promise<ChatState>((done, fail) => {
      const timer = setTimeout(
        () => fail(new Error(`never: ${what}; ${line.state.entries.length} entries, ${line.state.connection}, ${wire.paths.join(' ')}`)),
        15_000,
      );
      const look = () => {
        if (!is(line.state)) return;
        clearTimeout(timer);
        looks.delete(look);
        done(line.state);
      };
      looks.add(look);
      look();
    });
  return { line, first, wire, until };
}

const live = (s: ChatState) => s.connection === 'live' && s.loaded && s.session !== undefined;
const texts = (s: ChatState) => s.entries.map(({ text }) => text.split(':')[0]);
const serverHas = (id: string) =>
  fleet.sessions.get(id).messages.map(({ text }: FleetMessage) => text.split(':')[0]) as string[];
const last = (id: string, n: number) => serverHas(id).slice(-n);
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));

for (const kind of ['', '-today']) {
  test(`opened again, it is there at once and nothing old is fetched${kind}`, async () => {
    const { cache } = device();
    const id = `reopen${kind}`;
    const one = open(id, cache);
    const was = await one.until('open', live);
    one.line.stop();
    assert.equal(one.first.entries.length, 0);

    const two = open(id, cache);
    assert.deepEqual(texts(two.first as ChatState), last(id, two.first.entries.length));
    assert.ok(two.first.entries.length >= Math.min(30, was.entries.length));
    assert.equal(two.first.loaded, true);
    const now = await two.until('live', live);
    await pause(100);
    assert.deepEqual(two.wire.paths.map((p) => p.split('?')[0]).sort(), ['', '/messages', '/stream']);
    assert.ok(two.wire.bytes < 2000, `${two.wire.bytes} bytes, ${one.wire.bytes} the first time`);
    assert.deepEqual(texts(now), texts(two.first as ChatState));

    // What is said now comes, once, and is kept for the third time.
    fleet.say(id, { role: 'user', text: '900: new' });
    fleet.say(id, { role: 'assistant', text: '901: new' });
    await two.until('the new ones', (s) => s.entries.at(-1)?.text === '901: new');
    two.line.stop();
    const three = open(id, cache);
    assert.deepEqual(texts(three.first as ChatState), last(id, three.first.entries.length));
    three.line.stop();
  });

  test(`scrolled up, the older ones come, each of them once${kind}`, async () => {
    const { cache } = device();
    const id = `odd${kind}`;
    const one = open(id, cache);
    await one.until('open', live);
    one.line.stop();
    const two = open(id, cache);
    await two.until('live', live);
    assert.equal(two.line.state.older, true);
    for (let n = 0; two.line.state.older && n < 60; n++) await two.line.older();
    assert.deepEqual(texts(two.line.state), serverHas(id));
    assert.equal(two.line.state.older, false);
    assert.equal(new Set(two.line.state.entries.map(({ id: one }) => one)).size, serverHas(id).length);
    two.line.stop();
  });

  test(`a session that was cleared begins anew, open or not${kind}`, async () => {
    const { cache } = device();
    const id = `clear${kind}`;
    const one = open(id, cache);
    await one.until('open', live);
    fleet.clear(id, many(5, 1000));
    const now = await one.until('the new transcript', (s) => texts(s).join() === serverHas(id).join());
    assert.equal(now.older, false);
    one.line.stop();
    fleet.clear(id, many(4, 2000));
    const two = open(id, cache);
    assert.deepEqual(texts(two.first as ChatState)[0], '1000');
    await two.until('the third', (s) => texts(s).join() === serverHas(id).join());
    two.line.stop();
    const three = open(id, cache);
    assert.deepEqual(texts(three.first as ChatState), serverHas(id));
    three.line.stop();
  });

  test(`it went on for long while the app was closed: no hole, nothing twice${kind}`, async () => {
    const { cache } = device();
    const id = `away${kind}`;
    const one = open(id, cache);
    await one.until('open', live);
    one.line.stop();
    for (const message of many(400, 3000)) fleet.say(id, message);
    const two = open(id, cache);
    const end = await two.until('its end', (s) => s.entries.at(-1)?.text.startsWith('3399:') === true && live(s));
    assert.deepEqual(texts(end), last(id, end.entries.length));
    for (let n = 0; two.line.state.older && n < 60; n++) await two.line.older();
    assert.deepEqual(texts(two.line.state), serverHas(id));
    two.line.stop();
  });
}

test('it opens with the end only, where the server knows how', async () => {
  const one = open('two');
  const state = await one.until('open', live);
  assert.equal(state.entries.length, 40);
  assert.equal(state.older, true);
  one.line.stop();
});

test('two devices: what one says, the other has when it is opened again', async () => {
  const [phone, tablet] = [device(), device()];
  const a = open('two', phone.cache);
  const b = open('two', tablet.cache);
  await Promise.all([a.until('open', live), b.until('open', live)]);
  b.line.stop();
  await a.line.send('client-id-0001', 'From the phone');
  await a.until('the answer', (s) => s.status === 'idle' && s.entries.at(-1)?.role === 'assistant' && s.entries.at(-1)?.done === true && s.entries.some(({ text, sent }) => text === 'From the phone' && sent === 'sent'));
  a.line.stop();
  const again = open('two', tablet.cache);
  const state = await again.until('all of it', (s) => live(s) && s.entries.length > 0 && texts(s).at(-1) === serverHas('two').at(-1));
  assert.equal(state.entries.filter(({ text }) => text === 'From the phone').length, 1);
  assert.deepEqual(texts(state), last('two', state.entries.length));
  again.line.stop();
  const third = open('two', phone.cache);
  assert.deepEqual(texts(third.first as ChatState), last('two', third.first.entries.length));
  third.line.stop();
});

test('a chat with an agent, whose answers have two names, is kept without a double', async () => {
  const { cache } = device();
  const one = open('agent', cache);
  await one.until('open', live);
  await one.line.send('client-id-0002', 'Go on');
  await one.until('the answer', (s) => s.status === 'idle' && s.entries.at(-1)?.role === 'assistant' && s.entries.at(-1)?.done === true);
  one.line.stop();
  const two = open('agent', cache);
  await two.until('live', live);
  for (let n = 0; two.line.state.older && n < 60; n++) await two.line.older();
  const spoken = (s: ChatState) => s.entries.filter(({ role }) => role !== 'tool').map(({ text }) => text);
  const server = fleet.sessions.get('agent').messages.filter(({ role }: FleetMessage) => role !== 'tool');
  assert.deepEqual(spoken(two.line.state), server.map(({ text }: FleetMessage) => text));
  two.line.stop();
});

test('a server without a stream goes on from the cursor too', async () => {
  const { cache } = device();
  const one = open('poll', cache);
  await one.until('open', live);
  one.line.stop();
  const two = open('poll', cache);
  await two.until('live', live);
  fleet.say('poll', { role: 'assistant', text: '900: new' });
  const state = await two.until('the new one', (s) => s.entries.at(-1)?.text === '900: new');
  assert.deepEqual(texts(state), last('poll', state.entries.length));
  assert.ok(two.wire.bytes < 3000, String(two.wire.bytes));
  two.line.stop();
});

test('what is older comes to the device by itself, and is not in the list', async () => {
  const { cache } = device();
  const one = open('two', cache);
  await one.until('open', live);
  one.line.hold();
  const { length } = one.line.state.entries;
  const place = cache.place('two');
  for (let n = 0; n < 200 && place.stock()?.older !== false; n++) await pause(50);
  assert.equal(place.stock()?.older, false);
  assert.equal(one.line.state.entries.length, length);
  one.line.stop();
  assert.deepEqual(all(cache, 'two').length, serverHas('two').length);
  // Scrolling up then asks nobody.
  const two = open('two', cache);
  await two.until('live', live);
  const { length: asked } = two.wire.paths;
  for (let n = 0; two.line.state.older && n < 20; n++) await two.line.older();
  assert.deepEqual(texts(two.line.state), serverHas('two'));
  assert.equal(two.wire.paths.length, asked);
  two.line.stop();
});

test('while the screen moves in nothing that is fetched is shown', async () => {
  let settle = () => {};
  const settled = new Promise<void>((done) => (settle = done));
  const one = open('two', undefined, false, settled);
  await pause(300);
  assert.equal(one.line.state.entries.length, 0);
  settle();
  await one.until('open', live);
  one.line.stop();
});

for (const n of [1, 120])
  test(`one that failed stays when the same words came while the chat was closed, with ${n} more`, async () => {
    const id = `failed-${n}`;
    const { cache } = device();
    const one = open(id, cache);
    await one.until('open', live);
    one.line.stop();
    const at = Date.now();
    fleet.say(id, { role: 'user', text: 'Go on', time: new Date(at - 60_000).toISOString() });
    for (const message of many(n, 500)) fleet.say(id, message);
    const two = open(id, cache);
    two.line.unsent('client-id-0050', 'Go on', [], at);
    const state = await two.until('all of it', (s) => live(s) && texts(s).includes(String(499 + n)));
    assert.deepEqual(state.entries.filter(({ sent }) => sent === 'failed').map((e) => e.id), ['client-id-0050']);
    two.line.stop();
  });

for (const n of [1, 120])
  test(`one that failed and did arrive while the chat was closed is there once, with ${n} more`, async () => {
    const id = `arrived-${n}`;
    const { cache } = device();
    const one = open(id, cache);
    await one.until('open', live);
    one.line.stop();
    const at = Date.now() - 3_600_000;
    fleet.say(id, { role: 'user', text: 'Go on', time: new Date(at + 2_000).toISOString() });
    for (const message of many(n, 500)) fleet.say(id, message);
    const two = open(id, cache);
    // Two with the same words, and one of them is there.
    two.line.unsent('client-id-0051', 'Go on', [], at);
    two.line.unsent('client-id-0052', 'Go on', [], at + 60_000);
    const state = await two.until('all of it', (s) => live(s) && texts(s).includes(String(499 + n)));
    assert.deepEqual(state.entries.filter(({ sent }) => sent === 'failed').map((e) => e.id), ['client-id-0052']);
    two.line.stop();
  });

test('one that arrived while the chat was closed stays taken once a lot has come after it', async () => {
  const id = 'taken-120';
  const { cache } = device();
  const one = open(id, cache);
  await one.until('open', live);
  one.line.stop();
  const at = Date.now() - 3_600_000;
  for (const message of many(120, 500)) fleet.say(id, message);
  fleet.say(id, { role: 'user', text: 'Go on', time: new Date(at + 2_000).toISOString() });
  const two = open(id, cache);
  two.line.unsent('client-id-0053', 'Go on', [], at);
  await two.until('all of it', (s) => live(s) && texts(s).includes('Go on') && s.entries.every(({ sent }) => sent !== 'failed'));
  two.line.unsent('client-id-0054', 'Go on', [], at + 100);
  assert.deepEqual(two.line.state.entries.filter(({ sent }) => sent === 'failed').map((e) => e.id), ['client-id-0054']);
  two.line.stop();
});

test('nothing half written, nothing unconfirmed and no question is on the device', async () => {
  const { cache, map } = device();
  const { line, until } = open('two', cache);
  await until('open', live);
  const inside = line as unknown as { add: (e: object) => void; set: (s: object) => void; keep: () => void };
  const at = Date.now();
  inside.add({ id: 'h', role: 'assistant', text: 'HALF', at, done: false });
  inside.add({ id: 'm', role: 'user', text: 'MINE', at, done: true, sent: 'failed' });
  inside.set({ question: { id: 'q', questions: [{ question: 'ASKED', options: [] }] } });
  inside.keep();
  line.stop();
  const all = [...map.values()].join();
  assert.match(all, /300: word/);
  assert.doesNotMatch(all, /HALF|MINE|ASKED/);
});

test('what a watched agent says is never on the device, and is there again in this run', async () => {
  const { cache, map } = device();
  const one = open('agent-02:2', cache, true);
  await one.until('open', (s) => s.loaded && s.entries.length === 9);
  await pause(50);
  one.line.stop();
  assert.doesNotMatch([...map.entries()].join(), /word|agent-02/);
  const two = open('agent-02:2', cache, true);
  assert.equal(two.first.entries.length, 9);
  two.line.stop();
  cache.use(undefined);
  const three = open('agent-02:2', cache, true);
  assert.equal(three.first.entries.length, 0);
  three.line.stop();
});

/** Puts the clock of the device forward. */
function clock(t: TestContext) {
  const real = Date.now;
  let ahead = 0;
  t.mock.method(Date, 'now', () => real() + ahead);
  return (ms: number) => void (ahead += ms);
}

test('without the right, or without the session, it is gone from the device and the screen', async (t) => {
  const later = clock(t);
  const { cache, map } = device();
  for (const id of ['rights', 'rights-today']) {
    const one = open(id, cache);
    await one.until('open', live);
    one.line.stop();
  }
  const closed = (status: number, session: string) => {
    const refuse = async () => Response.json({ error: 'no' }, { status });
    const line = new ChatLine({ session, ids: false, cache, ask: refuse, open: refuse as never, onChange: () => {} });
    line.start();
    return line;
  };
  const signIn = closed(401, 'rights');
  await pause(50);
  assert.equal(signIn.state.connection, 'denied');
  assert.ok(cache.place('rights').read(), 'a sign-in that has run out is not a lost right');
  for (const [status, id] of [[403, 'rights'], [404, 'rights-today']] as const) {
    const line = closed(status, id);
    assert.ok(line.state.entries.length > 0);
    await pause(50);
    assert.equal(line.state.entries.length, 0, 'at the first refusal');
    assert.equal(cache.place(id).read(), undefined);
    assert.match([...map.entries()].filter(([key]) => key.includes(`.${id}`)).join(), /word/, 'one refusal can be a mistake');
    line.wake();
    await pause(50);
    assert.equal(line.state.asksAgain, true, 'and so can another one right after it');
    later(60_000);
    line.wake();
    await pause(50);
    assert.equal(line.state.connection, status === 403 ? 'denied' : 'gone');
    assert.equal(line.state.asksAgain, undefined);
    line.stop();
    assert.ok(![...map.keys()].some((key) => key.endsWith(`.${id}`) || key.includes(`.${id}/`)), 'a minute later it is an answer');
  }
  assert.doesNotMatch([...map.values()].join(), /word/);
});

test('a chat that is refused once is hidden, also when it is opened again, and there again when it may be read', async () => {
  const { cache, store, map } = device();
  const one = open('rights', cache);
  await one.until('open', live);
  one.line.stop();
  const shown = texts(one.line.state);
  let refused = true;
  const no = async () => Response.json({ error: 'no' }, { status: 403 });
  const line = new ChatLine({
    session: 'rights', ids: false, cache, onChange: () => {},
    ask: (path, { signal } = {}) => (refused ? no() : fetch(base + path, { signal })),
    open: (path, options) => (refused ? no() : fetch(base + path, options as RequestInit)) as never,
  });
  line.start();
  await pause(50);
  assert.deepEqual([line.state.entries.length, line.state.older, line.state.connection, line.state.asksAgain], [0, undefined, 'denied', true]);
  // Left there, or the app ended: the next one shows nothing either before the server lets it.
  const next = new ChatCache(store);
  next.use(ME);
  assert.equal(next.place('rights').read(), undefined);
  assert.equal(next.place('rights').stock(), undefined);
  assert.match([...map.values()].join(), /word/);
  refused = false;
  line.wake();
  for (let n = 0; n < 200 && line.state.connection !== 'live'; n++) await pause(10);
  assert.deepEqual(texts(line.state), shown);
  assert.equal(line.state.asksAgain, undefined);
  await pause(50);
  line.stop();
  assert.ok(cache.place('rights').read(), 'and it is kept again');
});

test('refused at the end of one opening and a minute later at the start of the next: it is gone', (t) => {
  const later = clock(t);
  const { cache, store, map } = device();
  writeAll(cache, 'a', kept(900));
  assert.equal(cache.place('a').refuse(), false);
  const next = new ChatCache(store);
  next.use(ME);
  assert.equal(next.place('a').write(kept(901)), false);
  assert.equal(next.place('a').refuse(), false);
  later(-3_600_000);
  assert.equal(next.place('a').refuse(), false, 'the clock was set back: it begins anew');
  later(59_000);
  assert.equal(next.place('a').refuse(), false);
  later(1_000);
  assert.equal(next.place('a').refuse(), true);
  assert.ok(![...map.keys()].some((key) => /session|page/.test(key)));
});

test('a chat that is removed is gone from the device', async () => {
  const { cache } = device();
  const one = open('over', cache);
  await one.until('open', live);
  one.line.stop();
  assert.ok(cache.place('over').read());
  const ask = (path: string, { method = 'GET' } = {}) => fetch(base + path, { method });
  assert.deepEqual(await removeChat(ask, 'over', cache), { ok: true });
  assert.equal(cache.place('over').read(), undefined);
});

// ------------------------------------------------------------------------- the store alone

const entry = (n: number, text = 'x', cursor: string | undefined = `t.${n}`): KeptEntry => ({
  id: `m${n}`, role: 'assistant', text, at: n, done: true, ...(cursor ? { cursor } : {}),
});
const kept = (n: number, text?: string): Kept => ({
  entries: Array.from({ length: n }, (_, i) => entry(i + 1, text)), cursor: `t.${n}`, older: false,
});

test('another login, another address or a sign-out empties it; a line that still runs writes no more', () => {
  for (const other of [{ ...ME, login: 'bob@example.com' }, { ...ME, address: 'https://other.example.ts.net' }, undefined]) {
    const { cache, map, store } = device();
    const place = cache.place('a');
    place.write(kept(2));
    cache.use({ address: `${ME.address}/`, login: 'Ada@example.com' });
    assert.ok(place.read(), 'the same person');
    cache.use(other);
    place.write(kept(3));
    assert.equal(place.read(), undefined);
    assert.equal(cache.place('a').read(), undefined);
    assert.ok(![...map.keys()].some((key) => key.includes('session')));
    // The same when the app was closed in between.
    const next = new ChatCache(store);
    assert.equal(next.place('a').read(), undefined);
  }
  const { cache, store } = device();
  cache.place('a').write(kept(2));
  const stranger = new ChatCache(store);
  stranger.use({ ...ME, login: 'bob@example.com' });
  assert.equal(stranger.place('a').read(), undefined);
  const back = new ChatCache(store);
  back.use(ME);
  assert.equal(back.place('a').read(), undefined, 'nor does it come back');
});

/** All of a place, the oldest first. */
const all = (cache: ChatCache, id: string) => {
  const place = cache.place(id);
  const end = place.read()?.entries ?? [];
  const stock = place.stock();
  const pages = stock ? Array.from({ length: stock.to - stock.from }, (_, n) => place.page(stock.from + n) ?? []) : [];
  return [...pages.flat(), ...end].map(({ id: one }) => one);
};
const names = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, n) => `m${from + n}`);
const writeAll = (cache: ChatCache, id: string, what: Kept) => {
  for (let n = 0; cache.place(id).write(what); n++) assert.ok(n < 500);
};

test('a session is an end and pages, each of them small, and nothing of it is lost or doubled', () => {
  const { cache, map, store } = device();
  const text = 'ü🌙 "word" '.repeat(120);
  const whole = kept(700, text);
  // It grows, a few at a time, and once by a lot; the list has all of it, or only its end.
  for (const n of [1, 2, 40, 61, 62, 90, 200, 640, 700])
    writeAll(cache, 'a', { ...whole, entries: whole.entries.slice(n > 61 && n < 100 ? 20 : 0, n), cursor: `t.${n}` });
  assert.deepEqual(all(cache, 'a'), names(1, 700));
  for (const [key, value] of map) if (/session|page/.test(key)) assert.ok(Buffer.byteLength(value) < 70 << 10, key);
  const next = new ChatCache(store);
  next.use(ME);
  const place = next.place('a');
  const end = place.read()?.entries ?? [];
  assert.ok(end.length <= 60 && place.read()?.older === true);
  // Only the end is known after it was opened again: it goes on.
  writeAll(next, 'a', { ...whole, entries: [...end, entry(701)], cursor: 't.701' });
  // What is older is put before it.
  assert.equal(place.push([entry(-1), entry(0)], 't.-2', place.stock()!), true);
  assert.deepEqual(all(next, 'a'), ['m-1', 'm0', ...names(1, 701)]);
  assert.equal(place.stock()?.older, 't.-2');
});

test('until all of a large piece is written, the device has what it had', () => {
  const { cache, store } = device();
  cache.place('a').write(kept(10));
  assert.equal(cache.place('a').write(kept(900)), true);
  const next = new ChatCache(store);
  next.use(ME);
  assert.deepEqual(all(next, 'a'), names(1, 10));
  writeAll(next, 'a', kept(900));
  assert.deepEqual(all(next, 'a'), names(1, 900));
});

test('a bound for a session, for all, and for their number: the oldest out first', () => {
  const map = new Map<string, string>();
  const store: ChatStore = { get: (k) => map.get(k), set: (k, v) => void map.set(k, v), remove: (k) => void map.delete(k), keys: () => [...map.keys()] };
  const cache = new ChatCache(store, { session: 200_000, all: 600_000, sessions: 5 });
  cache.use(ME);
  const text = 'x'.repeat(2000);
  writeAll(cache, 'a', kept(400, text));
  const there = all(cache, 'a');
  assert.deepEqual(there, names(401 - there.length, 400));
  assert.ok(there.length > 90 && there.length < 150, String(there.length));
  assert.equal(cache.place('a').stock()?.older, true);
  for (const id of ['b', 'c', 'd']) writeAll(cache, id, kept(400, text));
  assert.equal(cache.place('a').read(), undefined, 'too much for all');
  assert.ok(cache.place('d').read());
  const bytes = [...map.values()].reduce((sum, value) => sum + value.length, 0);
  assert.ok(bytes < 700_000, String(bytes));
  for (let n = 0; n < 6; n++) cache.place(`s${n}`).write(kept(1));
  assert.equal([...map.keys()].filter((key) => key.includes('session')).length, 5);
  assert.ok(![...map.keys()].some((key) => /page\.[abcd]\//.test(key)), 'no page without its session');
  cache.keepOnly(['s5']);
  assert.deepEqual([...map.keys()].filter((key) => key.includes('session')).length, 5, 'one list may be short');
  cache.keepOnly(['s5']);
  assert.deepEqual([...map.keys()].filter((key) => key.includes('session')).length, 1);
});

test('a broken page ends what is kept before it, and it is fetched again', () => {
  const { cache, map, store } = device();
  writeAll(cache, 'a', kept(200));
  const next = new ChatCache(store);
  next.use(ME);
  const { from, to } = next.place('a').stock() ?? { from: 0, to: 0 };
  assert.ok(to - from > 3);
  const key = [...map.keys()].find((one) => one.includes('page.a/') && one.endsWith(`/${to - 2}`));
  assert.ok(key);
  map.set(key, '[{"id":');
  assert.equal(next.place('a').page(to - 2), undefined);
  assert.deepEqual([next.place('a').stock()?.from, next.place('a').stock()?.older], [to - 1, true]);
  assert.ok(next.place('a').page(to - 1));
});

test('a full store makes room; one that takes nothing at all breaks nothing', () => {
  const { map, store } = device();
  let room = 3;
  const full = (key: string) => key.includes('session') && !map.has(key) && [...map.keys()].filter((k) => k.includes('session')).length >= room;
  const cache = new ChatCache({ ...store, set: (key, value) => { if (full(key)) throw new Error('full'); map.set(key, value); } });
  cache.use(ME);
  for (const id of ['a', 'b', 'c', 'd']) cache.place(id).write(kept(1));
  assert.equal(cache.place('a').read(), undefined);
  assert.ok(cache.place('d').read() && cache.place('b').read());
  room = 0;
  cache.place('e').write(kept(1));
  assert.equal(cache.place('e').read(), undefined);
  const no = () => { throw new Error('broken'); };
  const broken = new ChatCache({ get: no, set: no, remove: no, keys: no });
  broken.use(ME);
  broken.place('a').write(kept(1));
  assert.equal(broken.place('a').read(), undefined);
  broken.use(undefined);
});

test('a broken entry, and one of another version, is thrown away', () => {
  const good = JSON.stringify({ ...kept(2), name: 'n', from: 0, sizes: [] });
  const broken = ['', '{', 'null', '[]', '{}', good.slice(0, -4), good.replace('"m2"', '"m1"'), good.replace('"done":true', '"done":false'),
    good.replace('"assistant"', '"system"'), good.replace('"cursor":"t.2","older"', '"cursor":"","older"'), good.replace('"at":1', '"at":"1"'), good.replace('[]', '{}')];
  for (const text of broken) {
    const { cache, map } = device();
    cache.place('a').write(kept(2));
    const key = [...map.keys()].find((one) => one.endsWith('.session.a')) ?? '';
    assert.ok(map.has(key));
    map.set(key, text);
    map.set(key.replace('session.a', 'order'), '{');
    const next = new ChatCache({ get: (k) => map.get(k), set: (k, v) => void map.set(k, v), remove: (k) => void map.delete(k), keys: () => [...map.keys()] });
    map.set('fleet-chat.0.session.a', good);
    map.set('the-apps-own', 'stays');
    next.use(ME);
    assert.equal(next.place('a').read(), undefined, text);
    assert.deepEqual([map.has(key), map.has('fleet-chat.0.session.a'), map.get('the-apps-own')], [false, false, 'stays']);
  }
});

test('what is half written is seen by nobody, and what is put before the rest meanwhile stays', () => {
  const { cache, store } = device();
  const place = cache.place('a');
  writeAll(cache, 'a', kept(100));
  const was = [place.read(), place.stock()];
  assert.equal(place.write(kept(900)), true);
  assert.deepEqual([place.read(), place.stock()], was);
  assert.equal(place.push([entry(-1), entry(0)], 't.-2', place.stock()!), true);
  writeAll(cache, 'a', kept(900));
  assert.deepEqual(all(cache, 'a'), ['m-1', 'm0', ...names(1, 900)]);
  const next = new ChatCache(store);
  next.use(ME);
  assert.deepEqual(all(next, 'a'), ['m-1', 'm0', ...names(1, 900)]);
});

test('nothing is put before a shelf that has changed since, and a list that does not fit is not kept', () => {
  const { cache } = device();
  const place = cache.place('a');
  writeAll(cache, 'a', kept(200));
  const at = place.stock()!;
  assert.equal(place.push([entry(0)], 't.-1', at), true);
  assert.equal(place.push([entry(0)], 't.-1', at), false);
  const other = kept(900);
  assert.equal(place.write({ ...other, entries: other.entries.slice(300) }), false);
  assert.deepEqual(all(cache, 'a'), ['m0', ...names(1, 200)]);
});

test('a chat that was taken away is not written again by a line that still has it', () => {
  const { cache } = device();
  const place = cache.place('a');
  place.write(kept(10));
  cache.forget('a');
  place.write(kept(11));
  assert.equal(cache.place('a').read(), undefined);
});

test('two that write the same chat at once do not begin anew for ever', () => {
  const { cache } = device();
  const [old, now] = [cache.place('a'), cache.place('a')];
  const whole = kept(900);
  const later = { ...whole, entries: whole.entries.slice(100) };
  let more = [true, true];
  for (let n = 0; more.some(Boolean); n++) {
    assert.ok(n < 50, 'without end');
    more = [more[0]! && old.write(whole), more[1]! && now.write(later)];
  }
  assert.deepEqual(all(cache, 'a'), names(101, 900));
});

const never = async (): Promise<never> => {
  throw new Error('nobody asks');
};

test('model and effort are there in the first frame when it is opened again', () => {
  const { cache, store, map } = device();
  const settings = { model: { id: 'm', label: 'M' }, effort: 'low' as const, may: { models: [{ id: 'm', label: 'M' }] } };
  cache.place('a').write({ ...kept(10), settings });
  const next = new ChatCache(store);
  next.use(ME);
  const line = new ChatLine({ session: 'a', ids: false, cache: next, ask: never, open: never, onChange: () => {} });
  assert.deepEqual(line.state.settings, settings);
  assert.equal(line.state.session, undefined);
  // Broken ones are left out, and the messages stay.
  for (const [key, value] of map) if (key.includes('session.')) map.set(key, value.replace('"models":[', '"models":1,"x":['));
  const again = new ChatCache(store);
  again.use(ME);
  const read = again.place('a').read();
  assert.equal(read?.entries.length, 10);
  assert.equal(read?.settings, undefined);
});

test('a list that is short once takes nothing away, also when another one is short later', () => {
  const { cache } = device();
  cache.place('a').write(kept(3));
  for (const list of [[], ['a'], [], ['a']]) cache.keepOnly(list);
  assert.ok(cache.place('a').read());
});

test('while nobody knows who looks nothing is read, written or lost, and an open chat goes on after it', () => {
  const { cache, map } = device();
  const open = cache.place('a');
  open.write(kept(10));
  const was = new Map(map);
  cache.rest();
  assert.equal(cache.place('a').read(), undefined);
  assert.equal(open.read(), undefined);
  open.write(kept(12));
  for (let n = 0; n < 3; n++) cache.keepOnly([]);
  assert.deepEqual(map, was);
  cache.use(ME);
  assert.equal(open.read()?.entries.length, 10);
  open.write(kept(12));
  assert.equal(cache.place('a').read()?.entries.length, 12);
  cache.rest();
  cache.use({ ...ME, login: 'bob@example.com' });
  assert.equal(open.read(), undefined);
  assert.equal(cache.place('a').read(), undefined);
});
