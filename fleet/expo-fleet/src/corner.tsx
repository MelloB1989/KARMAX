import { requireNativeView, requireOptionalNativeModule } from 'expo';
import type { ComponentType } from 'react';
import { Platform, StyleSheet, type NativeSyntheticEvent, type ViewProps } from 'react-native';

type CornerProps = ViewProps & { onCorner: (event: NativeSyntheticEvent<{ left: number }>) => void };
let Corner: ComponentType<CornerProps> | undefined;

function cornerHere() {
  if (Platform.OS !== 'ios' || !Platform.isPad) return undefined;
  if (!requireOptionalNativeModule<{ hasCorner?: boolean }>('KarmaxFleet')?.hasCorner) return undefined;
  Corner ??= requireNativeView<CornerProps>('KarmaxFleet', 'Corner');
  return Corner;
}

/**
 * Stands in a bar of the app's own and tells how much of its left side the window's buttons cover:
 * iPadOS lays them on the page when the window is not the whole screen. Told again when it changes;
 * never told where there is nothing. The system's own bars make this room by themselves.
 */
export function WindowCorner({ onLeft }: { onLeft: (left: number) => void }) {
  const Here = cornerHere();
  if (!Here) return null;
  return <Here style={StyleSheet.absoluteFill} pointerEvents="none" onCorner={({ nativeEvent }) => onLeft(nativeEvent.left)} />;
}
