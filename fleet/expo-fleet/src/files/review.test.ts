import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Ask } from '../chat/types';
import { FleetFiles } from './fleet-files';
import type { FileDevice, FilesOffer } from './types';

// Findings of a review: each of these fails until the finding is closed.

const OFFER: FilesOffer = { max_bytes: 1000, max_per_message: 3 };
const ask: Ask = async (path) =>
  path === '/v1/files' ? Response.json({ id: 'f1', put: { url: 'https://store.example/f1' } }, { status: 201 }) : Response.json({});

function disk() {
  const kept = new Map<string, string>();
  const store = {
    get: (key: string) => kept.get(key),
    set: (key: string, value: string) => void kept.set(key, value),
    remove: (key: string) => void kept.delete(key),
    keys: () => [...kept.keys()],
  };
  return { kept, store };
}

function device(change: Partial<FileDevice> = {}): FileDevice {
  const own = new Set<string>();
  return {
    keep: async ({ name, type = 'text/plain' }, id) => {
      own.add(id);
      return { own: id, name, type, size: 3 };
    },
    uri: (id) => `mem:${id}`,
    has: (id) => own.has(id),
    sha256: async () => 'a'.repeat(64),
    put: async () => 200,
    drop: (id) => void own.delete(id),
    shelve: () => {},
    shelved: () => undefined,
    fetch: async () => ({ uri: 'mem:x' }),
    ...change,
  };
}

const ready = async (tray: ReturnType<FleetFiles['tray']>) => {
  for (let n = 0; n < 200 && tray.current()[0]?.state !== 'ready'; n++) await new Promise((go) => setTimeout(go, 5));
  assert.equal(tray.current()[0]?.state, 'ready');
  return tray.current().map(({ id }) => id);
};

test('a phone without room for the copy still sends the message with its file', async () => {
  const full = device({ shelve: () => { throw new Error('no space left on device'); } });
  let n = 0;
  const tray = new FleetFiles({ ask, device: full, store: disk().store, newId: () => `own-${n++}` }).tray('chat');
  tray.serve('chat', OFFER);
  tray.add([{ uri: 'one', name: 'a.txt' }]);
  const ids = await ready(tray);
  let taken: unknown;
  assert.doesNotThrow(() => (taken = tray.take('m1', 'Look', ids)));
  assert.equal((taken as unknown[]).length, 1);
});

test('somebody else on this phone does not get the words of the one before', async () => {
  const { store } = disk();
  let n = 0;
  const newId = () => `own-${n++}`;
  const first = new FleetFiles({ ask, device: device(), store, newId }).tray('chat');
  first.serve('chat', OFFER);
  first.add([{ uri: 'one', name: 'a.txt' }]);
  first.take('m1', 'only for me', await ready(first));
  // Another login at the same fleet, without a sign-out in between: a device folder of their own, the same store.
  const second = new FleetFiles({ ask, device: device(), store, newId }).tray('chat');
  second.serve('chat', OFFER);
  assert.equal(second.settle([]), undefined);
});

test('two taps on "send again" while the files are checked give one message, not two', async () => {
  let n = 0;
  const tray = new FleetFiles({ ask, device: device(), store: disk().store, newId: () => `own-${n++}` }).tray('chat');
  tray.serve('chat', OFFER);
  tray.add([{ uri: 'one', name: 'a.txt' }]);
  tray.take('m1', 'Look', await ready(tray));
  tray.sent('m1', 'failed');
  const taps = await Promise.all([tray.again('m1'), tray.again('m1')]);
  assert.equal(taps.filter(Boolean).length, 1);
});
