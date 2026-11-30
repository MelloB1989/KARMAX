import Constants from 'expo-constants';
import * as Device from 'expo-device';
import * as Notifications from 'expo-notifications';
import { Platform } from 'react-native';
import { create } from 'zustand';

// How notifications behave while the app is foregrounded (SDK 53+ fields).
Notifications.setNotificationHandler({
  handleNotification: async () => ({
    shouldPlaySound: true,
    shouldSetBadge: false,
    shouldShowBanner: true,
    shouldShowList: true,
  }),
});

// The "ping" category: what the daemon sends with `karmax device ping` or the
// settings screen's test button. Its data names the screen a tap opens.
export const PING_CATEGORY = 'ping';
void Notifications.setNotificationCategoryAsync(PING_CATEGORY, [
  { identifier: 'open', buttonTitle: 'Open', options: { opensAppToForeground: true } },
]).catch(() => {
  // unsupported (web) — a plain tap still opens the screen
});

// screenForNotification is where a tapped notification goes.
export function screenForNotification(data: { type?: string; screen?: string } | undefined): string {
  if (data?.type === 'ping') {
    switch (data.screen) {
      case 'inbox':
        return '/inbox';
      case 'notifications':
        return '/inbox?tab=notifications';
      case 'chat':
        return '/';
      default:
        return '/settings';
    }
  }
  if (data?.type === 'proposal') return '/inbox';
  if (data?.type === 'notification') return '/inbox?tab=notifications';
  return '/';
}

export type PushStatus = 'unknown' | 'registered' | 'denied' | 'unavailable' | 'error';

// usePushState is what the settings screen shows about push.
export const usePushState = create<{
  status: PushStatus;
  detail: string;
  at: string | null;
  set: (status: PushStatus, detail?: string) => void;
}>((set) => ({
  status: 'unknown',
  detail: '',
  at: null,
  set: (status, detail = '') => set({ status, detail, at: new Date().toISOString() }),
}));

// registerForPushAsync requests permission and returns the Expo push token, or
// null when unavailable (simulator, denied permission, or running in Expo Go
// without a development build — remote push requires a dev build from SDK 53).
export async function registerForPushAsync(): Promise<string | null> {
  if (!Device.isDevice) {
    usePushState.getState().set('unavailable', 'push needs a real device');
    return null;
  }

  if (Platform.OS === 'android') {
    await Notifications.setNotificationChannelAsync('default', {
      name: 'default',
      importance: Notifications.AndroidImportance.MAX,
    });
  }

  const existing = await Notifications.getPermissionsAsync();
  let status = existing.status;
  if (status !== 'granted') {
    status = (await Notifications.requestPermissionsAsync()).status;
  }
  if (status !== 'granted') {
    usePushState.getState().set('denied', 'notifications are off for KARMAX in Settings');
    return null;
  }

  const projectId = Constants.expoConfig?.extra?.eas?.projectId;
  try {
    const token = await Notifications.getExpoPushTokenAsync(
      projectId ? { projectId } : undefined,
    );
    return token.data;
  } catch {
    // No EAS project configured yet, or unsupported in Expo Go.
    usePushState.getState().set('unavailable', 'no push token (dev build with an EAS project id needed)');
    return null;
  }
}

// addNotificationListeners wires received + tapped handlers and returns a
// cleanup function that removes both subscriptions.
export function addNotificationListeners(
  onReceive?: (notification: Notifications.Notification) => void,
  onRespond?: (response: Notifications.NotificationResponse) => void,
): () => void {
  const received = Notifications.addNotificationReceivedListener((n) => onReceive?.(n));
  const responded = Notifications.addNotificationResponseReceivedListener((r) => onRespond?.(r));
  return () => {
    received.remove();
    responded.remove();
  };
}
