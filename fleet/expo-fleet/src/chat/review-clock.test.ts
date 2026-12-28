import assert from 'node:assert/strict';
import { test } from 'node:test';
import { ChatLine } from './line';
import type { Ask, FleetMessage, OpenStream } from './types';

const MINUTE = 60_000;

/** The person (or the network) sets the phone's clock right while the chat is open. */
for (const wrong of [10 * MINUTE, -10 * MINUTE])
  test(`the phone's clock was ${wrong / MINUTE} minutes wrong at the press and is set right before the list is read`, async () => {
    const real = Date.now;
    let off = wrong;
    Date.now = () => real() + off;
    let line: ChatLine | undefined;
    try {
      const message = (id: string, text: string, at: number): FleetMessage =>
        ({ id, role: 'user', text, time: new Date(at).toISOString(), cursor: id });
      const said = [message('old', 'before', real() - 5 * MINUTE), message('new', 'after', real() + 1_000)];
      const headers = () => ({ date: new Date(real()).toUTCString() });
      const ask: Ask = async () =>
        new Response(JSON.stringify({ messages: said, cursor: 'new', status: 'idle' }), { headers: headers() });
      const stream: OpenStream = async () =>
        new Response(new ReadableStream<Uint8Array>(), { headers: { 'content-type': 'text/event-stream', ...headers() } });
      const at = Date.now();
      off = 0;
      line = new ChatLine({ session: 'one', ids: true, ask, open: stream, onChange: () => {}, onText: () => {} });
      line.start();
      for (let n = 0; n < 400 && line.state.connection !== 'live'; n++) await new Promise((done) => setTimeout(done, 5));
      line.unsent('client-id-0001', 'before', [], at);
      line.unsent('client-id-0002', 'after', [], at);
      const failed = line.state.entries.filter(({ sent }) => sent === 'failed').map(({ id }) => id);
      assert.deepEqual(failed, ['client-id-0001']);
    } finally {
      line?.stop();
      Date.now = real;
    }
  });
