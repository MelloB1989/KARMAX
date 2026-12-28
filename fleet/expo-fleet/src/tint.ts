import { requireOptionalNativeModule } from 'expo';

/** The colour of the system's own controls in every window of the app: buttons of a question, the
 * cursor, what is chosen. Nothing happens in a build that cannot. iOS only. */
export async function tintWindows(colour: string): Promise<void> {
  await requireOptionalNativeModule<{ tintWindows?: (colour: string) => Promise<void> }>(
    'KarmaxFleet',
  )?.tintWindows?.(colour);
}
