import assert from 'node:assert/strict';
import { test } from 'node:test';
import { agentGroups, wantsAnswer } from './agent-groups';
import { boardSchema, type Agent } from './board';

test('each slot stands once, by what it does', () => {
  const agent = (name: string, state: string, since?: string) => ({ name, state, since }) as Agent;
  const groups = agentGroups([
    agent('agent-10', 'standby'),
    agent('agent-02', 'working', '2026-01-01T10:00:00Z'),
    agent('agent-02:2', 'working', '2026-01-01T11:00:00Z'),
    agent('agent-09', 'cooling'),
    agent('agent-03', 'waiting', '2026-01-01T11:00:00Z'),
    agent('agent-04', 'waiting', '2026-01-01T09:00:00Z'),
    agent('agent-05', 'down'),
  ]);
  const names = Object.entries(groups).map(([place, all]) => [place, ...all.map(({ name }) => name)].join(' '));
  assert.deepEqual(names, [
    'working agent-02:2 agent-02',
    'waiting agent-04 agent-03',
    'free agent-09 agent-10',
    'offline agent-05',
  ]);
});

test('a waiting agent wants an answer unless its fleet says otherwise', () => {
  const read = (waits?: unknown, state = 'waiting') =>
    boardSchema.parse({ agents: [{ name: 'agent-01', state, waits }] }).agents[0]!;
  assert.equal(wantsAnswer(read()), true); // an older fleet
  assert.equal(wantsAnswer(read({ why: 'asks', text: 'asks something' })), true);
  assert.equal(wantsAnswer(read({ why: 'novel', text: 'something newer' })), true);
  assert.equal(wantsAnswer(read({ why: 'reported', since: '2026-01-01T09:00:00Z', text: 'done, report not closed yet' })), false);
  assert.equal(wantsAnswer(read({ why: 'silent' })), false);
  assert.equal(wantsAnswer(read(undefined, 'working')), false);
  assert.equal(read({ nonsense: 1 }).waits, undefined); // and the agent is still there
});
