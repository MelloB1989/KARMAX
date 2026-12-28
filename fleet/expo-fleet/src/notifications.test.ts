import assert from 'node:assert/strict';
import { test } from 'node:test';
import type { Ask } from './approvals';
import type { AskOptions } from './client';
import { forgetDevice, forgetToken, markRead, openedBy, readInbox, registerDevice, saveNotifySettings } from './notifications';

const NOTE = { id: 9, kind: 'message', title: 'hi', from: { login: 'asha@example.com', name: 'Asha' }, at: '2026-01-01T10:00:00Z' };

const fleet = (status: number, body?: unknown, headers?: Record<string, string>) => {
  const asked: { path: string; options?: AskOptions }[] = [];
  const ask: Ask = async (path, options) => {
    asked.push({ path, options });
    return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
  };
  return { ask, asked };
};

test('reads the inbox, and leaves out a row it cannot read', async () => {
  const { ask, asked } = fleet(200, { unread: 1, items: [NOTE, { id: 'x' }], more: true }, { ETag: '"1"' });
  const got = await readInbox(ask, { before: 12 });
  assert.ok(got.kind === 'inbox');
  assert.deepEqual([got.etag, got.inbox.unread, got.inbox.more], ['"1"', 1, true]);
  assert.deepEqual(got.inbox.items.map(({ id, from, read }) => [id, from?.name, read]), [[9, 'Asha', undefined]]);
  assert.equal(asked[0]?.path, '/v1/notifications?before=12');
});

test('waits only with an etag, and longer than the fleet holds it', async () => {
  const { ask, asked } = fleet(304);
  assert.deepEqual(await readInbox(ask, { etag: '"1"' }), { kind: 'same' });
  assert.equal(asked[0]?.path, '/v1/notifications?wait=50s');
  assert.ok((asked[0]?.options?.timeoutMs ?? 0) > 50_000);
});

test('marks as read, and has the inbox after it', async () => {
  const { ask, asked } = fleet(200, { unread: 0, items: [] });
  const got = await markRead(ask, { upto: 9 });
  assert.ok(got.kind === 'inbox' && got.inbox.unread === 0);
  assert.deepEqual([asked[0]?.path, asked[0]?.options], ['/v1/notifications/read', { method: 'POST', body: { upto: 9 } }]);
});

test('registers a phone and signs it out, once or twice', async () => {
  const on = fleet(200, { id: 'd1', platform: 'ios', added: NOTE.at, seen: NOTE.at });
  const phone = { token: 'ExponentPushToken[fake-12345678]', platform: 'ios' as const, version: '1.0' };
  const got = await registerDevice(on.ask, phone);
  assert.ok(got.kind === 'device' && got.device.id === 'd1');
  assert.deepEqual(on.asked[0]?.options?.body, phone);
  const off = fleet(404, { error: 'no such device of yours' });
  assert.deepEqual(await forgetDevice(off.ask, 'd1'), { kind: 'done' });
  assert.deepEqual([off.asked[0]?.path, off.asked[0]?.options?.method], ['/v1/devices/d1', 'DELETE']);
  assert.deepEqual(await forgetDevice(fleet(503, { error: 'why' }).ask, 'd1'), { kind: 'failed', status: 503, why: 'why' });
});

test('ends the token of this phone, and says so when the fleet could not', async () => {
  const token = 'ExponentPushToken[fake-12345678]';
  const { ask, asked } = fleet(200, { ok: true });
  assert.deepEqual(await forgetToken(ask, token), { kind: 'done' });
  assert.deepEqual([asked[0]?.path, asked[0]?.options], ['/v1/devices', { method: 'DELETE', body: { token } }]);
  assert.equal((await forgetToken(fleet(405, {}).ask, token)).kind, 'failed');
  assert.equal((await forgetToken(fleet(404, {}).ask, token)).kind !== 'done', true);
});

test('saves the settings, and says why they are refused', async () => {
  const settings = { off: ['answer'], quiet: true, from: '23:00', to: '06:00', zone: 'Asia/Kolkata', approvals: true };
  assert.deepEqual(await saveNotifySettings(fleet(200, settings).ask, settings), { kind: 'settings', settings });
  assert.deepEqual(await saveNotifySettings(fleet(400, { error: 'why' }).ask, settings), { kind: 'failed', status: 400, why: 'why' });
});

test('a push opens a path of the app and nothing else', () => {
  assert.deepEqual(openedBy({ id: 9, kind: 'approval', link: '/approvals/7' }), { id: 9, path: '/approvals/7' });
  assert.deepEqual(openedBy({ id: 9, link: 'https://example.com/' }), { id: 9 });
  assert.deepEqual(openedBy({ link: '//example.com/' }), {});
  assert.deepEqual(openedBy({ count: 3 }), {});
  assert.deepEqual(openedBy(null), {});
});
