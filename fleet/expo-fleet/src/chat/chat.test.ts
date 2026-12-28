import assert from 'node:assert/strict';
import { after, before, test } from 'node:test';
// The made-up fleet server of the chat module.
import { BURST } from '../../../expo-chat/demo/script.mjs';
import { createFleet } from '../../../expo-chat/demo/server.mjs';
import { ItemMaker, readable } from './items';
import { ChatLine } from './line';
import { giveSubject, ownChat, removeChat, startChat } from './start';
import type { Ask, ChatState, Entry } from './types';
import { EventReader } from './sse';

let fleet: ReturnType<typeof createFleet>;
let base = '';
before(async () => {
  fleet = createFleet({ pace: 0.02 });
  base = await fleet.listen();
});
after(() => fleet.close());

const askAt = (at: string): Ask => (path, { method = 'GET', body, signal } = {}) =>
  fetch(at + path, { method, signal, ...(body ? { body: JSON.stringify(body) } : {}) });

const ask: Ask = (path, options) => askAt(base)(path, options);

function open(session: string, ids = true, said?: Entry[], at = base, watch = false) {
  let state: ChatState | undefined;
  const texts = new Map<string, string>();
  const looks = new Set<() => void>();
  const line = new ChatLine({
    session,
    watch,
    ids,
    said,
    ask: at === base ? ask : askAt(at),
    open: (path, options) => fetch(at + path, options),
    onChange: (next) => {
      state = next;
      for (const look of looks) look();
    },
    onText: (id, text, anew) => texts.set(id, (anew ? '' : (texts.get(id) ?? '')) + text),
  });
  line.start();
  const until = (what: string, is: (state: ChatState) => boolean) =>
    new Promise<ChatState>((done, fail) => {
      const timer = setTimeout(() => fail(new Error(`never: ${what}\n${JSON.stringify(state, null, 1)}`)), 15_000);
      const look = () => {
        if (!state || !is(state)) return;
        clearTimeout(timer);
        looks.delete(look);
        done(state);
      };
      looks.add(look);
      look();
    });
  return { line, texts, until };
}

const words = (entries: Entry[]) => entries.map(({ role, text }) => `${role}: ${text.slice(0, 24)}`);
const settled = (n: number) => (s: ChatState) =>
  s.status === 'idle' && s.entries.filter((e) => e.role === 'assistant' && e.done).length >= n;

test('events are read from bytes that are cut anywhere', () => {
  const bytes = new TextEncoder().encode(': hi\r\nevent: delta\r\ndata: {"text":"ü🌙"}\r\nid: 7\r\n\r\ndata: a\ndata: b\n\n');
  for (const size of [1, 2, 3, 100]) {
    const reader = new EventReader();
    const out: unknown[] = [];
    for (let i = 0; i < bytes.length; i += size) out.push(...reader.read(bytes.slice(i, i + size)));
    assert.deepEqual(out, [
      { event: 'delta', data: '{"text":"ü🌙"}', id: '7' },
      { event: 'message', data: 'a\nb' },
    ]);
  }
});

test('one sends, tools run, text streams, and nothing is there twice', async () => {
  const { line, texts, until } = open('agent-helper-01');
  await until('what was before', (s) => s.loaded);
  assert.deepEqual(await line.send('client-id-0001', 'Is it ready?'), { ok: true });
  const state = await until('the answer', settled(2));
  assert.deepEqual(state.entries.map(({ role }) => role), ['user', 'assistant', 'user', 'tool', 'tool', 'tool', 'assistant']);
  assert.equal(state.entries[2]?.id, 'client-id-0001');
  assert.equal(state.entries[2]?.sent, 'sent');
  const answer = state.entries[6] as Entry;
  assert.equal(texts.get(answer.id), answer.text, 'the streamed text is the whole text');
  line.stop();
});

test('an answer that comes in one piece after a silence is one answer', async () => {
  const own = createFleet({ pace: 0.02 });
  const { line, texts, until } = open('agent-helper-01', true, undefined, await own.listen());
  await until('what was before', (s) => s.loaded);
  await line.send('client-id-0001', 'burst');
  const silent = await until('it thinks', (s) => s.thinking === true);
  assert.equal(silent.entries.at(-1)?.role, 'tool');
  const first = await until('the first words', (s) => s.entries.at(-1)?.role === 'assistant' && s.entries.length > 3);
  assert.equal(first.thinking, undefined);
  const state = await until('the whole message', (s) => s.status === 'idle' && s.entries.at(-1)?.text === BURST);
  const answer = state.entries.at(-1) as Entry;
  assert.equal(answer.done, true);
  assert.equal(texts.get(answer.id), BURST.slice(0, 1521));
  assert.equal(state.entries.filter(({ text }) => text.startsWith(BURST.slice(0, 40))).length, 1);
  line.stop();
  await own.close();
});

test('a lost answer to a message does not send it twice', async () => {
  const session = fleet.sessions.get('agent-helper-01');
  session.loses = true;
  const count = session.messages.filter((m: Entry) => m.role === 'user').length;
  const { line, until } = open('agent-helper-01');
  await until('open', (s) => s.loaded);
  assert.deepEqual(await line.send('client-id-0002', 'Once, please'), { ok: true });
  await until('the answer', settled(3));
  assert.equal(session.messages.filter((m: Entry) => m.role === 'user').length, count + 1);
  assert.equal(line.state.entries.filter(({ text }) => text === 'Once, please').length, 1);
  line.stop();
});

test('a cut line goes on where it was', async () => {
  // Slow enough that the line is back before the answer is whole.
  const slow = createFleet({ pace: 0.5 });
  const at = await slow.listen();
  const { line, texts, until } = open('agent-helper-01', true, undefined, at);
  const before = (await until('open', (s) => s.loaded)).entries.length;
  await line.send('client-id-0003', 'Now with a cut');
  const state = await until('the answer', (s) => s.entries.length >= before + 2 && s.status === 'idle' && s.entries.every((e) => e.done));
  assert.deepEqual(words(state.entries.slice(before)), ['user: Now with a cut', 'assistant: The import stops because']);
  const last = state.entries.at(-1) as Entry;
  assert.equal(texts.get(last.id), last.text, 'no word is missing, and none is there twice');
  line.stop();
  slow.close();
});

test('a message sent into a turn waits, and is with the agent once that is over', async () => {
  const { line, until } = open('agent-helper-01');
  await until('open', (s) => s.loaded);
  void line.send('client-id-0020', 'First this');
  await until('its turn', (s) => s.status === 'working');
  void line.send('client-id-0021', 'And then that');
  await until('it waits', (s) => s.entries.some(({ id, sent }) => id === 'client-id-0021' && sent === 'waiting'));
  await until('it is there', (s) => s.entries.some(({ id, sent }) => id === 'client-id-0021' && sent === 'sent'));
  const state = await until('the end', (s) => s.status === 'idle');
  assert.equal(new Set(state.entries.map(({ id }) => id)).size, state.entries.length);
  line.stop();
});

test('one turn right after another takes the message that waited', async () => {
  const { line, until } = open('agent-helper-01');
  const { since = 0 } = await until('open', (s) => s.loaded);
  const told = line as unknown as { status(next: object): void; add(entry: object): void };
  const at = Math.max(since, Date.now());
  told.status({ status: 'working', since: new Date(at + 1000).toISOString() });
  told.add({ id: 'w', role: 'user', text: 'x', at, done: true, sent: 'waiting' });
  const sent = async () => (await until('it', () => true)).entries.find(({ id }) => id === 'w')?.sent;
  told.status({ status: 'working', since: new Date(at + 1000).toISOString() });
  assert.equal(await sent(), 'waiting', 'the same turn told again');
  told.status({ status: 'working', since: new Date(at + 2000).toISOString() });
  assert.equal(await sent(), 'sent');
  line.stop();
});

test('a question comes, is answered once, and is closed after that', async () => {
  const { line, until } = open('lead-weather');
  await until('open', (s) => s.loaded);
  void line.send('client-id-0004', 'Which format do we take?');
  const { question } = await until('the question', (s) => s.question !== undefined);
  assert.equal(question?.questions[0]?.options.length, 2);
  const id = question?.id ?? '';
  assert.deepEqual(await line.answer(id, [{ choices: ['Day first'] }]), { ok: true });
  assert.equal((await line.answer(id, [{ choices: ['Month first'] }]) as { why: string }).why, 'closed');
  const state = await until('what follows', settled(2));
  assert.equal(state.question, undefined);
  assert.match(state.entries.at(-1)?.text ?? '', /Day first/);
  line.stop();
});

test('an older server without a stream is read by the long poll', async () => {
  const { line, until } = open('chat-old-server');
  await until('open', (s) => s.loaded);
  await line.send('client-id-0005', 'Is it ready?');
  const state = await until('the answer', (s) => s.entries.filter((e) => e.role === 'assistant').length === 2);
  assert.equal(state.entries.filter(({ text }) => text === 'Is it ready?').length, 1);
  line.stop();
});

/** What is sent to a session on the host, and what becomes of each answer: `lose` it, or `never` let it go. */
const hostChat = async (t: { after: (end: () => void) => void }, more: object = {}, session = 'host') => {
  const own = createFleet({ pace: 0.02, sessions: [{ id: session, kind: 'lead', ...more }] as never });
  const at = await own.listen();
  t.after(() => own.close());
  const posts: { id?: string; text: string }[] = [];
  const net: { next: ('lose' | 'never')[]; always?: 'lose' } = { next: [] };
  const enter = async () => {
    let state: ChatState | undefined;
    const line = new ChatLine({
      ...{ session, ids: true, open: (path: string, init: object) => fetch(at + path, init), onText: () => {}, onChange: (now: ChatState) => (state = now) },
      ask: async (path, init) => {
        if (init?.method !== 'POST') return askAt(at)(path, init);
        posts.push(init.body as { id?: string; text: string });
        const how = net.next.shift() ?? net.always;
        if (how === 'never') throw new TypeError('Network request failed');
        const response = await askAt(at)(path, init);
        if (how === 'lose') throw new TypeError('Network request failed');
        return response;
      },
    });
    line.start();
    t.after(() => line.stop());
    for (let n = 0; n < 200 && !state?.loaded; n++) await new Promise((done) => setTimeout(done, 20));
    assert.ok(state?.loaded);
    return line;
  };
  const there = async (text: string) => {
    const read = (await (await askAt(at)(`/v1/chat/sessions/${session}/messages`)).json()) as { messages: { role: string; text: string }[] };
    return read.messages.filter((one) => one.role === 'user' && one.text === text).length;
  };
  return { posts, net, enter, there };
};

test('a session on the host: the answer is lost, and pressed again later it is there once', async (t) => {
  const { posts, net, enter, there } = await hostChat(t);
  net.always = 'lose';
  const one = await enter();
  void one.send('client-id-0101', 'Deploy it');
  for (let n = 0; n < 200 && !(await there('Deploy it')); n++) await new Promise((done) => setTimeout(done, 20));
  one.stop();
  net.always = undefined;
  // The phone is 20 s ahead, so its app did not find it in the list and shows it as failed.
  const two = await enter();
  two.unsent('client-id-0101', 'Deploy it', []);
  assert.deepEqual(failedOf(two.state), ['client-id-0101']);
  assert.deepEqual(await two.send('client-id-0101', 'Deploy it'), { ok: true });
  assert.deepEqual(failedOf(two.state), []);
  assert.deepEqual(posts.map(({ id }) => id), ['client-id-0101', 'client-id-0101'], 'once for each press');
  assert.equal(await there('Deploy it'), 1);
});

test('an older fleet that refuses the id gets the words once more without it', async (t) => {
  const { posts, enter, there } = await hostChat(t, { old: true });
  const line = await enter();
  assert.deepEqual(await line.send('client-id-0102', 'Deploy it'), { ok: true });
  assert.deepEqual(posts, [{ text: 'Deploy it', id: 'client-id-0102', queue: true }, { text: 'Deploy it' }]);
  assert.equal(await there('Deploy it'), 1);
});

test('without the id it goes once, also when that answer is lost', async (t) => {
  const { posts, net, enter, there } = await hostChat(t, { old: true });
  const line = await enter();
  net.next = [undefined as never, 'lose'];
  await line.send('client-id-0103', 'Deploy it');
  assert.deepEqual(posts.map(({ id }) => id), ['client-id-0103', undefined]);
  assert.equal(await there('Deploy it'), 1);
});

test('after an answer that was lost it never goes without the id', async (t) => {
  const { posts, net, enter } = await hostChat(t, { old: true });
  const line = await enter();
  net.next = ['never'];
  assert.equal((await line.send('client-id-0104', 'Deploy it')).ok, false);
  assert.deepEqual(posts.map(({ id }) => id), ['client-id-0104']);
  assert.deepEqual(failedOf(line.state), ['client-id-0104']);
});

test('words alone to a session on the host go once by themselves', async (t) => {
  const { posts, net, enter, there } = await hostChat(t);
  const line = await enter();
  net.always = 'lose';
  assert.deepEqual(await line.send('client-id-0106', 'Deploy it'), { ok: true }, 'the stream shows it');
  assert.equal(posts.length, 1);
  assert.equal(await there('Deploy it'), 1);
});

test('files to a session on the host, and words to an agent, go up to three times', async (t) => {
  const file = { id: 'f1', name: 'a.txt', type: 'text/plain', size: 1 } as never;
  for (const [session, more, files] of [
    ['host', {}, [file]],
    ['agent-helper-09', { kind: 'agent', profile: 'helper' }, undefined],
  ] as const) {
    const { posts, net, enter } = await hostChat(t, more, session);
    const line = await enter();
    net.always = 'lose';
    net.next = ['never', 'never', 'never'];
    assert.equal((await line.send('client-id-0107', 'Deploy it', undefined, files as never)).ok, false);
    assert.deepEqual(posts.map(({ id }) => id), Array(3).fill('client-id-0107'), session);
  }
});

test('another refusal does not send it without the id', async (t) => {
  const { posts, enter } = await hostChat(t, { refuse: { status: 400, error: 'id: want 8 to 64 of a-z, 0-9 and -' } });
  const line = await enter();
  assert.equal((await line.send('client-id-0105', 'Deploy it')).ok, false);
  assert.equal(posts.length, 1);
});

test('refusals say why, and keep what was written', async () => {
  const ended = open('chat-ended');
  await ended.until('open', (s) => s.loaded && s.status === 'ended');
  assert.deepEqual(await ended.line.send('client-id-0006', 'Hello?'), { ok: false, why: 'closed', text: 'the session has ended' });
  assert.equal(ended.line.state.entries.at(-1)?.sent, 'failed');
  ended.line.stop();
  const limit = open('chat-limit');
  const refused = await limit.line.send('client-id-0007', 'One more');
  assert.equal(!refused.ok && refused.why, 'limit');
  limit.line.stop();
  const gone = open('chat-nobody-knows');
  await gone.until('gone', (s) => s.connection === 'gone');
});

test('one that failed is not taken for an earlier one with the same words', async (t) => {
  const own = createFleet({ pace: 0.02, sessions: [{ id: 'same', kind: 'lead', messages: [{ role: 'user', text: 'Go on' }, { role: 'assistant', text: 'Done.' }] }] as never });
  const failed: Entry = { id: 'client-id-0040', role: 'user', text: 'Go on', at: Date.now(), done: true, sent: 'failed' };
  const { line, until } = open('same', true, [failed], await own.listen());
  t.after(() => (line.stop(), own.close()));
  const mine = (s: ChatState) => s.entries.filter(({ role }) => role === 'user').map(({ id, sent }) => [id === failed.id, sent]);
  const state = await until('open', (s) => s.loaded && s.connection === 'live');
  assert.deepEqual(mine(state), [[false, 'sent'], [true, 'failed']]);
  // What comes now can be it: its answer was lost, and it did arrive.
  own.say('same', { role: 'user', text: 'Go on' });
  const now = await until('it is there', (s) => s.entries.every(({ sent }) => sent !== 'failed'));
  assert.deepEqual(mine(now), [[false, 'sent'], [true, 'sent']]);
});

for (const late of [false, true])
  test(`one that arrived while the app was dead is there once, told ${late ? 'after' : 'before'} the list is read`, async (t) => {
    const own = createFleet({ pace: 0.02, sessions: [{ id: 'dead', kind: 'lead' }] as never });
    const at = Date.now() - 3_600_000;
    const say = (text: string, when: number) => own.say('dead', { role: 'user', text, time: new Date(when).toISOString() });
    say('Deploy it', at - 60_000);
    say('Deploy it', at + 1_000);
    say('Go on', at - 60_000);
    const { line, until } = open('dead', true, undefined, await own.listen());
    t.after(() => (line.stop(), own.close()));
    const tell = () => {
      line.unsent('client-id-0041', 'Deploy it', [], at);
      line.unsent('client-id-0042', 'Go on', [], at);
      // The same words once more, and that one did not arrive.
      line.unsent('client-id-0043', 'Deploy it', [], at + 500);
      line.unsent('client-id-0041', 'Deploy it', [], at);
    };
    if (!late) tell();
    await until('open', (s) => s.loaded && s.connection === 'live');
    if (late) tell();
    const state = await until('told', (s) => s.entries.some(({ id }) => id === 'client-id-0043'));
    assert.deepEqual(state.entries.map(({ text, sent }) => [text, sent]), [['Deploy it', 'sent'], ['Deploy it', 'sent'], ['Go on', 'sent'], ['Go on', 'failed'], ['Deploy it', 'failed']]);
  });

// Of agent-12's review: the app dies while it sends.
test('one that was sent and arrived does not stand there as failed too', async (t) => {
  const own = createFleet({ pace: 0.02, sessions: [{ id: 'dead', kind: 'agent', messages: [{ role: 'user', text: 'Hi' }, { role: 'assistant', text: 'Done.' }] }] as never });
  const at = await own.listen();
  const first = open('dead', true, undefined, at);
  await first.until('open', (s) => s.loaded && s.connection === 'live');
  assert.ok((await first.line.send('client-id-0041', 'Deploy it')).ok);
  first.line.stop();
  const next = open('dead', true, undefined, at);
  t.after(() => (next.line.stop(), own.close()));
  next.line.unsent('client-id-0041', 'Deploy it', []);
  const state = await next.until('open again', (s) => s.loaded && s.connection === 'live');
  assert.deepEqual(state.entries.filter(({ role }) => role === 'user').map(({ text, sent }) => [text, sent]), [['Hi', 'sent'], ['Deploy it', 'sent']]);
});

const failedOf = (state: ChatState) => state.entries.filter(({ sent }) => sent === 'failed').map(({ id }) => id);
const quietChat = async (t: { after: (end: () => void) => void }) => {
  const own = createFleet({ pace: 0.02, sessions: [{ id: 'dead', kind: 'lead' }] as never });
  const at = await own.listen();
  t.after(() => own.close());
  const say = (text: string, when: number, files?: string[]) =>
    own.say('dead', {
      ...{ role: 'user', text, time: new Date(when).toISOString() },
      ...(files ? { files: files.map(file) } : {}),
    });
  const enter = async () => {
    const chat = open('dead', true, undefined, at);
    t.after(() => chat.line.stop());
    await chat.until('open', (s) => s.loaded && s.connection === 'live');
    return chat;
  };
  return { say, enter };
};
const file = (id: string) => ({ id, name: `${id}.jpg`, type: 'image/jpeg', size: 1 });

test('one that the caller did not find in the list is not taken for one that just came', async (t) => {
  const { say, enter } = await quietChat(t);
  say('Yes', Date.now());
  const { line, until } = await enter();
  line.unsent('client-id-0061', 'Yes', []);
  line.unsent('client-id-0062', 'Yes', []);
  assert.deepEqual(failedOf(line.state), ['client-id-0061', 'client-id-0062']);
  // What comes from now on is the oldest of them, and only that.
  say('Yes', Date.now());
  await until('one is there', (s) => failedOf(s).length < 2);
  assert.deepEqual(failedOf(line.state), ['client-id-0062']);
});

test('of three with the same words two arrived: the oldest two are there, the third failed', async (t) => {
  const { say, enter } = await quietChat(t);
  const at = Date.now() - 3_600_000;
  for (const n of [1, 2]) say('Yes', at + n * 1_000);
  const { line } = await enter();
  for (const n of [1, 2, 3]) line.unsent(`client-id-007${n}`, 'Yes', [], at + n * 100);
  assert.deepEqual(failedOf(line.state), ['client-id-0073']);
});

test('one written after the other one arrived is not that one', async (t) => {
  const { say, enter } = await quietChat(t);
  const at = Date.now() - 3_600_000;
  say('Yes', at);
  const { line } = await enter();
  line.unsent('client-id-0081', 'Yes', [], at + 60_000);
  assert.deepEqual(failedOf(line.state), ['client-id-0081']);
});

for (const late of [false, true])
  test(`with files the same words are not enough, ${late ? 'as it comes' : 'in the list'}`, async (t) => {
    const { say, enter } = await quietChat(t);
    const at = Date.now() - 3_600_000;
    const come = () => {
      say('Look', at + 1_000);
      say('Look', at + 2_000, ['f2']);
      say('Here', at + 3_000, ['f9']);
    };
    if (!late) come();
    const { line, until } = await enter();
    line.unsent('client-id-0091', 'Look', [file('f1')], at);
    line.unsent('client-id-0092', 'Look', [file('f2')], at);
    line.unsent('client-id-0093', 'Look', [file('f3')], at);
    line.unsent('client-id-0094', 'Here', [], at);
    if (late) come();
    const state = await until('all', (s) => s.entries.filter(({ sent }) => sent === 'sent').length === 3);
    assert.deepEqual(failedOf(state), ['client-id-0091', 'client-id-0093', 'client-id-0094']);
  });

test('a chat that has ended is removed, one that goes on is not', async () => {
  const made = await startChat(ask, { profile: 'helper', id: 'client-id-0030', text: 'Begin' });
  assert.ok(made.ok);
  const { id } = made.session;
  const early = await removeChat(ask, id);
  assert.equal(!early.ok && early.why, 'closed');
  await ask(`/v1/chat/sessions/${id}`, { method: 'DELETE' });
  const ended = (await (await ask(`/v1/chat/sessions/${id}`)).json()) as { status: string; can: string[] };
  assert.deepEqual([ended.status, ended.can], ['ended', ['remove']]);
  assert.deepEqual(await removeChat(ask, id), { ok: true });
  assert.equal((await ask(`/v1/chat/sessions/${id}`)).status, 404);
  assert.deepEqual(await removeChat(ask, id), { ok: true }, 'a second time is no error');
});

test('one chat on a subject: a start finds it, and the first message is there once', async () => {
  const about = { profile: 'helper', subject: 'plan:9' };
  assert.equal(await ownChat(ask, about), undefined);
  const first = await startChat(ask, { ...about, id: 'client-id-0010', text: 'Begin' });
  assert.ok(first.ok);
  const said: Entry = { id: 'client-id-0010', role: 'user', text: 'Begin', at: 1, done: true, sent: 'sending' };
  const { line, until } = open(first.session.id, true, [said]);
  const state = await until('the answer', settled(1));
  assert.deepEqual(state.entries.filter(({ role }) => role === 'user').map(({ id, sent }) => [id, sent]), [['client-id-0010', 'sent']]);
  line.stop();

  const again = await startChat(ask, { ...about, id: 'client-id-0011', text: 'Go on' });
  assert.ok(again.ok && again.session.existing);
  assert.equal(again.session.id, first.session.id);
  assert.equal((await ownChat(ask, about))?.id, first.session.id);
  const more = open(first.session.id, true, [{ ...said, id: 'client-id-0011', text: 'Go on' }]);
  const all = await more.until('the second answer', settled(2));
  assert.deepEqual(all.entries.filter(({ role }) => role !== 'tool').map(({ role }) => role), ['user', 'assistant', 'user', 'assistant']);
  more.line.stop();

  const free = await startChat(ask, { profile: 'helper', id: 'client-id-0012', text: 'Something new' });
  assert.ok(free.ok);
  // Somebody else's, which an admin is shown, is not one's own.
  const others = fleet.sessions.get(free.session.id);
  others.owner = 'bob@example.com';
  assert.equal(await ownChat(ask, { ...about, subject: 'none' }), undefined);
  others.owner = 'ada@example.com';
  assert.equal((await giveSubject(ask, free.session.id, 'plan:9')).ok, false);
  assert.equal((await ownChat(ask, { ...about, subject: 'none' }))?.id, free.session.id);
  assert.ok((await giveSubject(ask, free.session.id, 'plan:10')).ok);
});

test('who may switch the model does, and the stream says so', async () => {
  const { line, until } = open('lead-weather');
  const { session } = await until('its settings', (s) => s.session?.settings?.may !== undefined);
  const other = session?.settings?.may?.models.find(({ id }) => id !== session.settings?.model?.id);
  assert.ok(other);
  assert.deepEqual(await line.choose({ model: other.id, effort: 'low' }), { ok: true });
  const state = await until('the change', (s) => s.session?.settings?.model?.id === other.id);
  assert.equal(state.session?.settings?.effort, 'low');
  line.stop();
});

test('entries become items: work folds, cards are read, broken ones stay text', () => {
  const at = Date.UTC(2030, 0, 1);
  const entry = (id: string, role: Entry['role'], text: string, more: Partial<Entry> = {}): Entry => ({ id, role, text, at, done: true, ...more });
  const card = '```x-change\n{"title":"T"}\n```';
  const maker = new ItemMaker({
    step: (tool) => ({ label: tool }),
    day: () => 'Today',
    card: {
      lang: 'x-change',
      read: (json, id) => {
        try {
          return { kind: 'card', id, tone: 'change', title: JSON.parse(json).title, parts: [], actions: [] };
        } catch {
          return undefined;
        }
      },
    },
  });
  const state: ChatState = {
    connection: 'live', loaded: true, status: 'working',
    entries: [
      entry('1', 'user', 'Change it'),
      entry('2', 'tool', '{}', { tool: 'Read' }),
      entry('3', 'tool', '{}', { tool: 'Edit', at: at + 8000 }),
      entry('4', 'assistant', `Like this:\n\n${card}\n\nShall I?`, { at: at + 12000 }),
      entry('5', 'assistant', '```x-change\n{broken\n```'),
      entry('6', 'tool', '{}', { tool: 'Bash', done: false }),
    ],
  };
  const items = maker.of(state);
  assert.deepEqual(items.map(({ kind }) => kind), ['day', 'mine', 'work', 'answer', 'card', 'answer', 'answer', 'work']);
  assert.deepEqual(items[2], { kind: 'work', id: 'work-2', since: at, seconds: 12, steps: [{ id: '2', label: 'Read', state: 'done' }, { id: '3', label: 'Edit', state: 'done' }] });
  assert.equal(items[3]?.id, '4');
  assert.match((items[6] as { text: string }).text, /broken/);
  assert.equal((items[7] as { seconds?: number }).seconds, undefined);
  const half = maker.of({ ...state, entries: [entry('9', 'assistant', 'It ', { done: false })] }).at(-1);
  assert.equal((half as { text: string }).text, '', 'streamed text is given to the chat once, by onText');
  assert.ok(maker.of(state).length > 0);
  assert.ok(maker.of({ ...state }).every((item, n) => item === items[n]), 'nothing changed, so nothing is new');
  assert.equal(readable('Like this:\n\n```x-ch', 'x-change'), 'Like this:\n\n');
  assert.equal(readable('Like this:\n\n```x-change\n{"a', 'x-change'), 'Like this:\n');
  assert.equal(readable('A `code` word', 'x-change'), 'A `code` word');
});

const slotFleet = async (slot: object) => {
  const own = createFleet({ pace: 0.02, watched: [{ agent: 'agent-02:2', title: 'The report', ...slot }] });
  return { own, at: await own.listen() };
};
const told = [{ role: 'user', text: 'Build the report.', by: { name: 'Ravi', email: 'ravi@example.com' } }];

test('one watches an agent, and the list begins anew with its next task', async () => {
  const { own, at } = await slotFleet({
    messages: told,
    play: { tools: [{ tool: 'Read', input: {} }], text: 'I read it.' },
    next: { after: 15_000, title: 'The mail', messages: [{ role: 'user', text: 'Now the mail.' }] },
  });
  const { line, until } = open('agent-02:2', true, undefined, at, true);
  try {
    const first = await until('the first task', (s) => s.entries.some(({ text }) => text === 'I read it.'));
    assert.equal(first.watched?.title, 'The report');
    assert.deepEqual(first.watched?.can, ['read']);
    assert.deepEqual(first.entries[0]?.by, told[0]?.by);
    const next = await until('the next task', (s) => s.watched?.title === 'The mail' && s.entries.length > 0);
    assert.deepEqual(words(next.entries), ['user: Now the mail.']);
    const about = await until('its session', (s) => s.watched?.session === 'agent-02:2-2');
    assert.equal(about.watched?.agent, 'agent-02:2');
  } finally {
    line.stop();
    own.close();
  }
});

test('what one tells an agent goes to the task one saw, or nowhere', async () => {
  const { own, at } = await slotFleet({ can: ['read', 'write'], messages: told });
  const { line, until } = open('agent-02:2', true, undefined, at, true);
  try {
    await until('it is there', (s) => s.loaded && s.watched?.session !== undefined);
    assert.deepEqual(await line.send('request-0001', 'Use tabs.'), { ok: true });
    const said = await until('my words with my name', (s) => s.entries.some(({ by }) => by?.name === 'Ada'));
    assert.equal(said.entries.filter(({ text }) => text === 'Use tabs.').length, 1);

    // It begins something else, and the word of it is still on its way.
    const slot = own.slots.get('agent-02:2') as { id: string; title: string };
    slot.id = 'another';
    slot.title = 'The mail';
    const outcome = await line.send('request-0002', 'And bold.');
    assert.equal(outcome.ok, false);
    assert.equal(!outcome.ok && outcome.why, 'closed');
    await until('the new title', (s) => s.watched?.title === 'The mail' && s.watched.session === 'another');
  } finally {
    line.stop();
    own.close();
  }
});

test('an agent that only may be watched takes no word; one that is idle says so', async () => {
  const { own, at } = await slotFleet({ why: 'idle' });
  const { line, until } = open('agent-02:2', true, undefined, at, true);
  try {
    const state = await until('it is there', (s) => s.loaded && s.watched !== undefined);
    assert.equal(state.watched?.why, 'idle');
    assert.equal(state.watched?.session, undefined);
    const outcome = await line.send('request-0003', 'Hello');
    assert.equal(!outcome.ok && outcome.why, 'denied');
  } finally {
    line.stop();
    own.close();
  }
});

test('a name stands above what another person wrote', () => {
  const maker = new ItemMaker({
    step: (label) => ({ label }),
    day: () => '',
    author: ({ name, email }) => (email === 'ada@example.com' ? undefined : name),
  });
  const entry = (id: string, by?: Entry['by']): Entry => ({ id, role: 'user', text: 'x', at: 1, done: true, by });
  const state: ChatState = {
    connection: 'live', loaded: true, status: 'idle',
    entries: [entry('1', { name: 'Ada', email: 'ada@example.com' }), entry('2', { name: 'Ravi', email: 'ravi@example.com' }), entry('3')],
  };
  const authors = maker.of(state).flatMap((item) => (item.kind === 'mine' ? [item.author] : []));
  assert.deepEqual(authors, [undefined, 'Ravi', undefined]);
});

test('what one told an agent comes back signed, and is one bubble; an agent that is away gets it later', async () => {
  let stream!: ReadableStreamDefaultController<Uint8Array>;
  const states: ChatState[] = [];
  const line = new ChatLine({
    session: 'agent-02:2',
    watch: true,
    ids: true,
    onChange: (state) => states.push(state),
    open: async () =>
      new Response(new ReadableStream({ start: (control) => void (stream = control) }), {
        headers: { 'content-type': 'text/event-stream' },
      }) as never,
    ask: async (path, { method } = {}) => {
      if (method === 'POST') return Response.json({ ok: true, queued: true }, { status: 202 });
      if (path.includes('/messages'))
        return Response.json({ messages: [{ id: 'm1', role: 'user', text: '[from lead-shop] Build the page.', time: '' }] });
      return Response.json({ agent: 'agent-02:2', can: ['read', 'write'], why: '', session: 's1' });
    },
  });
  const until = async (find: (state: ChatState) => boolean) => {
    for (let n = 0; n < 200; n++) {
      const state = states.at(-1);
      if (state && find(state)) return state;
      await new Promise((go) => setTimeout(go, 10));
    }
    throw new Error(`never: ${JSON.stringify(states.at(-1))}`);
  };
  line.start();
  try {
    const first = await until((s) => s.connection === 'live' && s.watched?.session === 's1');
    assert.deepEqual([first.entries[0]?.text, first.entries[0]?.by], ['Build the page.', { name: 'lead-shop' }]);
    await line.send('request-0004', 'Leave the footer.');
    assert.equal(states.at(-1)?.entries[1]?.sent, 'waiting');
    const text = '[from ada@example.com] Task t1 follow-up from ada@example.com. From: Ada\nLeave the footer.';
    stream.enqueue(new TextEncoder().encode(`event: message\ndata: ${JSON.stringify({ id: 'm2', role: 'user', text, time: '' })}\n\n`));
    const back = await until((s) => s.entries[1]?.sent === 'sent');
    assert.equal(back.entries.length, 2);
    assert.equal(back.entries[1]?.text, 'Leave the footer.');
  } finally {
    line.stop();
  }
});
