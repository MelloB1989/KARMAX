import { Pressable, Text } from 'react-native';
import ReanimatedSwipeable from 'react-native-gesture-handler/ReanimatedSwipeable';
import { useFleetTheme } from '../theme';
import { plainWords } from '../plain';
import type { Session } from '../sessions';
import { Line } from './line';
import { TEXT_SCALE } from './text-scale';

export type SessionWords = {
  /** Under the name of a session that asks something. */
  asks: string;
  /** Under the name of one that has not said anything. */
  silent: string;
  ago: (time: string) => string;
  /** On the button behind a row that can be ended. */
  end?: string;
};

export function SessionList({
  sessions,
  words,
  note,
  onOpen,
  onEnd,
}: {
  sessions: readonly Session[];
  words: SessionWords;
  /** A small line under each, such as its model. */
  note?: (session: Session) => string | undefined;
  onOpen: (session: Session) => void;
  /** Asked for by a swipe, and only where the fleet lets this person end it. */
  onEnd?: (session: Session) => void;
}) {
  return sessions.map((session) => {
    const at = session.last?.time;
    const mayEnd = onEnd && words.end && session.can.includes('end');
    const act = mayEnd ? { label: words.end ?? '', run: () => onEnd(session) } : undefined;
    const line = (
      <Line
        key={session.id}
        name={session.title || session.project || session.id}
        about={session.question ? words.asks : plainWords(session.last?.text ?? '') || words.silent}
        note={note?.(session)}
        fact={at ? words.ago(at) : undefined}
        dot={session.question ? 'waits' : undefined}
        loud
        onPress={() => onOpen(session)}
        act={act}
        testID={`session-${session.id}`}
      />
    );
    if (!act) return line;
    return (
      <ReanimatedSwipeable
        key={session.id}
        friction={1.5}
        overshootFriction={8}
        renderRightActions={(_progress, _drag, swipe) => (
          <EndButton
            label={act.label}
            onPress={() => {
              swipe.close();
              act.run();
            }}
          />
        )}
      >
        {line}
      </ReanimatedSwipeable>
    );
  });
}

function EndButton({ label, onPress }: { label: string; onPress: () => void }) {
  const theme = useFleetTheme();
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      style={{
        minWidth: 88,
        alignItems: 'center',
        justifyContent: 'center',
        marginRight: theme.gutter,
        marginVertical: 8,
        borderRadius: theme.radius,
        backgroundColor: theme.surface,
      }}
    >
      <Text
        maxFontSizeMultiplier={TEXT_SCALE}
        style={{ color: theme.broken, fontFamily: theme.medium, fontSize: 15 }}
      >
        {label}
      </Text>
    </Pressable>
  );
}
