import { requireOptionalNativeModule } from 'expo';

/**
 * Whether this is the iPad app on a Mac. For what a Mac has not, or may be without; how a page
 * is laid out follows the width of the window. False in a build that does not say it.
 */
export const isOnMac = (): boolean =>
  requireOptionalNativeModule<{ onMac?: boolean }>('KarmaxFleet')?.onMac === true;
