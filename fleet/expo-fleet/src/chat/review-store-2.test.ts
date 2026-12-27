import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type CacheLimits, type ChatStore } from './cache';
import { ChatLine } from './line';
import type { ChatState, FleetMessage } from './types';

// The second look at the chat store: what fails here is a finding, what passes is a try that did not break it.

const ADA = { address: 'https://fleet.example.ts.net', login: 'ada@example.com' };
const storeOn = (map: Map<string, string>): ChatStore => ({
  get: (key) => map.get(key),
  set: (key, value) => void map.set(key, value),
  remove: (key) => void map.delete(key),
  keys: () => [...map.keys()],
});
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));
const cacheOn = (map: Map<string, string>, limits?: Partial<CacheLimits>) => {
  const cache = new ChatCache(storeOn(map), limits);
  cache.use(ADA);
  return cache;
};
type Said = Partial<FleetMessage>;
const long = (n: number, size: number): Said => ({ text: `${n}:${'x'.repeat(size)}` });
const numbers = (state: ChatState) => state.entries.map(({ text }) => Number(text.split(':')[0]));
const isRun = (all: number[]) => all.every((n, i) => i === 0 || n === all[i - 1]! + 1);

/** A server with one session whose messages have the cursors s.1, s.2 and so on, as fleetd gives them. */
function server(all: Said[]) {
  const wake = new Set<() => void>();
  const cuts = new Set<() => void>();
  const net = { down: false, before: undefined as Promise<void> | undefined };
  const message = (i: number) => ({ id: `m${i + 1}`, role: 'assistant', time: '2026-12-27T10:00:00Z', ...all[i], cursor: `s.${i + 1}` });
  const json = (body: object) => new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } });
  const at = (place: string | null) => Number(place?.split('.')[1] ?? 0);
  const ask = async (path: string, { method = 'GET' } = {}) => {
    const url = new URL(path, 'http://x');
    if (net.down) throw new Error('no network');
    if (method === 'POST') return json({});
    if (!url.pathname.endsWith('/messages')) return json({ id: 'one', status: 'working', can: ['send'] });
    const { searchParams: q } = url;
    if (q.get('after')) {
      const from = at(q.get('after'));
      const to = Math.min(all.length, from + 500);
      return json({ messages: all.slice(from, to).map((_, i) => message(from + i)), cursor: `s.${to}`, more: to < all.length });
    }
    if (q.get('before')) await net.before;
    const to = q.get('before') ? at(q.get('before')) : all.length;
    const from = Math.max(0, to - Number(q.get('last')));
    return json({ messages: all.slice(from, to).map((_, i) => message(from + i)), cursor: `s.${to}`, older: from ? `s.${from}` : '', status: 'working' });
  };
  const open = async (path: string, { signal }: { signal: AbortSignal }) => {
    if (net.down) throw new Error('no network');
    const q = new URL(path, 'http://x').searchParams;
    let next = at(q.get('after'));
    const put = (on: ReadableStreamDefaultController<Uint8Array>, text: string) => on.enqueue(new TextEncoder().encode(text));
    const body = new ReadableStream<Uint8Array>({
      start(on) {
        if (all.length - next > Number(q.get('last'))) {
          put(on, 'event: anew\ndata: {}\n\n');
          return on.close();
        }
        const tell = () => {
          for (; next < all.length; next++) put(on, `event: message\nid: s.${next + 1}\ndata: ${JSON.stringify(message(next))}\n\n`);
        };
        const end = () => {
          wake.delete(tell);
          cuts.delete(end);
          try {
            on.error(new Error('cut'));
          } catch {}
        };
        put(on, 'event: status\ndata: {"status":"working"}\n\n');
        tell();
        wake.add(tell);
        cuts.add(end);
        signal.addEventListener('abort', end);
      },
    });
    return new Response(body, { headers: { 'content-type': 'text/event-stream' } });
  };
  return {
    net,
    cut: () => {
      net.down = true;
      for (const end of [...cuts]) end();
    },
    say: (...more: Said[]) => {
      all.push(...more);
      if (!net.down) for (const tell of [...wake]) tell();
    },
    line: (cache?: ChatCache, onChange: (state: ChatState) => void = () => {}) => {
      const line = new ChatLine({ session: 'one', ids: true, cache, ask: ask as never, open: open as never, onChange, onText: () => {} });
      line.start();
      return line;
    },
  };
}
const until = async (what: string, ok: () => boolean) => {
  for (let n = 0; !ok(); n++) {
    assert.ok(n < 1200, `never: ${what}`);
    await pause(5);
  }
};

test('a chat with long messages that is left while it is written has them all when it is opened again', async () => {
  const all = Array.from({ length: 40 }, (_, n) => long(n, 10_000));
  const fleet = server(all);
  const cache = cacheOn(new Map());
  const one = fleet.line(cache);
  await until('loaded', () => one.state.loaded);
  one.stop();
  const two = fleet.line(cache);
  await pause(300);
  for (let n = 0; two.state.older && n < 20; n++) await two.older();
  two.stop();
  assert.equal(numbers(two.state).join(), all.map((_, n) => n).join());
});

test('the same with the fleet out of reach: what is shown is in order and ends with what was seen', async () => {
  const fleet = server(Array.from({ length: 40 }, (_, n) => long(n, 10_000)));
  const cache = cacheOn(new Map());
  const one = fleet.line(cache);
  await until('loaded', () => one.state.loaded);
  await pause(300);
  // An agent that says much at once, and one leaves.
  fleet.say(...Array.from({ length: 45 }, (_, n) => long(40 + n, 10_000)));
  await until('all here', () => numbers(one.state).at(-1) === 84);
  one.stop();
  fleet.cut();
  const two = fleet.line(cache);
  const shown = numbers(two.state).at(-1);
  await two.older();
  two.stop();
  assert.ok(isRun(numbers(two.state)), `out of order: ${numbers(two.state)}`);
  assert.equal(shown, 84);
});

test('older ones that arrive after the shelf let its oldest go leave no hole', async () => {
  const all = Array.from({ length: 300 }, (_, n) => long(n, 1_000));
  const fleet = server(all);
  const cache = cacheOn(new Map(), { session: 60_000 });
  const one = fleet.line(cache);
  await until('loaded', () => one.state.loaded);
  await pause(100);
  let go = () => {};
  fleet.net.before = new Promise((done) => (go = done));
  const asked = one.older();
  await pause(50);
  fleet.say(...Array.from({ length: 95 }, (_, n) => long(300 + n, 1_000)));
  await pause(2_500);
  go();
  await asked;
  fleet.net.before = undefined;
  assert.ok(isRun(numbers(one.state)), `the open list: ${numbers(one.state)}`);
  one.stop();
  const two = fleet.line(cache);
  await pause(100);
  for (let n = 0; two.state.older && n < 30; n++) await two.older();
  two.stop();
  assert.ok(isRun(numbers(two.state)), `opened again: ${numbers(two.state)}`);
  assert.equal(numbers(two.state)[0], 0);
});

for (const state of ['waiting', undefined]) test(`one's message is ${state ?? 'taken'}, the line is cut and much comes: nothing is lost`, async () => {
  const all: Said[] = Array.from({ length: 10 }, (_, n) => long(n, 10));
  const fleet = server(all);
  const cache = cacheOn(new Map());
  const one = fleet.line(cache);
  await until('loaded', () => one.state.loaded);
  fleet.say({ ...long(10, 10), role: 'user', state } as Said, long(11, 10));
  await until('it is here', () => numbers(one.state).at(-1) === 11);
  fleet.cut();
  await pause(50);
  fleet.net.down = false;
  delete (all[10] as { state?: string }).state;
  all.push(...Array.from({ length: 150 }, (_, n) => long(12 + n, 10)));
  one.wake();
  await until('the end', () => numbers(one.state).at(-1) === 161);
  for (let n = 0; one.state.older && n < 20; n++) await one.older();
  one.stop();
  const has = new Set(numbers(one.state));
  assert.deepEqual(all.map((_, n) => n).filter((n) => !has.has(n)), [], 'these are lost');
  assert.ok(isRun(numbers(one.state)), 'out of order');
});

test('signed out while it fills: nothing is written any more', async () => {
  const map = new Map<string, string>();
  const fleet = server(Array.from({ length: 2_000 }, (_, n) => long(n, 300)));
  const cache = cacheOn(map);
  const one = fleet.line(cache);
  await pause(4_000);
  const pages = [...map.keys()].filter((key) => key.includes('page.')).length;
  assert.ok(pages > 1, `it fills: ${pages}`);
  cache.use(undefined);
  await pause(1_500);
  one.stop();
  assert.equal(map.size, 0);
  cache.use(ADA);
  assert.equal(cache.place('one').read(), undefined);
});

test('any order of opening, leaving, scrolling, saying, cutting and ending the app: always one run', async () => {
  const failed: string[] = [];
  await Promise.all(
    Array.from({ length: 80 }, async (_, seed) => {
      let r = seed * 7919 + 1;
      const random = (n: number) => (r = (r * 48271) % 2147483647) % n;
      const size = [10, 300, 1_500][seed % 3]!;
      let count = 30 + random(300);
      const fleet = server(Array.from({ length: count }, (_, n) => long(n, size)));
      let map = new Map<string, string>();
      const limits = { session: [30_000, 200_000, 2 << 20][random(3)]! };
      let cache = cacheOn(map, limits);
      const did: string[] = [];
      let wrong = '';
      const watch = (state: ChatState) => {
        if (!wrong && !isRun(numbers(state))) wrong = `seed ${seed}: ${did.join(' ')}: ${numbers(state)}`.slice(0, 700);
      };
      let line = fleet.line(cache, watch);
      for (let n = 0; n < 30 && !wrong; n++) {
        const what = random(7);
        did.push(['leave', 'older', 'say', 'say', 'much', 'cut', 'end'][what]!);
        if (what === 0) {
          line.stop();
          line = fleet.line(cache, watch);
        } else if (what === 1) void line.older();
        else if (what === 2 || what === 3) fleet.say(...Array.from({ length: 1 + random(8) }, () => long(count++, size)));
        else if (what === 4) fleet.say(...Array.from({ length: 50 + random(120) }, () => long(count++, size)));
        else if (what === 5) {
          fleet.cut();
          await pause(random(300));
          fleet.net.down = false;
          line.wake();
        } else {
          // Only what is in the store is left.
          map = new Map(map);
          line.stop();
          cache = cacheOn(map, limits);
          line = fleet.line(cache, watch);
        }
        watch(line.state);
        await pause(random(900));
      }
      line.wake();
      await pause(2_500);
      line.stop();
      if (!wrong && numbers(line.state).at(-1) !== count - 1) wrong = `seed ${seed}: ${did.join(' ')}: ends with ${numbers(line.state).at(-1)}, not ${count - 1}`;
      if (wrong) failed.push(wrong);
    }),
  );
  assert.deepEqual(failed, []);
});
