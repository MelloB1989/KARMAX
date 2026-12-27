import { requireNativeView } from 'expo';
import type { ViewProps } from 'react-native';

export type ProbeProps = ViewProps & { text: string; dark: boolean };

export const ProbeView = requireNativeView<ProbeProps>('ExpoChat');
