import { Pressable, ScrollView, Text } from 'react-native';
import { useFleetTheme } from '../theme';
import type { FilterCount, SessionFilter } from '../session-groups';
import { TEXT_SCALE } from './text-scale';

/** One row of filters, each with its number; one of them is on. */
export function FilterRow({
  filters,
  chosen,
  names,
  onChoose,
}: {
  filters: readonly FilterCount[];
  chosen: SessionFilter;
  names: Record<SessionFilter, string>;
  onChoose: (filter: SessionFilter) => void;
}) {
  const theme = useFleetTheme();
  return (
    <ScrollView
      horizontal
      showsHorizontalScrollIndicator={false}
      keyboardShouldPersistTaps="handled"
      style={{ flexGrow: 0, flexShrink: 0 }}
      contentContainerStyle={{ gap: 8, paddingHorizontal: theme.gutter, paddingVertical: 4 }}
    >
      {filters.map(({ filter, count }) => {
        const on = filter === chosen;
        const color = on ? theme.onChosen : theme.text;
        return (
          <Pressable
            key={filter}
            onPress={() => onChoose(filter)}
            hitSlop={{ top: 6, bottom: 6 }}
            accessibilityRole="button"
            accessibilityState={{ selected: on }}
            accessibilityLabel={`${names[filter]}, ${count}`}
            testID={`filter-${filter}`}
            style={{
              cursor: 'pointer',
              minHeight: 36,
              flexDirection: 'row',
              alignItems: 'center',
              gap: 6,
              paddingHorizontal: 14,
              borderRadius: 999,
              backgroundColor: on ? theme.chosen : theme.surface,
            }}
          >
            <Text
              maxFontSizeMultiplier={TEXT_SCALE}
              style={{ color, fontFamily: theme.medium, fontSize: 14, lineHeight: 20 }}
            >
              {names[filter]}
            </Text>
            <Text
              maxFontSizeMultiplier={TEXT_SCALE}
              style={{
                color: on ? theme.onChosen : theme.secondary,
                fontFamily: theme.regular,
                fontSize: 14,
                lineHeight: 20,
                fontVariant: ['tabular-nums'],
              }}
            >
              {count}
            </Text>
          </Pressable>
        );
      })}
    </ScrollView>
  );
}
