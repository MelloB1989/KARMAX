import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { after, before, beforeEach, test } from 'node:test';
import { createFleet } from '../../../expo-chat/demo/server.mjs';
import { ChatLine } from '../chat/line';
import { startChat } from '../chat/start';
import type { Ask, ChatState, FleetFile } from '../chat/types';
import { aboutFleet } from './about';
import { arrivedAt } from './arrived';
import { FleetFiles } from './fleet-files';
import { FileShelf, filesOf } from './pictures';
import { FileTray } from './tray';
import type { FileDevice, FilesOffer, FileStore } from './types';

let fleet: ReturnType<typeof createFleet>;
let base = '';
let served: NonNullable<ReturnType<typeof createFleet>['files']>;
let offer: FilesOffer;
before(async () => {
  fleet = createFleet({ pace: 0.02, files: { max_bytes: 1000, max_per_message: 3, types: ['image/jpeg', 'text/plain'] } });
  served = fleet.files as typeof served;
  base = await fleet.listen();
  offer = (await aboutFleet(ask)).files as FilesOffer;
});
after(() => fleet.close());

let offline = false;
let asked: string[] = [];
const ask: Ask = async (path, { method = 'GET', body, signal } = {}) => {
  asked.push(`${method} ${path.replace(/file-\w+/, 'ID')}`);
  if (offline) throw new Error('no network');
  return fetch(base + path, { method, signal, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
};

/** A phone in memory: `own` is what is on it, `kept` what the app wrote down. */
function phone() {
  const own = new Map<string, Buffer>();
  const shelf = new Map<string, string>();
  const kept = new Map<string, string>();
  const parts: number[] = [];
  const device: FileDevice = {
    keep: async ({ uri, name, type = 'text/plain' }, id) => {
      if (uri === 'broken') throw new Error('cannot read');
      own.set(id, Buffer.from(uri));
      return { own: id, name, type, size: Buffer.byteLength(uri) };
    },
    uri: (id) => `mem:${id}`,
    has: (id) => own.has(id),
    sha256: async (id) => createHash('sha256').update(own.get(id) as Buffer).digest('hex'),
    put: async (id, url, headers, onPart, signal) => {
      if (offline) throw new Error('no network');
      onPart(0.5);
      parts.push(0.5);
      return (await fetch(url, { method: 'PUT', headers, body: new Uint8Array(own.get(id) as Buffer), signal })).status;
    },
    drop: (id) => void own.delete(id),
    shelve: (id, file) => void shelf.set(file.id, String(own.get(id))),
    shelved: ({ id }) => (shelf.has(id) ? { uri: `shelf:${id}` } : undefined),
    fetch: async (url, { id }) => {
      shelf.set(id, await (await fetch(url)).text());
      return { uri: `shelf:${id}` };
    },
  };
  const store: FileStore = { get: (key) => kept.get(key), set: (key, value) => void kept.set(key, value), remove: (key) => void kept.delete(key) };
  let n = 0;
  const tray = (chat: string | undefined, pauses = [5, 5, 5], task?: string, asks: Ask = ask) => {
    const made = new FileTray({ key: 'files:a', ask: asks, device, store, newId: () => `own-${n++}`, pauses });
    if (chat !== undefined) made.serve(chat, offer, task);
    return made;
  };
  return { own, shelf, kept, device, tray, parts };
}
const until = async (what: string, is: () => boolean) => {
  for (const end = Date.now() + 5000; !is(); ) {
    if (Date.now() > end) assert.fail(`it never came to: ${what}`);
    await new Promise((go) => setTimeout(go, 5));
  }
};
const states = (tray: FileTray) => tray.current().map(({ state, trouble }) => trouble ?? state).join();
const text = (uri: string, name = 'a.txt', type = 'text/plain') => ({ uri, name, type });

beforeEach(() => {
  offline = false;
  asked = [];
  Object.assign(served, { away: false, cut: 0, linkMs: 900_000, puts: [] });
});

test('a server without files, and an older one, have no offer', async () => {
  const without = createFleet({ files: null });
  const at = await without.listen();
  assert.deepEqual(await aboutFleet((path) => fetch(at + path)), {});
  without.close();
  assert.deepEqual((await aboutFleet(async () => Response.json({ version: '1' }))).files, undefined);
  assert.equal(offer.max_per_message, 3);
});

test('several are uploaded, a message takes them, and the chat shows them once', async () => {
  const { tray: make, own, shelf, kept, parts, device } = phone();
  const [chat] = [...fleet.sessions.values()].filter(({ kind }) => kind === 'agent').map(({ id }) => id) as [string];
  const tray = make(chat);
  tray.add([text('one'), text('two', 'b.jpg', 'image/jpeg'), text('three')]);
  await until('three are ready', () => states(tray) === 'ready,ready,ready');
  assert.equal(parts.length, 3);
  const files = tray.take('m1', '', tray.current().map(({ id }) => id));
  assert.equal(files?.length, 3);
  assert.equal(tray.current().length, 0);

  let state: ChatState | undefined;
  const line = new ChatLine({ session: chat, ids: true, ask, open: async () => { throw new Error('no stream'); }, settled: () => {}, onChange: (now: ChatState) => (state = now), onText: () => {} } as never);
  line.start();
  await until('loaded', () => Boolean(state?.loaded));
  // Without a word: only the files say that it is the same message.
  assert.deepEqual(await line.send('m1', '', undefined, files), { ok: true });
  tray.sent('m1', 'arrived');
  await until('it is there', () => state?.entries.some((one) => one.files?.length === 3 && one.sent === 'sent') ?? false);
  assert.equal(state?.entries.filter((one) => one.files?.length).length, 1);
  line.stop();
  assert.deepEqual([own.size, kept.size, shelf.size], [0, 0, 3]);
  assert.deepEqual((await filesOf(ask, chat)).length, 3);

  // Another phone has none of them.
  const other = phone();
  const pictures = new FileShelf(ask, other.device);
  pictures.want(files as never);
  await until('fetched', () => Object.keys(pictures.current()).length === 3);
  assert.deepEqual([...other.shelf.values()].sort(), ['one', 'three', 'two']);
  asked = [];
  pictures.want(files as never);
  await new FileShelf(ask, device).get((files as never)[0]);
  assert.deepEqual(asked, [], 'what is on the phone is not asked for');
});

test('a picture that is gone says so, one without a network comes later', async () => {
  const { device } = phone();
  const pictures = new FileShelf(ask, device);
  pictures.want([{ id: 'file-none', name: 'x' }]);
  await until('gone', () => pictures.current()['file-none'] === '');
  offline = true;
  const [there] = [...served.all.values()].filter(({ ready }) => ready) as [{ id: string; name: string }];
  pictures.want([there]);
  await new Promise((go) => setTimeout(go, 50));
  assert.equal(pictures.current()[there.id], undefined);
  offline = false;
  pictures.wake();
  await until('there', () => Boolean(pictures.current()[there.id]));
});

test('what cannot go says why, and does not hold the others', async () => {
  const { tray: make } = phone();
  const tray = make('');
  assert.deepEqual(tray.add([text('x'.repeat(1001)), text('{}', 'a.exe', 'application/x-thing'), text('broken'), text('fourth')]), { left: 1 });
  await until('all failed', () => states(tray) === 'too-large,type,unreadable');
  assert.deepEqual(asked, [], 'the server is not asked');
  tray.remove(tray.current()[0]?.id as string);
  tray.add([text('')]);
  await until('empty', () => states(tray).endsWith('empty'));
  tray.remove(tray.current()[2]?.id as string);
  tray.add([text('good')]);
  await until('the good one', () => states(tray).endsWith('ready'));
});

test('without a network it tries again, then says so, and goes on when it is back', async () => {
  const { tray: make } = phone();
  const tray = make('');
  offline = true;
  tray.add([text('one')]);
  await until('failed', () => states(tray) === 'offline');
  assert.equal(asked.length, 4);
  offline = false;
  tray.wake();
  await until('ready', () => states(tray) === 'ready');
});

test('a store that is away keeps the draft; retry sends it', async () => {
  const { tray: make } = phone();
  const tray = make('');
  served.away = true;
  tray.add([text('one')]);
  await until('failed', () => states(tray) === 'store');
  served.away = false;
  tray.retry(tray.current()[0]?.id as string);
  await until('ready', () => states(tray) === 'ready');
});

test('an upload cut in the middle, and a link that ended, begin again by themselves', async () => {
  const { tray: make } = phone();
  const tray = make('');
  served.cut = 1;
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  // The link is over before the bytes are there: the store refuses it.
  served.linkMs = -1;
  tray.add([text('two')]);
  await until('refused once', () => asked.filter((one) => one === 'POST /v1/files').length >= 3);
  served.linkMs = 900_000;
  await until('both', () => states(tray) === 'ready,ready');
});

test('the app is ended in the middle: the draft is there, and nothing is uploaded twice', async () => {
  const { tray: make, own } = phone();
  const first = make('');
  first.add([text('one'), text('two')]);
  await until('ready', () => states(first) === 'ready,ready');
  offline = true;
  first.add([text('three')]);
  await until('copied', () => own.size === 3);
  first.remove('nobody');
  const puts = served.puts.length;
  offline = false;
  const second = make('');
  assert.deepEqual(second.current().map(({ name }) => name), ['a.txt', 'a.txt', 'a.txt']);
  await until('all ready', () => states(second) === 'ready,ready,ready');
  assert.ok(served.puts.length - puts <= 2, 'only the third went up');
  assert.equal(new Set(served.puts).size, served.puts.length);
});

test('ended while a message was on its way: it has arrived, or it waits for a press and goes with its id', async () => {
  for (const arrived of [true, false]) {
    const { tray: make, own } = phone();
    const first = make('');
    first.add([text('one')]);
    await until('ready', () => states(first) === 'ready');
    const files = first.take('m1', 'Look at this', [first.current()[0]?.id as string]);
    assert.deepEqual(await first.settle([]), [], 'in the same run it is still on its way');
    const second = make('');
    assert.equal(second.current().length, 0);
    const unsent = await second.settle(arrived ? [files?.[0]?.id as string] : ['another']);
    assert.deepEqual(unsent, arrived ? [] : [{ id: 'm1', text: 'Look at this', files, at: unsent[0]?.at }]);
    if (!arrived) assert.ok(Math.abs(Date.now() - (unsent[0]?.at ?? 0)) < 10_000, 'with the time it was sent');
    assert.equal(own.size, arrived ? 0 : 1);
    assert.deepEqual(second.unsettled, arrived ? [] : ['m1']);
    if (arrived) continue;
    assert.deepEqual(await second.again('m1'), files, 'the same id and the same files');
    second.sent('m1', 'arrived');
    assert.deepEqual([await second.settle([]), second.holds('m1')], [[], false], 'once');
  }
});

test('a new chat takes files that were for none, and those of another chat are uploaded again', async () => {
  const { tray: make } = phone();
  const tray = make('');
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  const files = tray.take('n1', 'New', [tray.current()[0]?.id as string]);
  const started = await startChat(ask, { id: 'n1', text: 'New', files: files?.map(({ id }) => id), profile: 'helper' });
  assert.ok(started.ok);
  tray.sent('n1', 'arrived');
  assert.equal(served.all.get(files?.[0]?.id as string).chat, started.ok && started.session.id);

  tray.add([text('two')]);
  await until('ready', () => states(tray) === 'ready');
  const before = served.puts.length;
  tray.serve('agent-x', offer);
  await until('again', () => served.puts.length === before + 1 && states(tray) === 'ready');
  assert.equal([...served.all.values()].at(-1).chat, 'agent-x');
  // The agent begins another task: the file was for the last one.
  tray.serve('agent-x', offer, 'task-1');
  await until('for the task', () => states(tray) === 'ready');
  const then = served.puts.length;
  tray.serve('agent-x', offer, 'task-2');
  await until('for the next', () => served.puts.length === then + 1 && states(tray) === 'ready');
});

test('one that did not go is at the field again, and one taken away stops', async () => {
  const { tray: make, own } = phone();
  const tray = make('');
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  const id = tray.current()[0]?.id as string;
  assert.equal(tray.take('m', 't', [id, 'nobody']), undefined);
  tray.take('m', 't', [id]);
  assert.equal(await tray.again('m'), undefined, 'it is on its way');
  assert.equal(tray.onItsWay('m'), true);
  tray.sent('m', 'failed');
  // It failed, and the server threw the file away: a second try has it again.
  const [old] = ((await tray.again('m')) ?? []) as FleetFile[];
  assert.ok(old);
  assert.equal(await tray.again('m'), undefined, 'a second press');
  tray.sent('m', 'failed');
  served.all.delete(old.id);
  const [new_] = ((await tray.again('m')) ?? []) as FleetFile[];
  assert.ok(new_ && new_.id !== old.id);
  tray.sent('m', 'failed');
  offline = true;
  assert.equal(await tray.again('m'), undefined);
  assert.equal(tray.onItsWay('m'), false);
  offline = false;
  served.all.delete(new_.id);
  tray.sent('m', 'back');
  await until('ready anew', () => states(tray) === 'ready');
  tray.add([text('two')]);
  await until('copied', () => own.size === 2);
  tray.remove(tray.current()[1]?.id as string);
  await new Promise((go) => setTimeout(go, 60));
  assert.equal(states(tray), 'ready');
  assert.equal(own.size, 1);
});

test('signed out: nothing stays, and what was on its way does not come back', async () => {
  const { own, shelf, kept, device } = phone();
  shelf.set('of-others', 'a picture');
  const store = { get: (key: string) => kept.get(key), set: (key: string, value: string) => void kept.set(key, value), remove: (key: string) => void kept.delete(key), keys: () => [...kept.keys()] };
  const files = new FleetFiles({ whose: 'ram', ask, store, newId: () => 'x', device: { ...device, clearDrafts: () => own.clear(), clearShelf: () => shelf.clear() } });
  const tray = files.tray('a');
  assert.equal(files.tray('a'), tray);
  tray.serve('', await files.offer());
  kept.set('other', 'stays');
  tray.add([text('one')]);
  await until('copied', () => own.size === 1);
  files.clear();
  await new Promise((go) => setTimeout(go, 80));
  assert.deepEqual([own.size, shelf.size, [...kept.keys()]], [0, 0, ['other']]);
});

test('a lost right: what came with messages goes, also what is being fetched, and one\'s own stays', async () => {
  const { own, shelf, kept, device } = phone();
  const store = { get: (key: string) => kept.get(key), set: (key: string, value: string) => void kept.set(key, value), remove: (key: string) => void kept.delete(key), keys: () => [...kept.keys()] };
  let answer = () => {};
  const slow: Ask = async (path, options) => {
    if (path.startsWith('/v1/files/of-')) {
      await new Promise<void>((go) => (answer = go));
      return new Response(JSON.stringify({ get: { url: 'data:,late' } }));
    }
    return ask(path, options);
  };
  shelf.set('there', 'a picture');
  let n = 0;
  const files = new FleetFiles({ whose: 'ram', ask: slow, store, newId: () => `y${n++}`, device: { ...device, clearDrafts: () => own.clear(), clearShelf: () => shelf.clear() } });
  const tray = files.tray('a');
  tray.serve('', await files.offer());
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  files.shelf.want([{ id: 'there', name: 'a' }, { id: 'of-others', name: 'b' }] as never);
  await until('shown', () => Boolean(files.shelf.current().there));
  let told = 0;
  files.shelf.subscribe(() => (told += 1));
  files.clearShelf();
  answer();
  await until('told', () => told > 0);
  await new Promise((go) => setTimeout(go, 60));
  files.shelf.wake();
  assert.deepEqual([shelf.size, files.shelf.current()], [0, {}]);
  assert.deepEqual([own.size, states(tray), files.tray('a') === tray], [1, 'ready', true]);
  // Read again, once one may.
  files.shelf.want([{ id: 'of-others', name: 'b' }] as never);
  await new Promise((go) => setTimeout(go, 20));
  answer();
  await until('fetched anew', () => Boolean(files.shelf.current()['of-others']));

  files.clearDrafts();
  assert.deepEqual([own.size, shelf.size, kept.size], [0, 1, 0]);
});

test('one that failed says so when the chat is opened anew', async () => {
  const { tray: make } = phone();
  const tray = make('');
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  tray.take('m', 'Look', [tray.current()[0]?.id as string]);
  tray.sent('m', 'failed');
  // Sent again from its bubble it is on its way once more.
  assert.equal((await tray.again('m'))?.length, 1);
  assert.deepEqual(await tray.settle([]), []);
  tray.sent('m', 'failed');
  assert.equal(make('').unsettled.length, 1);
  assert.deepEqual((await make('').settle([])).map(({ id }) => id), ['m']);
});

test('the chat went on by many pages while the app was ended: the server is asked, and nothing is sent twice', async () => {
  const session = [...fleet.sessions.values()].find(({ kind }) => kind === 'agent') as { id: string; messages: unknown[] };
  for (const arrived of [true, false]) {
    const { tray: make } = phone();
    const first = make(session.id);
    first.add([text('one')]);
    await until('ready', () => states(first) === 'ready');
    const files = first.take('m1', 'Look', [first.current()[0]?.id as string]);
    if (arrived) session.messages.push({ id: 'far', role: 'user', text: 'Look', time: new Date().toISOString(), files });
    for (let n = 0; n < 350; n++) session.messages.push({ id: `later-${arrived}-${n}`, role: 'assistant', text: 'x', time: new Date().toISOString() });
    const second = make(session.id);
    offline = true;
    assert.deepEqual(await second.settle([]), [], 'nobody answers: it is not known');
    assert.equal(second.unsettled.length, 1);
    assert.equal(second.current().length, 0);
    offline = false;
    const gone = new AbortController();
    gone.abort();
    assert.deepEqual(await second.settle([], gone.signal), [], 'the screen was left');
    assert.equal(second.unsettled.length, 1);
    assert.deepEqual((await second.settle([])).map(({ id, text }) => [id, text]), arrived ? [] : [['m1', 'Look']]);
    assert.equal(second.unsettled.length, arrived ? 0 : 1);
  }
});

test('a server that knows whether a file was sent is believed, and one for no chat yet tells it by its chat', async () => {
  const answer = (facts: object, status = 200): Ask => async () => Response.json(facts, { status });
  const of = (at: string) => ({ chat: 'c', watch: false, files: [{ server: 'f', at }] });
  assert.equal(await arrivedAt(answer({ chat: 'c', sent: true }), of('c')), true);
  assert.equal(await arrivedAt(answer({ chat: 'c', sent: false }), of('c')), false);
  assert.equal(await arrivedAt(answer({ chat: 'new', sent: false }), { ...of(''), when: Date.now() }), undefined, 'not yet');
  assert.equal(await arrivedAt(answer({ chat: 'new', sent: false }), of('')), false);
  assert.equal(await arrivedAt(answer({ chat: 'new' }), of('')), true);
  assert.equal(await arrivedAt(answer({ chat: '' }), of('')), false);
  assert.equal(await arrivedAt(answer({}, 404), of('c')), false);
  assert.equal(await arrivedAt(answer({}, 503), of('c')), undefined);
});

test('somebody else for a while: the uploads end, and the draft waits for who it belongs to', async () => {
  const { own, kept, device } = phone();
  const store = { get: (key: string) => kept.get(key), set: (key: string, value: string) => void kept.set(key, value), remove: (key: string) => void kept.delete(key), keys: () => [...kept.keys()] };
  let n = 0;
  const of = (whose: string) => new FleetFiles({ whose, ask, store, newId: () => `${whose}-${n++}`, device });
  const first = of('ram');
  const tray = first.tray('a');
  tray.serve('', offer);
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  first.close();
  await new Promise((go) => setTimeout(go, 30));
  assert.equal(of('sita').tray('a').current().length, 0);
  assert.equal(of('ram').tray('a').current().length, 1);
  assert.equal(own.size, 1);
});

test('a message for a task that is over does not go to the next one: its words and files come back', async () => {
  const { tray: make } = phone();
  const first = make('agent-x', undefined, 'task-1');
  first.add([text('one')]);
  await until('ready', () => states(first) === 'ready');
  first.take('m1', 'Look', [first.current()[0]?.id as string]);
  let slow: Promise<unknown> | undefined;
  const never: Ask = async (path, options) => {
    if (options?.method === undefined && path.startsWith('/v1/files/')) return Response.json({ sent: false });
    if (path.endsWith('/done')) await slow;
    return ask(path, options);
  };
  const second = make('agent-x', undefined, 'task-1', never);
  assert.deepEqual((await second.settle([])).map(({ id, text }) => [id, text]), [['m1', 'Look']]);
  assert.equal(second.taskOf('m1'), 'task-1');
  // It begins another task while the server looks for the file.
  let go: (value?: unknown) => void = () => {};
  slow = new Promise((resolve) => (go = resolve));
  const again = second.again('m1');
  second.serve('agent-x', offer, 'task-2');
  go();
  assert.equal(await again, 'moved');
  const puts = served.puts.length;
  assert.equal(await second.again('m1'), 'moved', 'and nothing is uploaded for it');
  assert.equal(served.puts.length, puts);
  assert.equal(second.current().length, 0);
  second.sent('m1', 'back');
  assert.deepEqual([second.current().length, second.unsettled], [1, []]);
});

test('one that fails after its screen was left is told to the screen that is there now', async () => {
  const { tray: make } = phone();
  const tray = make('');
  tray.add([text('one')]);
  await until('ready', () => states(tray) === 'ready');
  tray.take('m', 'Look', [tray.current()[0]?.id as string]);
  const told: string[][] = [];
  tray.subscribe(() => told.push(tray.unsettled));
  assert.deepEqual(await tray.settle([]), []);
  tray.sent('m', 'failed');
  assert.deepEqual(told.at(-1), ['m']);
  assert.deepEqual((await tray.settle([])).map(({ id }) => id), ['m']);
});

test('a message that waits in fleetd has arrived: its files are not sent yet, and it is not offered again', async () => {
  for (const state of ['waiting', 'going', 'expired', 'unsure']) {
    const asks: Ask = async (path) =>
      path.startsWith('/v1/files/')
        ? Response.json({ id: 'f-1', sent: false })
        : Response.json({ messages: [], queue: [{ id: 'w-1', client: 'client-id-0001', mine: true, text: '', time: '', state }] });
    const files = [{ id: 'f1', server: 'f-1' }] as unknown as Parameters<typeof arrivedAt>[1]['files'];
    const waits = state === 'waiting' || state === 'going';
    assert.equal((await arrivedAt(asks, { chat: 'one', watch: false, when: 1, id: 'client-id-0001', files })) === true, waits, state);
    assert.notEqual(await arrivedAt(asks, { chat: 'one', watch: false, when: 1, id: 'client-id-0002', files }), true, 'another one');
  }
});
