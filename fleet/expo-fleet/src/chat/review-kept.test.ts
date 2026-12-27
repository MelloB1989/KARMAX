import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatCache, type ChatStore, type Kept } from './cache';
import { ChatLine } from './line';

// From a review of what makes a kept chat stay, and what makes it go.

const ME = { address: 'https://fleet.example.ts.net', login: 'ada@example.com' };
const KEPT: Kept = {
  entries: [{ id: 'm1', role: 'user', text: 'a private word', at: 1, done: true, cursor: 't.9' }],
  cursor: 't.9',
  older: false,
};

function device() {
  const map = new Map<string, string>();
  const store: ChatStore = {
    get: (key) => map.get(key),
    set: (key, value) => void map.set(key, value),
    remove: (key) => void map.delete(key),
    keys: () => [...map.keys()],
  };
  const cache = new ChatCache(store);
  cache.use(ME);
  return { cache, map, store };
}
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));

test('one refusal of the open chat takes nothing from the device: once can be a mistake', async () => {
  const { cache, map } = device();
  cache.place('one').write(KEPT);
  const refuse = async () => Response.json({ error: 'not on the tailnet' }, { status: 403 });
  const line = new ChatLine({ session: 'one', ids: false, cache, ask: refuse, open: refuse as never, onChange: () => {}, onText: () => {} } as never);
  line.start();
  await pause(60);
  line.stop();
  // The fleet knows who asks again, and the chat is still in the list.
  cache.use(ME);
  cache.keepOnly(['one']);
  assert.match([...map.values()].join(), /a private word/);
  // It is on the device, and shown only once this chat itself may be read again.
  assert.equal(cache.place('one').read(), undefined);
});

test('a chat that is missing in the last list before a restart and the first after it is gone', () => {
  const { cache, store } = device();
  cache.place('one').write(KEPT);
  cache.keepOnly([]);
  // The app is opened again: one list at a time is all it reads, each day.
  const next = new ChatCache(store);
  next.use(ME);
  next.keepOnly([]);
  assert.equal(next.place('one').read(), undefined);
});

test('a fleet that does not know who asks for five seconds does not cost the open chat', async () => {
  const { cache, map } = device();
  cache.place('one').write(KEPT);
  const refuse = async () => Response.json({ error: 'not on the tailnet' }, { status: 403 });
  const line = new ChatLine({ session: 'one', ids: false, cache, ask: refuse, open: refuse as never, onChange: () => {}, onText: () => {} } as never);
  line.start();
  await pause(5_000);
  line.stop();
  // Hidden is right; the copy itself waits until the refusal is more than a hiccup.
  assert.ok([...map.values()].join().includes('a private word'));
});
