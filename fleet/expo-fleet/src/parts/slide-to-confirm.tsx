import { useEffect, useRef, useState, type ReactNode } from 'react';
import { AccessibilityInfo, Platform, StyleSheet, Text, View } from 'react-native';
import { Gesture, GestureDetector } from 'react-native-gesture-handler';
import Animated, {
  useAnimatedStyle,
  useDerivedValue,
  useSharedValue,
  withSpring,
  type SharedValue,
} from 'react-native-reanimated';
import { scheduleOnRN } from 'react-native-worklets';
import { SLIDER_SCALE } from './text-scale';

/** How far the finger has to go before letting go means yes. */
const FAR_ENOUGH = 0.85;

export type SlideLook = {
  fill: string;
  onFill: string;
  lockedFill: string;
  onLocked: string;
  font: string;
  fontSize: number;
  height: number;
  /** The width of the knob, and its distance from the edge. */
  knob: number;
  inset: number;
  spring: { damping: number; stiffness: number; mass?: number };
};

/**
 * Slide to say yes. The app draws the knob, from how far it has gone (0 to 1).
 * Letting go early takes it back.
 *
 * With a screen reader it is a plain button: a double tap confirms. On an iPad and a Mac the keys
 * of the system's full keyboard access press a button the same way, and one Space would be the
 * yes: there only a tap with the screen reader on counts.
 */
export function SlideToConfirm({
  label,
  busyLabel,
  busy,
  locked,
  onConfirm,
  onNear,
  look,
  children,
}: {
  label: string;
  busyLabel: string;
  busy: boolean;
  /** Why it cannot be slid yet, in the place of the label. */
  locked?: string;
  onConfirm: () => void;
  /** It is far enough now, or not any more: for a tick in the hand. */
  onNear?: () => void;
  look: SlideLook;
  children: (progress: SharedValue<number>) => ReactNode;
}) {
  const { knob, inset, spring } = look;
  const [track, setTrack] = useState(0);
  const x = useSharedValue(0);
  const near = useSharedValue(false);
  const way = Math.max(1, track - knob - inset * 2);
  // The words stand in the middle as long as they fit there, and never under the knob.
  const beside = knob + inset * 2;

  // Not busy any more and still here: it did not work, so it goes back.
  useEffect(() => {
    if (!busy) x.set(withSpring(0, spring));
  }, [busy, spring, x]);

  const pan = Gesture.Pan()
    .enabled(!busy && !locked && track > 0)
    .activeOffsetX(4)
    .onUpdate((event) => {
      const next = Math.min(way, Math.max(0, event.translationX));
      x.set(next);
      const isNear = next / way >= FAR_ENOUGH;
      if (isNear !== near.get()) {
        near.set(isNear);
        if (onNear) scheduleOnRN(onNear);
      }
    })
    .onEnd((_event, finished) => {
      // A call or a gesture of the system takes the finger away: that is no yes.
      if (finished && near.get()) {
        x.set(withSpring(way, spring));
        scheduleOnRN(onConfirm);
      } else {
        x.set(withSpring(0, spring));
      }
      near.set(false);
    });

  const latest = useRef<(() => void) | undefined>(undefined);
  const confirm = busy || locked ? undefined : () => onConfirm();
  useEffect(() => {
    latest.current = confirm;
    return () => void (latest.current = undefined);
  });
  const tapped =
    confirm && Platform.OS === 'ios' && Platform.isPad
      ? () =>
          void AccessibilityInfo.isScreenReaderEnabled().then(
            (isOn) => isOn && latest.current?.(),
            () => undefined,
          )
      : confirm;

  const knobStyle = useAnimatedStyle(() => ({ transform: [{ translateX: x.get() }] }));
  const labelStyle = useAnimatedStyle(() => ({ opacity: 1 - Math.min(1, (x.get() / way) * 2) }));
  const progress = useDerivedValue(() => x.get() / way);
  const words = { fontFamily: look.font, fontSize: look.fontSize };

  return (
    <GestureDetector gesture={pan}>
      <View
        style={{
          height: look.height,
          justifyContent: 'center',
          borderRadius: look.height / 2,
          backgroundColor: locked ? look.lockedFill : look.fill,
        }}
        onLayout={(event) => setTrack(event.nativeEvent.layout.width)}
        accessible
        accessibilityRole="button"
        accessibilityLabel={locked ?? label}
        accessibilityState={{ busy, disabled: busy || Boolean(locked) }}
        onAccessibilityTap={tapped}
        // Android knows no onAccessibilityTap: there TalkBack's double tap is this action.
        accessibilityActions={
          Platform.OS === 'android' && confirm ? [{ name: 'activate', label }] : undefined
        }
        onAccessibilityAction={confirm}
        testID="slide-to-confirm"
      >
        <Animated.View style={[styles.label, labelStyle]}>
          <View style={[styles.side, locked ? null : { minWidth: beside }]} />
          <Text
            maxFontSizeMultiplier={SLIDER_SCALE}
            style={[styles.words, { ...words, color: locked ? look.onLocked : look.onFill }]}
          >
            {locked ?? label}
          </Text>
          <View style={[styles.side, { minWidth: inset }]} />
        </Animated.View>
        {busy ? (
          <View style={styles.label}>
            <View style={[styles.side, { minWidth: inset }]} />
            <Text
              maxFontSizeMultiplier={SLIDER_SCALE}
              style={[styles.words, { ...words, color: look.onFill }]}
            >
              {busyLabel}
            </Text>
            <View style={[styles.side, { minWidth: beside }]} />
          </View>
        ) : null}
        <Animated.View
          style={[{ position: 'absolute', left: inset }, knobStyle, locked ? styles.away : null]}
          testID="slide-knob"
        >
          {children(progress)}
        </Animated.View>
      </View>
    </GestureDetector>
  );
}

const styles = StyleSheet.create({
  label: { ...StyleSheet.absoluteFill, flexDirection: 'row', alignItems: 'center' },
  side: { flexGrow: 1, flexBasis: 0 },
  words: { flexShrink: 1, textAlign: 'center' },
  away: { opacity: 0 },
});
