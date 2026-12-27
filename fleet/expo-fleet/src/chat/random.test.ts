import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type ChatStore } from './cache';
import { ChatLine } from './line';
import type { ChatState, FleetMessage } from './types';

// Whatever one does and whenever the app ends, a chat is one run without a hole and ends with the
// newest. All that waits here waits a tenth of its time, the line's own waiting too. The seeds are
// fixed; what falls between which two writes still depends on the machine a little.
const TENTH = 10;
const later = globalThis.setTimeout;
globalThis.setTimeout = ((go: () => void, ms = 0) => later(go, ms / TENTH)) as typeof setTimeout;

const ADA = { address: 'https://fleet.example.ts.net', login: 'ada@example.com' };
const storeOn = (map: Map<string, string>): ChatStore => ({
  get: (key) => map.get(key),
  set: (key, value) => void map.set(key, value),
  remove: (key) => void map.delete(key),
  keys: () => [...map.keys()],
});
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));
type Said = Partial<FleetMessage>;
const long = (n: number, size: number): Said => ({ text: `${n}:${'x'.repeat(size)}` });
const numbers = (state: ChatState) => state.entries.map(({ text }) => parseInt(text, 10));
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

/** A device. `end` gives what an app that ended at one of the last writes, any of them, leaves behind. */
function device(map: Map<string, string>, random: (n: number) => number, room = Infinity) {
  let left = random(12);
  let then: Map<string, string> | undefined;
  const bytes = () => [...map.values()].reduce((sum, { length }) => sum + length, 0);
  const wrote = () => {
    if (left-- === 0) then = new Map(map);
    if (left < -12) left = random(12);
  };
  const store: ChatStore = {
    ...storeOn(map),
    set: (key, value) => {
      if (room !== Infinity && bytes() - (map.get(key)?.length ?? 0) + value.length > room) throw new Error('full');
      map.set(key, value);
      wrote();
    },
    remove: (key) => {
      map.delete(key);
      wrote();
    },
  };
  return { store, end: () => then ?? new Map(map) };
}

const RUNS = 500;
const AT_ONCE = 50;
const SIZES = [10, 300, 1_500, 10_000, 16_000];

async function run(seed: number): Promise<string> {
  let r = seed * 7919 + 1;
  const random = (n: number) => (r = (r * 48271) % 2147483647) % n;
  const size = SIZES[seed % SIZES.length]!;
  const much = size < 10_000 ? 120 : 30;
  let count = 30 + random(much * 2);
  const fleet = server(Array.from({ length: count }, (_, n) => long(n, size)));
  const limits = { session: [30_000, 200_000, 2 << 20][random(3)]! };
  const room = random(5) === 0 ? 400_000 : Infinity;
  let on = device(new Map(), random, room);
  const opened = () => {
    const cache = new ChatCache(on.store, limits);
    cache.use(ADA);
    return cache;
  };
  let cache = opened();
  const did: string[] = [];
  let wrong = '';
  const watch = (state: ChatState) => {
    if (!wrong && !isRun(numbers(state))) wrong = `seed ${seed}: ${did.join(' ')}: ${numbers(state)}`.slice(0, 700);
  };
  let line = fleet.line(cache, watch);
  const say = (n: number) => fleet.say(...Array.from({ length: n }, () => long(count++, size)));
  for (let n = 0; n < 16 && !wrong; n++) {
    const what = random(8);
    did.push(['leave', 'older', 'say', 'say', 'much', 'cut', 'end', 'much, leave'][what]!);
    if (what === 1) void line.older();
    else if (what === 2 || what === 3) say(1 + random(8));
    else if (what === 4) say(much / 2 + random(much));
    else if (what === 5) {
      fleet.cut();
      await pause(random(300));
      fleet.net.down = false;
      line.wake();
    } else {
      if (what === 7) {
        say(much / 2 + random(much));
        await pause(random(40));
      }
      if (what === 6) on = device(on.end(), random, room);
      line.stop();
      if (what === 6) cache = opened();
      line = fleet.line(cache, watch);
    }
    watch(line.state);
    // Often nothing at all: then the next thing falls into the middle of a write.
    await pause(random(3) === 0 ? 0 : random(900));
  }
  const ends = (what: string, is: number | undefined, wants: number) => {
    if (!wrong && is !== wants) wrong = `seed ${seed}: ${did.join(' ')}: ${what} ${is}, not ${wants}`;
  };
  line.wake();
  for (let n = 0; !wrong && n < 600 && numbers(line.state).at(-1) !== count - 1; n++) await pause(50);
  ends('ends with', numbers(line.state).at(-1), count - 1);
  // Opened once more, all of it is there up to the first.
  line.stop();
  line = fleet.line(cache, watch);
  // When much came, the list begins anew with its end.
  for (let n = 0; !wrong && n < 600 && numbers(line.state).at(-1) !== count - 1; n++) await pause(50);
  for (let n = 0; !wrong && n < 2_000 && (!line.state.loaded || line.state.older); n++) {
    await line.older();
    await pause(10);
  }
  watch(line.state);
  ends('begins with', numbers(line.state)[0], 0);
  ends('opened again it ends with', numbers(line.state).at(-1), count - 1);
  line.stop();
  return wrong;
}

test(`${RUNS} orders of opening, leaving, scrolling, saying, cutting and ending the app: always one run`, async () => {
  // SEEDS=7 or SEEDS=100-199 does only those.
  const [from = 0, to = from] = process.env.SEEDS?.split('-').map(Number) ?? [0, RUNS - 1];
  const seeds = Array.from({ length: to - from + 1 }, (_, n) => from + n);
  const failed: string[] = [];
  await Promise.all(
    Array.from({ length: AT_ONCE }, async () => {
      for (let seed = seeds.shift(); seed !== undefined; seed = seeds.shift()) {
        const wrong = await run(seed);
        if (wrong) failed.push(wrong);
      }
    }),
  );
  assert.deepEqual(failed, []);
});
