import type { Agent } from './board';

export type AgentPlace = 'working' | 'waiting' | 'free' | 'offline';

const PLACES: Record<string, AgentPlace> = { working: 'working', waiting: 'waiting', down: 'offline' };
/** What a newer fleet calls otherwise is no work, so it stands with those who have none. */
export const placeOfAgent = ({ state }: Agent): AgentPlace => PLACES[state] ?? 'free';

/** The agents by what they do. Each slot is one of its own; who began last comes first. */
export function agentGroups(agents: readonly Agent[]): Record<AgentPlace, Agent[]> {
  const groups: Record<AgentPlace, Agent[]> = { working: [], waiting: [], free: [], offline: [] };
  for (const agent of agents) groups[placeOfAgent(agent)].push(agent);
  const began = ({ since }: Agent) => Date.parse(since ?? '') || 0;
  groups.working.sort((a, b) => began(b) - began(a));
  groups.waiting.sort((a, b) => began(a) - began(b));
  for (const place of ['free', 'offline'] as const) {
    groups[place].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }));
  }
  return groups;
}
