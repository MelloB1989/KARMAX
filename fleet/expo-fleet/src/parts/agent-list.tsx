import type { Agent, Waits } from '../board';
import { wantsAnswer } from '../agent-groups';
import { Line } from './line';

export type AgentWords = {
  /** What an agent without a task does, by its state; `waits` is why one that has a task is idle, from a fleet that tells. */
  state: (state: string, waits?: Waits) => string;
  ago: (time: string) => string;
};

const ORDER = ['waiting', 'working', 'down', 'cooling'];
const place = ({ state }: Agent) => (ORDER.indexOf(state) + ORDER.length + 1) % (ORDER.length + 1);

/** Who asks or works comes first, who is free last. */
export function AgentList({
  agents,
  words,
  onOpen,
}: {
  agents: readonly Agent[];
  words: AgentWords;
  /** Only for an agent that is idle with a task open. */
  onOpen?: (agent: Agent) => void;
}) {
  return [...agents]
    .sort((a, b) => place(a) - place(b))
    .map((agent) => {
      const waits = agent.state === 'waiting';
      const state = words.state(agent.state, agent.waits);
      const busy = waits || agent.state === 'working';
      return (
        <Line
          key={agent.name}
          name={(busy && agent.title) || agent.name}
          about={
            busy && agent.title ? (waits ? `${agent.name}, ${state}` : agent.name) : state
          }
          fact={agent.since ? words.ago(agent.since) : undefined}
          dot={wantsAnswer(agent) ? 'waits' : agent.state === 'down' ? 'broken' : agent.state === 'working' ? 'live' : undefined}
          onPress={waits && onOpen ? () => onOpen(agent) : undefined}
          testID={`agent-${agent.name}`}
        />
      );
    });
}
