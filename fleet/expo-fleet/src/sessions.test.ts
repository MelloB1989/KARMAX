import assert from 'node:assert/strict';
import { test } from 'node:test';
import { deskOf, foldersSchema, leadCalled, leadsOf, modelOf, sessionsSchema } from './sessions';

const at = (minute: number) => `2026-01-01T10:${String(minute).padStart(2, '0')}:00Z`;
const last = (minute: number) => ({ role: 'assistant', text: 'Done.', time: at(minute) });

const ROWS = [
  { id: 'agent-1', title: 'About fees', status: 'idle', kind: 'agent', last: last(50) },
  { id: 'op-1', title: 'Late', status: 'idle', kind: 'desk', last: last(40), can: ['send', 'end'] },
  { id: 'lead-shop', title: 'Shop', status: 'idle', kind: 'lead', project: 'shop', last: last(10) },
  { id: 'lead-docs', title: 'Docs', status: 'idle', kind: 'lead', project: 'docs', last: last(20) },
  { id: 'op-2', title: 'Asks', status: 'idle', kind: 'desk', question: true, last: last(1) },
];
const read = (rows: unknown[]) => sessionsSchema.parse({ sessions: rows });
const ids = (rows: { id: string }[]) => rows.map(({ id }) => id);

test('puts who asks on top, then the leads, then who spoke last, and no chat about an intent', () => {
  assert.deepEqual(ids(deskOf(read(ROWS))), ['op-2', 'lead-docs', 'lead-shop', 'op-1']);
});

test('has the leads alone', () => {
  assert.deepEqual(ids(leadsOf(read(ROWS))), ['lead-docs', 'lead-shop']);
});

test('finds a lead by its id, by what follows "lead-" and by its project, and by nothing else', () => {
  const sessions = read(ROWS);
  for (const name of ['lead-shop', 'shop']) assert.equal(leadCalled(sessions, name)?.id, 'lead-shop');
  for (const name of ['', 'op-1', 'other']) assert.equal(leadCalled(sessions, name), undefined);
});

test('names the model only to whoever may choose one', () => {
  const settings = { model: { id: 'big', label: 'Big' }, effort: 'high' };
  const may = { models: [{ id: 'big', label: 'Big', efforts: ['high'] }] };
  const [told, untold] = read([
    { ...ROWS[1], settings: { ...settings, may } },
    { ...ROWS[1], settings },
  ]);
  assert.equal(told && modelOf(told), 'Big, high');
  assert.equal(untold && modelOf(untold), undefined);
});

test('reads folders with and without what may be chosen in them', () => {
  const may = { models: [{ id: 'big', label: 'Big', efforts: ['low'] }] };
  const folders = foldersSchema.parse({
    folders: [{ name: 'shop', may }, { name: 'docs', models: ['small'] }, { name: 'bare' }],
  });
  assert.deepEqual(folders.map(({ models }) => models.map(({ id }) => id)), [['big'], ['small'], []]);
});
