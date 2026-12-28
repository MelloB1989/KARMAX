import { Pressable, Text, View } from 'react-native';
import { useFleetTheme } from '../theme';
import type { SessionGroup } from '../session-groups';
import { TEXT_SCALE } from './text-scale';

/** The name over a group. A tap folds it; folded it still says how many ask. */
export function GroupHead({
  group,
  name,
  asks,
  label,
  onFold,
}: {
  group: SessionGroup;
  name: string;
  /** "2 ask you": shown while the group is folded. */
  asks?: string;
  /** What a screen reader says: the name, how many, how many ask. */
  label: string;
  onFold: () => void;
}) {
  const theme = useFleetTheme();
  const { folded, count } = group;
  return (
    <Pressable
      onPress={onFold}
      accessibilityRole="button"
      accessibilityLabel={label}
      accessibilityState={{ expanded: !folded }}
      testID={`group-${group.key}`}
      style={{
        cursor: 'pointer',
        minHeight: 48,
        flexDirection: 'row',
        flexWrap: 'wrap',
        alignItems: 'center',
        columnGap: 10,
        paddingHorizontal: theme.gutter,
        paddingTop: 8,
        paddingBottom: 4,
        backgroundColor: theme.canvas,
      }}
    >
      <Text
        maxFontSizeMultiplier={TEXT_SCALE}
        style={{
          flexShrink: 1,
          color: theme.text,
          fontFamily: theme.medium,
          fontSize: 18,
          lineHeight: 26,
        }}
      >
        {name}
      </Text>
      <Text
        maxFontSizeMultiplier={TEXT_SCALE}
        style={{
          color: theme.secondary,
          fontFamily: theme.regular,
          fontSize: 14,
          lineHeight: 26,
          fontVariant: ['tabular-nums'],
        }}
      >
        {count}
      </Text>
      {folded && asks ? (
        <Text
          maxFontSizeMultiplier={TEXT_SCALE}
          style={{ color: theme.waits, fontFamily: theme.regular, fontSize: 14, lineHeight: 26 }}
        >
          {asks}
        </Text>
      ) : null}
      <View style={{ flexGrow: 1, alignItems: 'flex-end', paddingRight: 4 }}>
        <View
          style={{
            width: 8,
            height: 8,
            borderRightWidth: 1.5,
            borderBottomWidth: 1.5,
            borderColor: theme.secondary,
            transform: [{ rotate: folded ? '-45deg' : '45deg' }],
          }}
        />
      </View>
    </Pressable>
  );
}
