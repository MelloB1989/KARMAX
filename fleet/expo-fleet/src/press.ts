import { AccessibilityInfo } from 'react-native';
import { requireOptionalNativeModule } from 'expo';
import type { Ways } from './press-rule';

/** What works the screen right now besides a finger, asked anew at every press. iOS only. */
export async function waysNow(): Promise<Ways> {
  const native = requireOptionalNativeModule<{ ways?: () => Promise<Ways> }>('KarmaxFleet');
  if (native?.ways) return native.ways();
  // A build that does not tell more: a keyboard may be there.
  const voiceOver = await AccessibilityInfo.isScreenReaderEnabled();
  return { voiceOver, switchControl: false, keyboard: true };
}
