import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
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
      { id: 'over', kind: 'agent', profile: 'helper', status: 'ended', can: ['remove'], messages: many(3) },
    ] as never,
    watched: [{ agent: 'agent-02:2', title: 'The report', messages: many(9) }],
  });
  base = await fleet.listen();
});
after(() => fleet.close());

/** Opens a chat and counts what comes over the wire. */
function open(session: string, cache?: ChatCache, watch = false) {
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
    assert.deepEqual(texts(two.first as ChatState), last(id, Math.min(200, was.entries.length)));
    assert.equal(two.first.loaded, true);
    const now = await two.until('live', live);
    await pause(100);
    assert.deepEqual(two.wire.paths.map((p) => p.split('?')[0]).sort(), ['', '/stream']);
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
    for (let n = 0; two.line.state.older && n < 9; n++) await two.line.older();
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
    for (let n = 0; two.line.state.older && n < 12; n++) await two.line.older();
    assert.deepEqual(texts(two.line.state), serverHas(id));
    two.line.stop();
  });
}

test('it opens with the end only, where the server knows how', async () => {
  const one = open('two');
  const state = await one.until('open', live);
  assert.equal(state.entries.length, 100);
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
  for (let n = 0; two.line.state.older && n < 9; n++) await two.line.older();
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

test('without the right, or without the session, it is gone from the device and the screen', async () => {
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
    assert.equal(line.state.entries.length, 0);
    assert.equal(cache.place(id).read(), undefined);
  }
  assert.doesNotMatch([...map.values()].join(), /word/);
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

test('200 messages, 256 KB and 40 sessions, the oldest out first', () => {
  const { cache, map, store } = device();
  cache.place('a').write(kept(500));
  const a = cache.place('a').read();
  assert.deepEqual([a?.entries.length, a?.entries[0]?.id, a?.older], [200, 'm301', 't.300']);
  cache.place('b').write(kept(100, 'ü🌙'.repeat(1500)));
  const size = Buffer.byteLength([...map].find(([key]) => key.endsWith('.b'))?.[1] ?? '');
  assert.ok(size <= 256 << 10 && size > 230 << 10, String(size));
  for (let n = 0; n < 38; n++) cache.place(`s${n}`).write(kept(1));
  cache.place('b').write(kept(1));
  cache.place('a').read();
  const next = new ChatCache(store);
  next.use(ME);
  assert.ok(next.place('a').read());
  next.place('one more').write(kept(1));
  assert.equal(next.place('s0').read(), undefined);
  assert.ok(next.place('b').read() && next.place('s1').read());
  assert.equal([...map.keys()].filter((key) => key.includes('session')).length, 40);
  next.keepOnly(['a']);
  assert.ok(next.place('a').read());
  assert.equal(next.place('b').read(), undefined);
});

test('where no cursor is near the cut, it says only that there is more', () => {
  const { cache } = device();
  const all = kept(300);
  all.entries = all.entries.map(({ cursor: _, ...one }, n) => (n === 299 ? { ...one, cursor: 't.300' } : one));
  cache.place('a').write(all);
  assert.deepEqual([cache.place('a').read()?.entries.length, cache.place('a').read()?.older], [200, true]);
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
  const good = JSON.stringify(kept(2));
  const broken = ['', '{', 'null', '[]', '{}', good.slice(0, -4), good.replace('"m2"', '"m1"'), good.replace('"done":true', '"done":false'),
    good.replace('"assistant"', '"system"'), good.replace('"cursor":"t.2","older"', '"cursor":"","older"'), good.replace('"at":1', '"at":"1"')];
  for (const text of broken) {
    const { cache, map } = device();
    const key = 'fleet-chat.1.session.a';
    cache.place('a').write(kept(2));
    assert.ok(map.has(key));
    map.set(key, text);
    map.set('fleet-chat.1.order', '{');
    const next = new ChatCache({ get: (k) => map.get(k), set: (k, v) => void map.set(k, v), remove: (k) => void map.delete(k), keys: () => [...map.keys()] });
    map.set('fleet-chat.0.session.a', good);
    map.set('the-apps-own', 'stays');
    next.use(ME);
    assert.equal(next.place('a').read(), undefined, text);
    assert.deepEqual([map.has(key), map.has('fleet-chat.0.session.a'), map.get('the-apps-own')], [false, false, 'stays']);
  }
});
