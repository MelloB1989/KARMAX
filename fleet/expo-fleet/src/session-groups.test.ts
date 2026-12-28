import assert from 'node:assert/strict';
import { test } from 'node:test';
import { markWords, wordsOf } from './find-words';
import { filtersOf, sessionItems, type SessionItem } from './session-groups';
import { sessionsSchema } from './sessions';

const SHOP = { id: 'w1', name: 'Shop', order: 1 };
const DOCS = { id: 'w2', name: 'Docs', order: 0 };
const last = (minute: number, text = '') => ({ text, time: `2026-01-01T10:${minute}:00Z` });
const ROWS = [
  { id: 'op-1', title: 'Slow list', kind: 'desk', workspace: SHOP, last: last(30, 'The **index** is missing.') },
  { id: 'op-2', title: 'New colours', kind: 'desk', workspace: SHOP, last: last(10), question: true },
  { id: 'lead-shop', title: '', project: 'shop', kind: 'lead', workspace: SHOP, last: last(20) },
  { id: 'lead-docs', title: 'Résumé of the week', kind: 'lead', workspace: DOCS, last: last(40) },
  { id: 'agent-1', title: 'A talk', kind: 'agent', subject: 'thing:1', last: last(50) },
];
const read = (rows: unknown[]) => sessionsSchema.parse({ sessions: rows });
const plain = (items: SessionItem[]) =>
  items.map((item) => (item.type === 'group' ? `# ${item.group.name ?? item.group.kind}` : item.session.id));

test('groups by workspace in the order of the desk, who asks first, then leads, then the last spoken', () => {
  assert.deepEqual(plain(sessionItems({ sessions: read(ROWS) })), [
    '# Docs', 'lead-docs', '# Shop', 'op-2', 'lead-shop', 'op-1', '# topics', 'agent-1',
  ]);
});

test('without workspaces there is one group for the desk', () => {
  const old = ROWS.map(({ workspace: _none, ...row }) => row);
  assert.deepEqual(plain(sessionItems({ sessions: read(old) })), [
    '# desk', 'op-2', 'lead-docs', 'lead-shop', 'op-1', '# topics', 'agent-1',
  ]);
});

test('a workspace that cannot be read does not take its session along', () => {
  const [session] = read([{ id: 'op-1', workspace: { name: 3 } }]);
  assert.equal(session?.id, 'op-1');
  assert.equal(session?.workspace, undefined);
});

test('a folded group keeps its head, with how many ask', () => {
  const items = sessionItems({ sessions: read(ROWS), folded: { 'workspace:w1': true } });
  assert.deepEqual(plain(items), ['# Docs', 'lead-docs', '# Shop', '# topics', 'agent-1']);
  const shop = items.find((item) => item.type === 'group' && item.group.name === 'Shop');
  assert.ok(shop?.type === 'group');
  assert.deepEqual([shop.group.count, shop.group.asking, shop.group.folded], [3, 1, true]);
});

test('a search goes over every text, through folded groups, and together with the filter', () => {
  const find = (query: string, filter?: 'leads') =>
    plain(
      sessionItems({
        sessions: read(ROWS),
        words: wordsOf(query),
        filter,
        folded: { 'workspace:w1': true },
        about: ({ subject }) => (subject ? 'Export of the fees' : undefined),
      }),
    );
  assert.deepEqual(find('slow'), ['op-1']);
  assert.deepEqual(find('index is'), ['op-1']);
  assert.deepEqual(find('export fees'), ['agent-1']);
  assert.deepEqual(find('SHOP'), ['op-2', 'lead-shop', 'op-1']);
  assert.deepEqual(find('shop', 'leads'), ['lead-shop']);
  assert.deepEqual(find('resume'), ['lead-docs']);
  assert.deepEqual(find('nothing like it'), []);
});

test('has a filter only for what this person can have', () => {
  const told = (rows: unknown[], mayStart?: boolean) =>
    filtersOf(read(rows), { mayStart }).map(({ filter, count }) => `${filter} ${count}`);
  assert.deepEqual(told(ROWS), ['all 5', 'asks 1', 'leads 2', 'sessions 2', 'topics 1']);
  assert.deepEqual(told(ROWS.slice(2, 4)), []);
  assert.deepEqual(told(ROWS.slice(4)), []);
  assert.deepEqual(told(ROWS.slice(2, 4), true), ['all 2', 'asks 0', 'leads 2', 'sessions 0']);
});

test('marks what was found, whatever its accents', () => {
  assert.deepEqual(markWords('A Résumé.', wordsOf('resume')), [
    { text: 'A ', hit: false },
    { text: 'Résumé', hit: true },
    { text: '.', hit: false },
  ]);
});
