import assert from 'node:assert/strict';
import { test } from 'node:test';
import { decideApproval, readApproval, readApprovals, type Ask } from './approvals';
import type { AskOptions } from './client';

const ONE = {
  id: 7, kind: 'karmax', title: 'agent-03 wants to call google.mail.send', effect: 'The call runs once.', agent: 'agent-03',
  args: { to: 'ram@example.com' }, at: '2026-01-01T10:00:00Z', expires: '2026-01-01T10:30:00Z', state: 'pending', seen: 'abc', may_decide: true,
};

const fleet = (status: number, body?: unknown, headers?: Record<string, string>) => {
  const asked: { path: string; options?: AskOptions }[] = [];
  const ask: Ask = async (path, options) => {
    asked.push({ path, options });
    return new Response(body === undefined ? null : JSON.stringify(body), { status, headers });
  };
  return { ask, asked };
};

test('reads the board, and leaves out a row it cannot read', async () => {
  const { ask, asked } = fleet(200, { open: [ONE, { id: 'x' }], decided: [{ ...ONE, state: 'denied', decided_by: { login: 'asha@example.com', name: 'Asha' } }] }, { ETag: '"1"' });
  const got = await readApprovals(ask);
  assert.ok(got.kind === 'board');
  assert.equal(got.etag, '"1"');
  assert.deepEqual(got.board.open.map(({ id }) => id), [7]);
  assert.equal(got.board.decided[0]?.decided_by?.name, 'Asha');
  assert.equal(asked[0]?.path, '/v1/approvals/board');
});

test('waits only with an etag, and longer than the fleet holds it', async () => {
  const { ask, asked } = fleet(304);
  assert.deepEqual(await readApprovals(ask, { etag: '"1"', waitS: 50 }), { kind: 'same' });
  assert.equal(asked[0]?.path, '/v1/approvals/board?wait=50s');
  assert.ok((asked[0]?.options?.timeoutMs ?? 0) > 50_000);
});

test('takes along the version that was on the screen', async () => {
  const { ask, asked } = fleet(200, { ...ONE, state: 'denied' });
  const got = await decideApproval(ask, { id: 7, seen: 'abc' }, { approve: false, reason: 'wrong person' });
  assert.ok(got.kind === 'approval' && got.approval.state === 'denied');
  assert.equal(asked[0]?.path, '/v1/approvals/7/decide');
  assert.deepEqual(asked[0]?.options?.body, { approve: false, reason: 'wrong person', seen: 'abc' });
});

test('tells a changed one from a refusal and from a failure', async () => {
  const say = (status: number) => decideApproval(fleet(status, { error: 'why' }).ask, ONE, { approve: true });
  assert.deepEqual(await say(409), { kind: 'changed', why: 'why' });
  assert.deepEqual(await say(403), { kind: 'refused', status: 403, why: 'why' });
  assert.deepEqual(await say(500), { kind: 'failed', status: 500, why: 'why' });
});

test('an answer that is no approval is a failure, not an exception', async () => {
  assert.deepEqual(await readApproval(fleet(200, { id: 7 }).ask, 7), { kind: 'failed', status: 200 });
});

test("the assistant's approvals: where they are from, the exact words, and that they cannot be read", async () => {
  const one = { id: 1099511627783, source: 'assistant', kind: 'assistant', title: 'Pay the invoice', effect: 'The assistant does this once.', agent: 'assistant', state: 'pending', seen: 'v1' };
  const unread = [{ source: 'assistant', why: 'KARMAX does not answer' }, { why: 'no name' }];
  const read = async (body: unknown) => {
    const got = await readApprovals(async () => new Response(JSON.stringify(body)));
    assert.equal(got.kind, 'board');
    return got.kind === 'board' ? got.board : undefined;
  };
  const board = await read({
    open: [{ ...one, action: 'Pay 120.00 EUR.', floor: { state: 'on', rule: 'payments' }, yes_elsewhere: "in the operator's chat" }, { ...one, id: 2, floor: 'broken' }],
    decided: [],
    unread,
  });
  const [first, second] = board?.open ?? [];
  assert.deepEqual([first?.source, first?.action, first?.floor, first?.yes_elsewhere], ['assistant', 'Pay 120.00 EUR.', { state: 'on', rule: 'payments' }, "in the operator's chat"]);
  assert.equal(second?.floor, undefined);
  assert.deepEqual(board?.unread, [unread[0]]);

  const old = await read({ open: [{ ...one, source: undefined }], decided: [] });
  assert.deepEqual([old?.open[0]?.source, old?.unread], ['fleet', []]);
});
