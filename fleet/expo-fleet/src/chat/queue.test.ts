import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ItemMaker } from './items';
import { ChatLine } from './line';
import type { Ask, ChatState, FleetMessage, OpenStream, QueuedMessage } from './types';

/** A session on fleetd's host whose stream says what the test tells it. */
function open(said: FleetMessage[] = [], waits: QueuedMessage[] = []) {
  const asked: { path: string; method: string; body: Record<string, unknown> }[] = [];
  const answers: { status: number; body: unknown }[] = [];
  const streams: ReadableStreamDefaultController<Uint8Array>[] = [];
  const server = { said, waits, status: 200 };
  const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
  const ask: Ask = async (path, { method = 'GET', body } = {}) => {
    asked.push({ path, method, body: (body ?? {}) as Record<string, unknown> });
    if (method !== 'GET') {
      const { status, body: told } = answers.shift() ?? { status: 200, body: { ok: true } };
      if (status === 0) throw new Error('the answer is lost');
      return json(told, status);
    }
    if (server.status !== 200) return json({ error: 'no' }, server.status);
    if (path.includes('/messages')) return json({ messages: server.said, cursor: 'c', status: 'idle', queue: server.waits });
    return json({ id: 'one', title: 'One', status: 'idle', can: ['read', 'send'] });
  };
  const stream: OpenStream = async () => {
    if (server.status !== 200) return new Response('{}', { status: server.status });
    const body = new ReadableStream<Uint8Array>({ start: (c) => void streams.push(c) });
    return new Response(body, { headers: { 'content-type': 'text/event-stream' } });
  };
  const line = new ChatLine({ session: 'one', ids: true, ask, open: stream, onChange: () => {} });
  line.start();
  const until = async (what: string, is: (state: ChatState) => boolean) => {
    for (let n = 0; n < 1000 && !is(line.state); n++) await new Promise((done) => setTimeout(done, 5));
    assert.ok(is(line.state), `${what}: ${JSON.stringify(line.state)}`);
    return line.state;
  };
  const tell = (event: string, body: unknown) =>
    streams.at(-1)?.enqueue(new TextEncoder().encode(`event: ${event}\ndata: ${JSON.stringify(body)}\n\n`));
  const ready = async () => {
    await until('it is open', (s) => s.loaded && streams.length > 0);
  };
  return { line, asked, answers, streams, server, until, tell, ready };
}

const time = '2026-01-01T10:00:00Z';
const ram = { name: 'Ram', email: 'ram@example.com' };
const own = (change: Partial<QueuedMessage> = {}): QueuedMessage =>
  ({ id: 'w-1', text: 'mine', time, mine: true, client: 'client-id-0001', state: 'waiting', why: 'box', place: 1, ...change });
const others: QueuedMessage = { id: 'w-2', text: 'of Ram', time, by: ram, state: 'waiting', why: 'behind', place: 2 };

test('what waits is in the queue, each once, and in the chat once it is in', async () => {
  const c = open();
  await c.ready();
  c.answers.push({ status: 200, body: { ok: true, message: 'w-1', queued: true, why: 'box', place: 1 } });
  await c.line.send('client-id-0001', 'mine');
  assert.equal(c.asked.find(({ method }) => method === 'POST')?.body.queue, true);
  c.tell('queue', { messages: [own(), others] });
  let state = await c.until('both wait', (s) => s.queue?.length === 2);
  assert.deepEqual(state.entries, [], 'one\'s own is not there twice');
  assert.deepEqual(state.queue?.map(({ why, by }) => [why, by?.name]), [['box', undefined], ['behind', 'Ram']]);

  const items = new ItemMaker({ step: (label) => ({ label }), day: () => 'today', author: (by) => by.name });
  assert.deepEqual(items.of(state).map((item) => item.kind === 'mine' && [item.id, item.state, item.author]), [
    ['client-id-0001', 'waiting', undefined],
    ['w-2', 'waiting', 'Ram'],
  ]);

  // A new turn is no sign that it went in.
  c.tell('status', { status: 'working', since: time });
  await c.until('it works', (s) => s.status === 'working');
  assert.equal(c.line.state.queue?.[0]?.state, 'waiting');

  c.tell('queue', { messages: [own({ state: 'going', why: undefined }), others] });
  c.tell('queue', { messages: [{ ...others, place: 1 }] });
  state = await c.until('the first went', (s) => s.queue?.[1]?.place === 1);
  assert.deepEqual(state.queue?.map(({ id, state: at }) => [id, at]), [['w-1', 'sent'], ['w-2', 'waiting']], 'it does not vanish');
  c.tell('message', { id: 'w-1', role: 'user', text: 'mine', time, cursor: 'c1' });
  c.tell('queue', { messages: [] });
  c.tell('message', { id: 'w-2', role: 'user', text: 'of Ram', time, by: ram, cursor: 'c2' });
  state = await c.until('both are in', (s) => s.entries.length === 2);
  assert.equal(state.queue, undefined);
  assert.deepEqual(state.entries.map(({ id, sent, by }) => [id, sent, by?.name]), [['client-id-0001', 'sent', undefined], ['w-2', 'sent', 'Ram']]);
  c.line.stop();
});

test('one\'s own is taken back; one that goes in already is not', async () => {
  const c = open([], [own(), others]);
  await c.ready();
  await c.until('both wait', (s) => s.queue?.length === 2);
  c.answers.push({ status: 409, body: { error: 'on its way' } });
  assert.deepEqual(await c.line.takeBack('w-1'), { ok: false, why: 'closed', text: 'on its way' });
  assert.equal(c.line.state.queue?.length, 2);
  assert.deepEqual(await c.line.takeBack('w-1'), { ok: true });
  assert.deepEqual(c.line.state.queue?.map(({ id }) => id), ['w-2']);
  assert.deepEqual([c.asked.at(-1)?.method, c.asked.at(-1)?.path], ['DELETE', '/v1/chat/sessions/one/messages/w-1']);
  c.line.stop();
});

const LOST = { status: 0, body: {} };
for (const [what, said, sent] of [
  ['the server did it', { status: 200, body: { ok: true } }, { ok: false, why: 'taken-back' }],
  ['nobody knows whether the server did it', LOST, { ok: false, why: 'lost' }],
  ['the server has it still', { status: 409, body: { error: 'on its way' } }, { ok: true }],
] as const)
  test(`one that is asked back between two tries, ${what}`, async () => {
    const c = open();
    await c.ready();
    c.answers.push(LOST);
    const sending = c.line.send('client-id-0001', 'mine', undefined, [{ id: 'f1', name: 'a.txt', type: 'text/plain', size: 1 }] as never);
    c.tell('queue', { messages: [own({ files: ['a.txt'] })] });
    await c.until('it waits', (s) => s.queue?.length === 1);
    c.answers.push(said);
    await c.line.takeBack('w-1');
    assert.deepEqual(await sending, sent);
    const posts = c.asked.filter(({ method }) => method === 'POST').length;
    assert.equal(posts, sent.ok ? 2 : 1, 'a further try only of what the server has');
    // A press is another matter.
    assert.equal((await c.line.send('client-id-0001', 'mine')).ok, true);
    assert.equal(c.asked.filter(({ method }) => method === 'POST').length, posts + 1);
    c.line.stop();
  });

test('one that was taken back on another phone is not tried again, and stands nowhere as failed', async () => {
  const c = open();
  await c.ready();
  c.answers.push(LOST, { status: 409, body: { error: 'it was taken back', code: 'taken_back' } });
  const file = { id: 'f1', name: 'a.txt', type: 'text/plain', size: 1 };
  assert.deepEqual(await c.line.send('client-id-0001', 'mine', undefined, [file] as never), { ok: false, why: 'taken-back', text: 'it was taken back' });
  assert.equal(c.asked.filter(({ method }) => method === 'POST').length, 2);
  assert.deepEqual(c.line.state.entries, []);
  c.line.stop();
});

test('words alone that are asked back while their answer is in doubt do not count as arrived', async () => {
  const c = open();
  await c.ready();
  c.answers.push(LOST);
  const sending = c.line.send('client-id-0001', 'mine');
  c.tell('queue', { messages: [own()] });
  await c.until('it waits', (s) => s.queue?.length === 1);
  await c.line.takeBack('w-1');
  assert.deepEqual(await sending, { ok: false, why: 'taken-back' });
  c.line.stop();
});

test('one that stands in the input box is taken out, and is never shown as sent', async () => {
  const stands = own({ state: 'going', why: 'stands', out: true });
  const c = open([], [stands, others]);
  await c.ready();
  await c.until('both wait', (s) => s.queue?.length === 2);
  c.answers.push({ status: 409, body: { error: 'somebody is at its terminal' } });
  assert.deepEqual(await c.line.takeOut('w-1'), { ok: false, why: 'closed', text: 'somebody is at its terminal' });
  assert.equal(c.line.state.queue?.length, 2);
  assert.deepEqual(await c.line.takeOut('w-1'), { ok: true });
  assert.deepEqual([c.asked.at(-1)?.method, c.asked.at(-1)?.path], ['POST', '/v1/chat/sessions/one/messages/w-1/out']);
  assert.deepEqual(c.line.state.queue?.map(({ id }) => id), ['w-2']);
  // Taken out by another, or on another phone.
  c.tell('queue', { messages: [stands, others] });
  await c.until('it is there', (s) => s.queue?.length === 2);
  c.tell('queue', { messages: [others] });
  const state = await c.until('it is out', (s) => s.queue?.length === 1);
  assert.equal(state.queue?.[0]?.id, 'w-2');
  assert.deepEqual(state.entries, []);
  c.line.stop();
});

test('one that did not go says so, and sent again it is an entry until the server has it', async () => {
  const c = open([], [own({ state: 'expired', why: undefined, place: undefined })]);
  await c.ready();
  await c.until('it did not go', (s) => s.queue?.[0]?.state === 'expired');
  c.line.unsent('client-id-0001', 'mine', []);
  assert.deepEqual(c.line.state.entries, [], 'not a second one that failed');
  const sending = c.line.send('client-id-0001', 'mine');
  c.tell('queue', { messages: [own({ state: 'expired', why: undefined, place: undefined })] });
  await sending;
  assert.deepEqual(c.line.state.entries.map(({ id }) => id), ['client-id-0001']);
  c.tell('queue', { messages: [own()] });
  const state = await c.until('it waits', (s) => s.queue?.[0]?.state === 'waiting');
  assert.deepEqual(state.entries, []);
  c.line.stop();
});

test('after a cut nothing waits that does not wait any more', async () => {
  const c = open([], [own()]);
  await c.ready();
  await c.until('it waits', (s) => s.queue?.length === 1);
  c.server.waits = [];
  c.streams[0]?.close();
  await c.until('the line is back', () => c.streams.length === 2);
  c.tell('status', { status: 'idle' });
  await c.until('nothing waits', (s) => s.queue === undefined);
  c.line.stop();
});

test('who may not see the chat any more sees nothing of others in it', async () => {
  const c = open([], [own(), others]);
  await c.ready();
  await c.until('both wait', (s) => s.queue?.length === 2);
  c.server.status = 403;
  c.streams[0]?.close();
  const state = await c.until('it is closed', (s) => s.connection === 'denied');
  assert.deepEqual(state.queue?.map(({ id }) => id), ['w-1']);
  c.line.stop();
});

test('a question that another person answered says who, also when the name comes later', async () => {
  const c = open();
  await c.ready();
  const question = (id: string) => ({ id, questions: [{ header: 'H', text: 'Which?', multi: false, options: [] }] });
  c.tell('question', question('t1'));
  await c.until('it asks', (s) => s.question?.id === 't1');
  c.tell('question', { id: 't1', answered: true });
  let state = await c.until('it is over', (s) => !s.question);
  assert.deepEqual(state.answered, { question: 't1' });
  c.tell('question', { id: 't1', answered: true, by: ram, answer: 'A' });
  state = await c.until('the name', (s) => !!s.answered?.by);
  assert.deepEqual(state.answered, { question: 't1', by: ram, answer: 'A' });
  c.tell('question', question('t2'));
  state = await c.until('the next', (s) => s.question?.id === 't2');
  assert.equal(state.answered, undefined);
  // The name of the one before, late: it takes nothing from the one that is open.
  c.tell('question', { id: 't1', answered: true, by: ram });
  c.tell('status', { status: 'asking' });
  state = await c.until('it still asks', (s) => s.status === 'asking');
  assert.equal(state.question?.id, 't2');
  c.line.stop();
});

test('one\'s own words that the fleet has not told yet stand below all that waits', async () => {
  const c = open([{ id: 'm-1', role: 'user', text: 'before', time, cursor: 'c0' }], [others]);
  await c.ready();
  await c.until('one waits', (s) => s.queue?.length === 1);
  const items = new ItemMaker({ step: (label) => ({ label }), day: () => 'today' });
  const rows = () => items.of(c.line.state).flatMap((item) => (item.kind === 'mine' ? [`${item.id} ${item.state}`] : []));

  c.answers.push({ status: 200, body: { ok: true, message: 'w-1', queued: true, why: 'behind', place: 2 } });
  const sending = c.line.send('client-id-0001', 'mine');
  assert.deepEqual(rows(), ['m-1 sent', 'w-2 waiting', 'client-id-0001 sending']);
  await sending;
  assert.deepEqual(rows(), ['m-1 sent', 'w-2 waiting', 'client-id-0001 waiting'], 'the fleet has it, and has not told the queue');
  c.tell('queue', { messages: [others, own({ why: 'behind', place: 2 })] });
  await c.until('both wait', (s) => s.queue?.length === 2);
  assert.deepEqual(rows(), ['m-1 sent', 'w-2 waiting', 'client-id-0001 waiting']);

  c.line.unsent('client-id-0002', 'not sent', []);
  assert.deepEqual(rows().at(-1), 'client-id-0002 failed');
  c.line.stop();
});
