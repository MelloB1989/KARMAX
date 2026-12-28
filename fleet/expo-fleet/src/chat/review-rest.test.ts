import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type ChatStore } from './cache';
import { ChatLine } from './line';

// From a review of what a refusal means while nobody knows who looks.

test('refused while nobody knows who looks, an open chat is asked for again like any other', async () => {
  const map = new Map<string, string>();
  const store: ChatStore = { get: (key) => map.get(key), set: (key, value) => void map.set(key, value), remove: (key) => void map.delete(key), keys: () => [...map.keys()] };
  const cache = new ChatCache(store);
  cache.use({ address: 'https://fleet.example.ts.net', login: 'ada@example.com' });
  cache.place('one').write({ entries: [{ id: 'm1', role: 'user', text: 'a private word', at: 1, done: true, cursor: 't.9' }], cursor: 't.9', older: false });
  let asked = 0;
  const refuse = async () => {
    asked += 1;
    return Response.json({ error: 'not on the tailnet' }, { status: 403 });
  };
  const line = new ChatLine({ session: 'one', ids: false, cache, ask: refuse, open: refuse as never, onChange: () => {}, onText: () => {} } as never);
  // The board was refused a moment before.
  cache.rest();
  line.start();
  await new Promise((go) => setTimeout(go, 100));
  const first = asked;
  await new Promise((go) => setTimeout(go, 3_500));
  line.stop();
  assert.ok([...map.values()].join().includes('a private word'), 'the copy stays');
  assert.ok(asked > first, 'it is asked once more');
});
