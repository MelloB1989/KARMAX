import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Ask } from '../chat/types';
import { FleetFiles } from './fleet-files';
import { forgetPlace } from './place';
import type { FileDevice, FilesOffer } from './types';

// A second review: the first two hold, the one with the film fails until the finding is closed.

const OFFER: FilesOffer = { max_bytes: 1000, max_per_message: 3 };
const pause = (ms: number) => new Promise((go) => setTimeout(go, ms));

function phone(put: FileDevice['put'], ask: Ask) {
  const kept = new Map<string, string>();
  const own = new Set<string>();
  const store = {
    get: (key: string) => kept.get(key),
    set: (key: string, value: string) => void kept.set(key, value),
    remove: (key: string) => void kept.delete(key),
    keys: () => [...kept.keys()],
  };
  const device: FileDevice = {
    keep: async ({ name, type = 'text/plain' }, id) => {
      own.add(id);
      return { own: id, name, type, size: 3 };
    },
    uri: (id) => `mem:${id}`,
    has: (id) => own.has(id),
    sha256: async () => 'a'.repeat(64),
    put,
    drop: (id) => void own.delete(id),
    shelve: () => {},
    shelved: () => undefined,
    fetch: async () => ({ uri: 'mem:x' }),
  };
  let n = 0;
  const make = () => new FleetFiles({ whose: 'ada', ask, device, store, newId: () => `own-${n++}` });
  return { kept, make };
}

const server: Ask = async (path) =>
  path === '/v1/files' ? Response.json({ id: 'f1', put: { url: 'https://store.example/f1' } }, { status: 201 }) : Response.json({});

test('somebody else comes while a file is on its way: it waits for the one it belongs to', async () => {
  const { make } = phone(
    (_own, _url, _headers, _part, signal) => new Promise((_, no) => signal.addEventListener('abort', () => no(new Error('stopped')))),
    server,
  );
  const files = make();
  const tray = files.tray('chat');
  tray.serve('chat', OFFER);
  tray.add([{ uri: 'one', name: 'a.txt' }]);
  await pause(30);
  assert.notEqual(tray.current()[0]?.state, 'ready');
  files.close();
  await pause(30);
  assert.equal(make().tray('chat').current().length, 1);
});

test('somebody else comes while a failed message is tried again: its words and files wait', async () => {
  let slow = false;
  const ask: Ask = async (path, options) => {
    if (slow) await pause(30);
    return server(path, options);
  };
  const { make } = phone(async () => 200, ask);
  const files = make();
  const tray = files.tray('chat');
  tray.serve('chat', OFFER);
  tray.add([{ uri: 'one', name: 'a.txt' }]);
  await pause(50);
  tray.take('m1', 'Look', tray.current().map(({ id }) => id));
  tray.sent('m1', 'failed');
  slow = true;
  const again = tray.again('m1');
  files.close();
  await again;
  await pause(30);
  assert.deepEqual(make().tray('chat').unsettled, ['m1']);
});

test('a film chosen as a file has no place in it either', () => {
  const box = (kind: string, ...inside: Buffer[]) => {
    const all = Buffer.concat(inside);
    const head = Buffer.alloc(8);
    head.writeUInt32BE(all.length + 8);
    head.write(kind, 4, 'latin1');
    return Buffer.concat([head, all]);
  };
  const place = '+12.9716+077.5946/';
  const film = Buffer.concat([box('ftyp', Buffer.from('qt  \0\0\0\0qt  ')), box('moov', box('udta', box('\xa9xyz', Buffer.from([0, place.length, 0, 0]), Buffer.from(place))))]);
  forgetPlace({
    size: film.length,
    read: (at, length) => new Uint8Array(film.subarray(at, at + length)),
    write: (at, bytes) => void film.set(bytes, at),
  });
  assert.ok(!film.includes(place));
});
