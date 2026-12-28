import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type CacheLimits, type ChatStore } from './cache';
import { ChatCache as Cache1 } from './review-old/cache-1';
import { ChatCache as Cache3 } from './review-old/cache-3';
import { ChatLine } from './line';
import type { ChatState, FleetMessage } from './types';

// Lines that are left, cut or slow while the shelf changes: nothing is lost and there is no hole.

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


// The third look: the first start after the update, with what an app of format 1 or 3 left.
const BOB = { ...ADA, login: 'bob@example.com' };
const old = (Old: typeof Cache1 | typeof Cache3, whose: typeof ADA, name: string) => {
  const map = new Map<string, string>([['chat-last of the app', 'stays']]);
  const cache = new Old(storeOn(map));
  cache.use(whose);
  for (const id of ['one', 'two']) {
    const entries = Array.from({ length: 150 }, (_, n) => ({ id: `${name}-${id}-${n}`, role: 'assistant' as const, text: `${n}:${name}${'x'.repeat(900)}`, at: 1, done: true, cursor: `s.${n + 1}` }));
    const place = cache.place(id);
    for (let n = 0; (place.write({ entries, cursor: 's.150', older: false }) as boolean | void) === true && n < 99; n++);
  }
  assert.ok([...map.values()].join().includes(name), 'the old app has kept it');
  return map;
};
const versions = [['1', Cache1], ['3', Cache3]] as const;

for (const [version, Old] of versions) {
  test(`from format ${version}: a chat opens whole, is kept anew, and nothing of the old one is left`, async () => {
    const map = old(Old, ADA, 'OLD');
    const all = Array.from({ length: 300 }, (_, n) => long(n, 900));
    const fleet = server(all);
    const one = fleet.line(cacheOn(map));
    await until('loaded', () => one.state.loaded);
    for (let n = 0; one.state.older && n < 30; n++) await one.older();
    assert.equal(numbers(one.state).join(), all.map((_, n) => n).join());
    one.stop();
    await pause(300);
    assert.ok(![...map].join().includes('OLD'));
    assert.ok([...map.keys()].every((key) => key.startsWith('fleet-chat.4.') || key === 'chat-last of the app'));
    assert.equal(map.get('chat-last of the app'), 'stays');
    fleet.cut();
    const two = fleet.line(cacheOn(map));
    assert.ok(isRun(numbers(two.state)) && numbers(two.state).at(-1) === 299);
    two.stop();
  });

  test(`from format ${version}: the app ends at any step of its first start, or the store fails there: no old message is shown, nobody else's`, () => {
    for (const whose of [ADA, BOB])
      for (const fails of [false, true])
        for (let end = 0; end < 40; end++) {
          const map = old(Old, BOB, 'OLD');
          const good = storeOn(map);
          let steps = 0;
          const step = () => {
            // Ended: nothing goes through any more. Failing: this one only.
            if (fails ? steps++ === end : steps++ >= end) throw new Error('no');
          };
          const first = new ChatCache({ ...good, set: (k, v) => (step(), good.set(k, v)), remove: (k) => (step(), good.remove(k)) });
          first.use(whose);
          const entry = (n: number) => ({ id: `n${n}`, role: 'assistant' as const, text: `${n}:NEW`, at: 1, done: true, cursor: `s.${n}` });
          first.place('one').write({ entries: [entry(1), entry(2)], cursor: 's.2', older: false });
          for (const cache of [first, cacheOn(map)])
            for (const id of ['one', 'two']) {
              const has = cache.place(id).read();
              assert.ok(!has || has.entries.every(({ text }) => text.endsWith('NEW')), `ended at ${end}`);
              if (has) assert.equal(has.cursor, has.entries.at(-1)?.cursor);
            }
          assert.ok(![...map].join().includes('OLD'), `ended at ${end}: the old one stays after the second start`);
        }
  });
}

test('opened again at once, while the line before still writes, and the fleet is back later: nothing lost', async () => {
  const all = Array.from({ length: 40 }, (_, n) => long(n, 10_000));
  const fleet = server(all);
  const cache = cacheOn(new Map());
  const one = fleet.line(cache);
  await until('loaded', () => one.state.loaded);
  await pause(300);
  fleet.say(...Array.from({ length: 45 }, (_, n) => long(40 + n, 10_000)));
  await until('all here', () => numbers(one.state).at(-1) === 84);
  one.stop();
  fleet.cut();
  const two = fleet.line(cache);
  assert.ok(isRun(numbers(two.state)));
  await pause(400);
  fleet.net.down = false;
  two.wake();
  await until('caught up', () => numbers(two.state).at(-1) === 84);
  fleet.say(long(85, 10_000), long(86, 10_000));
  await until('and on', () => numbers(two.state).at(-1) === 86);
  assert.ok(isRun(numbers(two.state)));
  two.stop();
  await pause(400);
  const three = fleet.line(cache);
  await until('live', () => numbers(three.state).at(-1) === 86);
  for (let n = 0; three.state.older && n < 30; n++) await three.older();
  three.stop();
  assert.equal(numbers(three.state).join(), all.map((_, n) => n).join());
});
