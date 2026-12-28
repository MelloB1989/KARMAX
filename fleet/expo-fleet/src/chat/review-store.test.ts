import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type ChatStore, type Kept } from './cache';
import { ChatLine } from './line';
import type { FleetMessage } from './types';

// The review of the chat store: what fails here is a finding, what passes is a try that did not break it.

const ADA = { address: 'https://fleet.example.ts.net', login: 'ada@example.com' };
const BOB = { ...ADA, login: 'bob@example.com' };
const kept = (what: string, n = 3): Kept => ({
  entries: Array.from({ length: n }, (_, i) => ({ id: `${what}${i}`, role: 'assistant', text: `${what} ${i}`, at: 1, done: true, cursor: `s.${i + 1}` })),
  cursor: `s.${n}`,
  older: false,
});
const storeOn = (map: Map<string, string>): ChatStore => ({
  get: (key) => map.get(key),
  set: (key, value) => void map.set(key, value),
  remove: (key) => void map.delete(key),
  keys: () => [...map.keys()],
});
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));

test('a store that is full and can remove nothing (SQLite on a full disk) does not hang the app', () => {
  const map = new Map<string, string>();
  const good = storeOn(map);
  let broken = false;
  let looks = 0;
  const fail = () => {
    throw new Error('database or disk is full');
  };
  const cache = new ChatCache({
    ...good,
    set: (key, value) => (broken ? fail() : good.set(key, value)),
    remove: (key) => (broken ? fail() : good.remove(key)),
    // Lets the endless loop out, so that this test can end.
    keys: () => (broken && ++looks > 5000 ? [] : good.keys()),
  });
  cache.use(ADA);
  cache.place('one').write(kept('one'));
  cache.place('two').write(kept('two'));
  broken = true;
  cache.place('two').write(kept('two', 4));
  assert.ok(looks < 100, `one write looked ${looks} times at the store, and would never have ended`);
});

test('what could not be removed of one person is not shown to the next', () => {
  const map = new Map<string, string>();
  const good = storeOn(map);
  let stuck = false;
  const cache = new ChatCache({
    ...good,
    remove: (key) => {
      if (stuck) throw new Error('busy');
      good.remove(key);
    },
  });
  cache.use(ADA);
  cache.place('one').write(kept('secret of ada'));
  stuck = true;
  cache.use(undefined);
  cache.use(BOB);
  assert.equal(cache.place('one').read(), undefined);
  cache.place('one').write(kept('bob'));
  assert.equal(cache.place('one').read(), undefined, 'nothing is kept beside it');
  // Once it can be removed, it is, and he has a place.
  stuck = false;
  cache.use(BOB);
  cache.place('one').write(kept('bob'));
  assert.ok(cache.place('one').read());
  assert.doesNotMatch([...map].join(), /secret of ada/);
});

test('a store that fails without a word (MMKV) keeps nothing for the next person either', () => {
  const map = new Map<string, string>();
  let stuck = false;
  const cache = new ChatCache({ ...storeOn(map), remove: (key) => void (stuck || map.delete(key)) });
  cache.use(ADA);
  cache.place('one').write(kept('secret of ada'));
  stuck = true;
  cache.use(undefined);
  cache.use(BOB);
  assert.equal(cache.place('one').read(), undefined);
  const next = new ChatCache(storeOn(map));
  next.use(BOB);
  assert.equal(next.place('one').read(), undefined);
});

test('the app ends at any step of writing, signing out and signing in: nobody sees another one, and no list has a hole', () => {
  for (let end = 0; end < 60; end++) {
    const map = new Map<string, string>();
    const good = storeOn(map);
    let steps = 0;
    const step = () => {
      if (steps++ >= end) throw new Error('the app has ended');
    };
    const cache = new ChatCache({
      ...good,
      set: (key, value) => (step(), good.set(key, value)),
      remove: (key) => (step(), good.remove(key)),
      keys: () => (steps > end ? [] : good.keys()),
    });
    cache.use(ADA);
    for (const id of ['one', 'two', 'three']) cache.place(id).write(kept(`ada ${id}`));
    cache.place('one').write(kept('ada one', 5));
    cache.use(undefined);
    cache.use(BOB);
    cache.place('one').write(kept('bob one'));
    for (const [who, name] of [[BOB, 'bob'], [ADA, 'ada']] as const) {
      const next = new ChatCache(storeOn(new Map(map)));
      next.use(who);
      for (const id of ['one', 'two', 'three']) {
        const has = next.place(id).read();
        if (!has) continue;
        assert.ok(has.entries.every(({ text }) => text.startsWith(name)), `ended at ${end}: ${name} sees ${has.entries[0]?.text}`);
        assert.equal(has.entries.at(-1)?.cursor, has.cursor);
      }
    }
  }
});

test('a damaged value of any length, or with a byte changed, is a whole list or none', () => {
  const map = new Map<string, string>();
  const first = new ChatCache(storeOn(map));
  first.use(ADA);
  first.place('one').write(kept('one'));
  const [key, text] = [...map].find(([k]) => k.endsWith('session.one'))!;
  for (let n = 0; n < text.length; n++) {
    map.set(key, text.slice(0, n));
    const cache = new ChatCache(storeOn(map));
    cache.use(ADA);
    assert.equal(cache.place('one').read(), undefined);
  }
});

/** A server with one session, whose messages have the cursors s.1, s.2 and so on. */
function server(all: Partial<FleetMessage>[], pages?: (before: string) => object | undefined) {
  let tell: (() => void) | undefined;
  const message = (i: number) => ({ id: `m${i + 1}`, role: 'assistant', time: '2026-12-27T10:00:00Z', ...all[i], cursor: `s.${i + 1}` });
  const json = (body: object) => new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } });
  const ask = async (path: string, { method = 'GET' } = {}) => {
    const url = new URL(path, 'http://x');
    if (method === 'POST') return json({});
    if (!url.pathname.endsWith('/messages')) return json({ id: 'one', status: 'working', can: ['send'] });
    const before = url.searchParams.get('before');
    const other = pages?.(before ?? '');
    if (other) return json(other);
    const to = before ? Number(before.split('.')[1]) : all.length;
    const from = Math.max(0, to - Number(url.searchParams.get('last')));
    return json({ messages: all.slice(from, to).map((_, i) => message(from + i)), cursor: before ?? `s.${to}`, older: from ? `s.${from}` : '', status: 'working' });
  };
  const open = async (path: string, { signal }: { signal: AbortSignal }) => {
    let at = Number(new URL(path, 'http://x').searchParams.get('after')?.split('.')[1] ?? 0);
    const body = new ReadableStream<Uint8Array>({
      start(on) {
        tell = () => {
          for (; at < all.length; at++) on.enqueue(new TextEncoder().encode(`event: message\nid: s.${at + 1}\ndata: ${JSON.stringify(message(at))}\n\n`));
        };
        on.enqueue(new TextEncoder().encode('event: status\ndata: {"status":"working"}\n\n'));
        tell();
        signal.addEventListener('abort', () => on.error(new Error('aborted')));
      },
    });
    return new Response(body, { headers: { 'content-type': 'text/event-stream' } });
  };
  return {
    say: (one: Partial<FleetMessage>) => {
      all.push(one);
      tell?.();
    },
    line: (cache?: ChatCache) => {
      const line = new ChatLine({ session: 'one', ids: false, cache, ask: ask as never, open: open as never, onChange: () => {}, onText: () => {} });
      line.start();
      return line;
    },
  };
}
const texts = (line: ChatLine) => line.state.entries.map(({ text }) => text);

test('one writes while the agent still talks: wherever the list is cut, the message is there when it is opened again', async () => {
  // How much comes after it decides where a page ends: every place around it once.
  await Promise.all(Array.from({ length: 24 }, (_, k) => k + 50).map(async (after) => {
    const cache = new ChatCache(storeOn(new Map()), { session: 4_000 });
    cache.use(ADA);
    const all: Partial<FleetMessage>[] = Array.from({ length: 5 }, (_, n) => ({ text: `answer ${n + 1}` }));
    const fleet = server(all);
    const one = fleet.line(cache);
    await pause(100);
    await one.send('client-id-0001', 'MY WORDS');
    // The agent goes on with its turn; Claude Code writes one's words down when it takes them.
    for (let n = 6; n < 12; n++) fleet.say({ text: `answer ${n}` });
    await pause(50);
    fleet.say({ role: 'user', text: 'MY WORDS' });
    for (let n = 13; n < after; n++) fleet.say({ text: `answer ${n}` });
    await pause(300);
    assert.ok(texts(one).includes('MY WORDS') && texts(one).includes(`answer ${after - 1}`));
    one.stop();
    const two = fleet.line(cache);
    await pause(300);
    for (let n = 0; two.state.older && n < 20; n++) await two.older();
    two.stop();
    assert.equal(two.state.older, false);
    // As the server has it.
    assert.deepEqual(texts(two), all.map(({ text }) => text), `${after}`);
  }));
});

test('a page before with no message in it, and more before it, is not the end of scrolling up', async () => {
  const all: Partial<FleetMessage>[] = Array.from({ length: 150 }, (_, i) => ({ text: `answer ${i}` }));
  // fleetd reads 64 MB for a page at most: then it says older, and has no message.
  const fleet = server(all, (before) => (before === 's.110' ? { messages: [], cursor: before, older: 's.109', status: 'working' } : undefined));
  const line = fleet.line();
  await pause(100);
  assert.equal(line.state.entries.length, 40);
  // The chat asks once for each first entry.
  await line.older();
  line.stop();
  assert.ok(line.state.entries.length > 40, `older() ended with the same first entry, older: ${line.state.older}`);
});
