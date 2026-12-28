import type { ReactNode } from 'react';
import { Pressable, Text, useWindowDimensions, View } from 'react-native';
import Animated, { FadeInDown } from 'react-native-reanimated';
import { useFleetTheme } from '../theme';
import { TEXT_SCALE } from './text-scale';

/** One row: a name, what it is at, and a fact at the end. With a dot when it wants something. */
export function Line({
  name,
  about,
  note,
  fact,
  dot,
  loud,
  label,
  onPress,
  act,
  mark,
  still = false,
  selected = false,
  testID,
}: {
  name: string;
  about?: string;
  /** Small, under what it is at. */
  note?: string;
  fact?: string;
  dot?: 'waits' | 'broken' | 'live';
  /** The line under the name in the colour of the dot. */
  loud?: boolean;
  /** What a screen reader says instead of the three texts. */
  label?: string;
  onPress?: () => void;
  /** What a swipe does here, for whoever cannot swipe. */
  act?: { label: string; run: () => void };
  /** Draws a text with the words that were searched for marked. */
  mark?: (text: string) => ReactNode;
  /** In a virtualized list, where a row is used again for another thing: nothing rolls in. */
  still?: boolean;
  /** Its page is open beside the list. */
  selected?: boolean;
  testID?: string;
}) {
  const theme = useFleetTheme();
  const color = dot ? theme[dot] : undefined;
  // Large text needs the whole width: the fact then stands under the name.
  const stacked = useWindowDimensions().fontScale > 1.3;
  return (
    <Pressable
      disabled={!onPress}
      onPress={onPress}
      accessible
      accessibilityRole={onPress ? 'button' : undefined}
      accessibilityLabel={label}
      accessibilityState={selected ? { selected } : undefined}
      accessibilityActions={act ? [{ name: 'act', label: act.label }] : undefined}
      onAccessibilityAction={act ? act.run : undefined}
      testID={testID}
      style={({ pressed }) => ({
        cursor: 'pointer',
        minHeight: 48,
        flexDirection: stacked ? 'column' : 'row',
        alignItems: stacked ? 'stretch' : 'flex-start',
        gap: stacked ? 2 : 12,
        paddingHorizontal: 12,
        marginHorizontal: theme.gutter - 12,
        paddingVertical: 12,
        borderRadius: theme.radius,
        backgroundColor: pressed || selected ? theme.pressed : undefined,
      })}
    >
      <View style={{ flex: stacked ? undefined : 1, gap: 2 }}>
        <Text
          maxFontSizeMultiplier={TEXT_SCALE}
          style={{ color: theme.text, fontFamily: theme.medium, fontSize: 16, lineHeight: 24 }}
        >
          {mark ? mark(name) : name}
        </Text>
        {about ? (
          // A new line of what it does rolls in under the name.
          <Animated.Text
            maxFontSizeMultiplier={TEXT_SCALE}
            key={still ? 'about' : about}
            entering={still ? undefined : FadeInDown.duration(240)}
            numberOfLines={stacked ? 4 : 2}
            style={{
              color: loud && color ? color : theme.secondary,
              fontFamily: theme.regular,
              fontSize: 15,
              lineHeight: 22,
            }}
          >
            {mark ? mark(about) : about}
          </Animated.Text>
        ) : null}
        {note ? (
          <Text
            maxFontSizeMultiplier={TEXT_SCALE}
            style={{
              color: theme.secondary,
              fontFamily: theme.regular,
              fontSize: 13,
              lineHeight: 20,
            }}
          >
            {mark ? mark(note) : note}
          </Text>
        ) : null}
      </View>
      {fact || color ? (
        <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
          {color ? (
            <View style={{ width: 8, height: 8, borderRadius: 4, backgroundColor: color }} />
          ) : null}
          {fact ? (
            <Text
              maxFontSizeMultiplier={TEXT_SCALE}
              style={{
                color: theme.secondary,
                fontFamily: theme.regular,
                fontSize: 13,
                lineHeight: 24,
                fontVariant: ['tabular-nums'],
              }}
            >
              {fact}
            </Text>
          ) : null}
        </View>
      ) : null}
    </Pressable>
  );
}
