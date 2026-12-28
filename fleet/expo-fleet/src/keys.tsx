import { requireNativeView, requireOptionalNativeModule } from 'expo';
import type { ComponentType, ReactNode } from 'react';
import { Platform, type NativeSyntheticEvent, type StyleProp, type ViewStyle } from 'react-native';

export type Key = {
  id: string;
  /** One letter, or a key by its name. */
  key: string;
  command?: boolean;
  /** What the system says of it while Cmd is held. */
  title: string;
};

type Around = { style?: StyleProp<ViewStyle>; children?: ReactNode };
type KeysProps = Around & { keys: Key[]; onKey: (event: NativeSyntheticEvent<{ id: string }>) => void };
type ActsProps = Around & { acts: string[]; onAct: (event: NativeSyntheticEvent<{ index: number }>) => void };

let views: { Keys: ComponentType<KeysProps>; Acts: ComponentType<ActsProps> } | undefined;

/** The views are there only in a build that has them, and only where there may be a keyboard or a mouse. */
function viewsHere() {
  if (Platform.OS !== 'ios' || !Platform.isPad) return undefined;
  if (!requireOptionalNativeModule<{ hasKeys?: boolean }>('KarmaxFleet')?.hasKeys) return undefined;
  views ??= { Keys: requireNativeView('KarmaxFleet', 'Keys'), Acts: requireNativeView('KarmaxFleet', 'Acts') };
  return views;
}

/** Hears the keys of a hardware keyboard for everything in it, on an iPad and on a Mac. Elsewhere it is not there. */
export function Keys({ keys, onKey, style, children }: Around & { keys: Key[]; onKey: (id: string) => void }) {
  const here = viewsHere();
  if (!here) return children;
  return (
    <here.Keys keys={keys} onKey={({ nativeEvent }) => onKey(nativeEvent.id)} style={style}>
      {children}
    </here.Keys>
  );
}

export type RowAct = { label: string; run: () => void };

/** A right click, or a long press, on a row opens a menu of these, on an iPad and on a Mac. */
export function RowActs({ acts, children }: { acts: RowAct[]; children: ReactNode }) {
  const here = viewsHere();
  if (!here || acts.length === 0) return children;
  return (
    <here.Acts acts={acts.map(({ label }) => label)} onAct={({ nativeEvent }) => acts[nativeEvent.index]?.run()}>
      {children}
    </here.Acts>
  );
}
