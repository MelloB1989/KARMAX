import assert from 'node:assert/strict';
import { test } from 'node:test';
import { agentGroups } from './agent-groups';
import type { Agent } from './board';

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
