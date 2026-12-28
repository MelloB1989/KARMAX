import type { Agent } from '../board';
import { placeOfAgent } from '../agent-groups';
import type { AgentWords } from './agent-list';
import { Line } from './line';

/** One slot: what it works on in large, then where, and who it is. */
export function AgentRow({
  agent,
  words,
  onOpen,
  still,
  selected,
}: {
  agent: Agent;
  words: AgentWords;
  /** Without it the row is only read. */
  onOpen?: (agent: Agent) => void;
  still?: boolean;
  /** Its page is open beside the list. */
  selected?: boolean;
}) {
  const place = placeOfAgent(agent);
  const task = place === 'working' || place === 'waiting' ? agent.title : undefined;
  const state = words.state(agent.state);
  return (
    <Line
      name={task || agent.name}
      about={task ? [agent.project || agent.repo, agent.name].filter(Boolean).join(', ') : state}
      note={task && place === 'waiting' ? state : undefined}
      fact={agent.since ? words.ago(agent.since) : undefined}
      dot={place === 'waiting' ? 'waits' : place === 'offline' ? 'broken' : place === 'working' ? 'live' : undefined}
      onPress={onOpen && (() => onOpen(agent))}
      still={still}
      selected={selected}
      testID={`agent-${agent.name}`}
    />
  );
}
