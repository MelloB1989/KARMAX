import type { Ref } from 'react';
import { View } from 'react-native';
import type { AgentChatProps, AgentChatRef } from './types';

/** Shows nothing yet. */
export function AgentChat(props: AgentChatProps & { ref?: Ref<AgentChatRef> }) {
  return <View style={[{ flex: 1 }, props.style]} />;
}
