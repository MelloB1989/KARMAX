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
