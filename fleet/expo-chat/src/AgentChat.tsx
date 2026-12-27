import { requireNativeView } from 'expo';
import { useImperativeHandle, useMemo, useRef, useState, type ComponentType, type Ref } from 'react';
import type { NativeSyntheticEvent, StyleProp, ViewStyle } from 'react-native';
import { Rows } from './rows';
import { PROMPT_LINES } from './fold';
import { defaultWords, mergeTheme } from './theme';
import type { AgentChatProps, AgentChatRef, Answer, NativeChatProps, NativeChatRef } from './types';

type Told<T> = (event: NativeSyntheticEvent<T>) => void;
type NativeProps = NativeChatProps & {
  ref: Ref<NativeChatRef>;
  style?: StyleProp<ViewStyle>;
  onSend: Told<{ id: string; text: string }>;
  onStop: Told<object>;
  onAttach: Told<object>;
  onAnswer: Told<{ question: string; answers: Answer[] }>;
  onAction: Told<{ item: string; action: string }>;
  onLink: Told<{ url: string }>;
  onDraft: Told<{ text: string }>;
  onOlder: Told<object>;
  onRetry: Told<{ id: string }>;
  onChoice: Told<{ id: string; value: string }>;
};

const NativeChat = requireNativeView('KarmaxChat') as ComponentType<NativeProps>;

export function AgentChat({ ref, ...props }: AgentChatProps & { ref?: Ref<AgentChatRef> }) {
  const { items, theme, words, insets, resolveLink } = props;
  const native = useRef<NativeChatRef>(null);
  const [rows] = useState(
    () =>
      new Rows(async (id, from, blocks, done) => {
        if (!native.current) throw new Error('no view yet');
        await native.current.patch(id, from, JSON.stringify(blocks), done);
      }, resolveLink),
  );
  const data = useMemo(() => {
    rows.setResolver(resolveLink);
    return rows.native(items);
  }, [items, resolveLink, rows]);
  const allTheme = useMemo(() => mergeTheme(theme), [theme]);
  const allWords = useMemo(() => ({ ...defaultWords, ...words }), [words]);

  useImperativeHandle(
    ref,
    () => ({
      append: (id, delta, anew) => rows.append(id, delta, anew),
      scrollToEnd: (animated = true) => void native.current?.scrollToEnd(animated),
      focus: () => void native.current?.focus(),
      setDraft: (text) => void native.current?.setDraft(text),
    }),
    [rows],
  );

  return (
    <NativeChat
      ref={native}
      style={[{ flex: 1 }, props.style]}
      rows={data}
      presence={props.presence}
      theme={allTheme}
      words={allWords}
      composer={props.composer}
      greeting={props.greeting}
      starters={props.starters ?? NONE}
      hasOlder={props.hasOlder ?? false}
      promptLines={Math.max(0, Math.round(props.promptLines ?? PROMPT_LINES))}
      insets={{ top: insets?.top ?? 0, bottom: insets?.bottom ?? 0 }}
      onSend={({ nativeEvent: { id, text } }) => props.onSend({ id, text })}
      onStop={() => props.onStop?.()}
      onAttach={() => props.onAttach?.()}
      onAnswer={({ nativeEvent: { question, answers } }) => props.onAnswer?.({ question, answers })}
      onAction={({ nativeEvent: { item, action } }) => props.onAction?.({ item, action })}
      onLink={({ nativeEvent: { url } }) => props.onLink?.({ url })}
      onDraft={({ nativeEvent: { text } }) => props.onDraft?.({ text })}
      onOlder={() => props.onOlder?.()}
      onRetry={({ nativeEvent: { id } }) => props.onRetry?.({ id })}
      onChoice={({ nativeEvent: { id, value } }) => props.onChoice?.({ id, value })}
    />
  );
}

const NONE: never[] = [];
