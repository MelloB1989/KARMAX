import type { ReactNode } from 'react';
import { Pressable, Text } from 'react-native';
import ReanimatedSwipeable from 'react-native-gesture-handler/ReanimatedSwipeable';
import { useFleetTheme } from '../theme';
import { around, hasWords } from '../find-words';
import { plainWords } from '../plain';
import type { Session } from '../sessions';
import { Line } from './line';
import { RowActs } from '../keys';
import { TEXT_SCALE } from './text-scale';

export type SessionWords = {
  /** Under the name of a session that asks something. */
  asks: string;
  /** Under the name of one that has not said anything. */
  silent: string;
  ago: (time: string) => string;
  /** On the button behind a row that can be ended. */
  end?: string;
  /** On the button behind one that has ended and can be removed. */
  remove?: string;
};

type RowProps = {
  words: SessionWords;
  /** A small line under it, such as its model. */
  note?: (session: Session) => string | undefined;
  onOpen: (session: Session) => void;
  /** Asked for by a swipe, and only where the fleet lets this person end it. */
  onEnd?: (session: Session) => void;
  /** The same for one that has ended: it leaves the list for good. */
  onRemove?: (session: Session) => void;
};

export function SessionList({ sessions, ...rest }: RowProps & { sessions: readonly Session[] }) {
  return sessions.map((session) => <SessionRow key={session.id} session={session} {...rest} />);
}

export function SessionRow({
  session,
  words,
  note,
  onOpen,
  onEnd,
  onRemove,
  search,
  still,
  selected,
}: RowProps & {
  session: Session;
  /** What was searched for: the row then shows the place where it was found. */
  search?: { words: readonly string[]; mark: (text: string) => ReactNode };
  /** For a virtualized list, see `Line`. */
  still?: boolean;
  /** Its page is open beside the list. */
  selected?: boolean;
}) {
  const at = session.last?.time;
  const mayEnd = onEnd && words.end && session.can.includes('end');
  const mayRemove = onRemove && words.remove && session.can.includes('remove');
  const act = mayEnd
    ? { label: words.end ?? '', run: () => onEnd(session) }
    : mayRemove
      ? { label: words.remove ?? '', run: () => onRemove(session) }
      : undefined;
  const said = plainWords(session.last?.text ?? '');
  const found = search?.words.some((word) => hasWords([said], [word]));
  const line = (
    <Line
      name={session.title || session.project || session.id}
      about={
        found
          ? around(said, search?.words ?? [])
          : session.question
            ? words.asks
            : said || words.silent
      }
      note={note?.(session)}
      fact={at ? words.ago(at) : undefined}
      dot={session.question ? 'waits' : undefined}
      loud={!found}
      onPress={() => onOpen(session)}
      act={act}
      mark={search?.mark}
      still={still}
      selected={selected}
      testID={`session-${session.id}`}
    />
  );
  return (
    <SwipeAct key={session.id} act={act}>
      {line}
    </SwipeAct>
  );
}

/**
 * A button behind a row, found by a swipe. The row itself needs the same as an action for a
 * screen reader. In a list whose rows are used again it takes a `key`, so that it begins closed.
 */
export function SwipeAct({
  act,
  children,
}: {
  act?: { label: string; run: () => void };
  children: ReactNode;
}) {
  if (!act) return children;
  return (
    <RowActs acts={[act]}>
      <ReanimatedSwipeable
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
        {children}
      </ReanimatedSwipeable>
    </RowActs>
  );
}

function EndButton({ label, onPress }: { label: string; onPress: () => void }) {
  const theme = useFleetTheme();
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      style={{
        cursor: 'pointer',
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
