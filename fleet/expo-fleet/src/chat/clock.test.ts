import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ServerClock } from './clock';
import { ChatLine } from './line';
import type { Ask, FleetMessage, OpenStream } from './types';

const MINUTES = 60_000;
const headers = (at: number) => new Headers({ date: new Date(at).toUTCString() });

test('the difference of the clocks comes from an answer that was quick', () => {
  const clock = new ServerClock();
  assert.equal(clock.ahead, undefined);
  assert.equal(clock.hear(new Headers(), 0, 0), false);
  // A long poll that ended while the phone slept says little, but more than nothing.
  assert.equal(clock.hear(headers(1_000_000_000), 1_000_000_000, 1_000_060_000), true);
  assert.equal(clock.ahead, -30_000);
  assert.equal(clock.hear(headers(1_000_400_000), 1_000_100_000, 1_000_100_400), true);
  assert.ok(Math.abs((clock.ahead ?? 0) - 300_000) < 1_000);
  assert.equal(clock.hear(headers(1_000_400_000), 1_000_100_000, 1_000_160_000), false, 'a slow one does not undo it');
  assert.equal(clock.hear(headers(1_000_401_000), 1_000_101_000, 1_000_101_900), false, 'about the same is no news');
});

for (const ahead of [5 * MINUTES, -5 * MINUTES])
  test(`the server's clock is ${ahead / MINUTES} minutes from the phone's: what failed is found, and an older one is not taken for it`, async () => {
    const now = () => Date.now() + ahead;
    const message = (id: string, text: string, at: number): FleetMessage =>
      ({ id, role: 'user', text, time: new Date(at).toISOString(), cursor: id });
    // Both are 2 minutes from the press by the server's clock, one before it and one after.
    const said = [message('old', 'before', now() - 2 * MINUTES), message('new', 'after', now() + 2 * MINUTES)];
    const ask: Ask = async () =>
      new Response(JSON.stringify({ messages: said, cursor: 'new', status: 'idle' }), { headers: headers(now()) });
    const stream: OpenStream = async () =>
      new Response(new ReadableStream<Uint8Array>(), { headers: { 'content-type': 'text/event-stream', date: new Date(now()).toUTCString() } });
    const line = new ChatLine({ session: 'one', ids: true, ask, open: stream, onChange: () => {}, onText: () => {} });
    line.start();
    for (let n = 0; n < 400 && line.state.connection !== 'live'; n++) await new Promise((done) => setTimeout(done, 5));
    assert.ok(Math.abs((line.state.ahead ?? 0) - ahead) < 2_000);
    const at = Date.now();
    line.unsent('client-id-0001', 'before', [], at);
    line.unsent('client-id-0002', 'after', [], at);
    const failed = line.state.entries.filter(({ sent }) => sent === 'failed').map(({ id }) => id);
    line.stop();
    assert.deepEqual(failed, ['client-id-0001']);
  });

/** The person (or the network) sets the phone's clock right while the chat is open. */
for (const wrong of [10 * MINUTES, -10 * MINUTES]) {
  const setRight = async (press: (line: ChatLine, at: number) => Promise<void> | void, first?: 'before the list') => {
    const real = Date.now;
    let off = wrong;
    let lost = true;
    Date.now = () => real() + off;
    const message = (id: string, text: string, at: number): FleetMessage =>
      ({ id, role: 'user', text, time: new Date(at).toISOString(), cursor: id });
    const said = [message('old', 'before', real() - 5 * MINUTES), message('new', 'after', real() + 1_000)];
    const ask: Ask = async (path, options) => {
      if (options?.method === 'POST') return new Response('{"error":"no such path"}', { status: 400, headers: headers(real()) });
      // It is there, and tells its time, but the chat cannot be read yet.
      if (lost) return new Response('{"error":"starting"}', { status: 503, headers: headers(real()) });
      return new Response(JSON.stringify({ messages: said, cursor: 'new', status: 'idle' }), { headers: headers(real()) });
    };
    const stream: OpenStream = async () =>
      new Response(new ReadableStream<Uint8Array>(), { headers: { 'content-type': 'text/event-stream', date: new Date(real()).toUTCString() } });
    const line = new ChatLine({ session: 'one', ids: true, ask, open: stream, onChange: () => {}, onText: () => {} });
    const until = async (is: () => boolean) => {
      for (let n = 0; n < 600 && !is(); n++) await new Promise((done) => setTimeout(done, 5));
    };
    try {
      if (first) {
        line.start();
        await until(() => line.state.ahead !== undefined);
      }
      const at = Date.now();
      if (first) await press(line, at);
      off = 0;
      lost = false;
      if (!first) line.start();
      else line.wake();
      await until(() => line.state.connection === 'live' && line.state.loaded);
      if (!first) await press(line, at);
      return line.state.entries.filter(({ sent }) => sent === 'failed').map(({ id }) => id);
    } finally {
      line.stop();
      Date.now = real;
    }
  };

  test(`the phone's clock was ${wrong / MINUTES} minutes wrong at the press: what is told of it later is judged by that clock`, async () => {
    const failed = await setRight((line, at) => {
      line.unsent('client-id-0001', 'before', [], at, -wrong);
      line.unsent('client-id-0002', 'after', [], at, -wrong);
    });
    assert.deepEqual(failed, ['client-id-0001']);
  });

  test(`the phone's clock was ${wrong / MINUTES} minutes wrong at the press, and is set right before the list is read`, async () => {
    const failed = await setRight(async (line) => {
      await line.send('client-id-0001', 'before');
      await line.send('client-id-0002', 'after');
      assert.equal(line.state.entries.filter(({ sent }) => sent === 'failed').length, 2);
    }, 'before the list');
    assert.deepEqual(failed, ['client-id-0001']);
  });
}
