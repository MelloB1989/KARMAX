// Location sharing: expo-location in the background, filtered and batched by
// LocationQueue (location-queue.ts), sent to the daemon with this phone's
// own token. Battery first: balanced accuracy, a distance filter so a phone
// at rest delivers nothing, deferred delivery on iOS, and updates paused
// automatically while stationary.
import { File, Paths } from 'expo-file-system';
import * as Location from 'expo-location';
import * as SecureStore from 'expo-secure-store';
import * as TaskManager from 'expo-task-manager';
import { create } from 'zustand';

import { postLocations } from '@/lib/api';
import { DEFAULT_QUEUE_OPTIONS, LocationQueue, type LocationPoint, type QueueStorage } from '@/lib/location-queue';
import { connectionForBackground, onUnpair, useConnection } from '@/stores/connection';

export const LOCATION_TASK = 'karmax-location';
const ENABLED_KEY = 'karmax.location.enabled';
const INTERVAL_KEY = 'karmax.location.intervalMin';
export const INTERVAL_CHOICES = [5, 15, 30, 60];

// The queue lives in the caches directory: never in an iCloud or Android
// backup. The OS may clear it under storage pressure, which loses points
// waiting for a connection, never anything else.
const queueFile = () => new File(Paths.cache, 'location-queue.json');

const fileStorage: QueueStorage = {
  async load() {
    const f = queueFile();
    return f.exists ? f.text() : null;
  },
  async save(json: string) {
    const f = queueFile();
    if (!f.exists) f.create();
    f.write(json);
  },
  async remove() {
    const f = queueFile();
    if (f.exists) f.delete();
  },
};

export const locationQueue = new LocationQueue(fileStorage, DEFAULT_QUEUE_OPTIONS);

export type LocationPermission = 'unknown' | 'always' | 'foreground-only' | 'denied' | 'undetermined';

// useLocationState is what the settings screen shows.
export const useLocationState = create<{
  enabled: boolean;
  intervalMin: number;
  permission: LocationPermission;
  lastSentAt: string | null;
  lastSentPoint: LocationPoint | null;
  queued: number;
  error: string | null;
  patch: (p: Partial<{ enabled: boolean; intervalMin: number; permission: LocationPermission; error: string | null }>) => void;
}>((set) => ({
  enabled: false,
  intervalMin: DEFAULT_QUEUE_OPTIONS.intervalMin,
  permission: 'unknown',
  lastSentAt: null,
  lastSentPoint: null,
  queued: 0,
  error: null,
  patch: (p) => set(p),
}));

async function refreshQueueState() {
  const s = await locationQueue.snapshot();
  useLocationState.setState({ lastSentAt: s.lastSentAt, lastSentPoint: s.lastSentPoint, queued: s.pending.length });
}

// flushLocations sends what is queued if it is due (not inside a backoff).
export async function flushLocations(force = false): Promise<number> {
  if (!force && !(await locationQueue.dueForFlush())) return 0;
  const conn = await connectionForBackground();
  if (!conn) return 0;
  const sent = await locationQueue.flush(conn.deviceId, async (batch) => {
    await postLocations(conn.baseUrl, conn.token, batch);
  });
  await refreshQueueState();
  return sent;
}

// The background task: the OS hands over a batch of fixes, possibly with
// the app otherwise not running.
TaskManager.defineTask<{ locations: Location.LocationObject[] }>(LOCATION_TASK, async ({ data, error }) => {
  if (error || !data?.locations?.length) return;
  await loadSettings();
  // Not paired (unpaired or revoked while the OS kept delivering): stop,
  // and keep nothing.
  await useConnection.getState().hydrate();
  const { deviceId, token } = useConnection.getState();
  if (!deviceId || !token) {
    await stopLocationSharing().catch(() => {});
    await locationQueue.clear();
    return;
  }
  await locationQueue.claim(deviceId);
  const points: LocationPoint[] = data.locations.map((l) => ({
    lat: l.coords.latitude,
    lon: l.coords.longitude,
    accuracy_m: Math.max(0, l.coords.accuracy ?? 0),
    at: new Date(l.timestamp).toISOString(),
  }));
  const kept = await locationQueue.add(points);
  if (kept) await flushLocations().catch(() => 0);
  await refreshQueueState();
});

let settingsLoaded = false;
async function loadSettings() {
  if (settingsLoaded) return;
  settingsLoaded = true;
  const [enabled, interval] = await Promise.all([
    SecureStore.getItemAsync(ENABLED_KEY),
    SecureStore.getItemAsync(INTERVAL_KEY),
  ]);
  const intervalMin = Number(interval) || DEFAULT_QUEUE_OPTIONS.intervalMin;
  locationQueue.setOptions({ intervalMin, minGapMs: Math.min(2, intervalMin) * 60_000 });
  useLocationState.setState({ enabled: enabled === '1', intervalMin });
}

// readPermission maps the OS answers onto what the settings screen says.
export async function readPermission(): Promise<LocationPermission> {
  try {
    const fg = await Location.getForegroundPermissionsAsync();
    if (fg.status === 'undetermined') return 'undetermined';
    if (fg.status !== 'granted') return 'denied';
    const bg = await Location.getBackgroundPermissionsAsync();
    return bg.status === 'granted' ? 'always' : 'foreground-only';
  } catch {
    return 'unknown';
  }
}

function updateOptions(intervalMin: number): Location.LocationTaskOptions {
  return {
    accuracy: Location.Accuracy.Balanced,
    // Nothing is delivered until the phone moves this far: at rest it is quiet.
    distanceInterval: 100,
    // iOS: hold fixes and deliver them together, waking the app less.
    deferredUpdatesInterval: intervalMin * 60_000,
    deferredUpdatesDistance: DEFAULT_QUEUE_OPTIONS.significantM,
    pausesUpdatesAutomatically: true,
    activityType: Location.ActivityType.Other,
    showsBackgroundLocationIndicator: false,
    // Android needs a foreground service to keep receiving fixes in the background.
    foregroundService: {
      notificationTitle: 'KARMAX knows where you are',
      notificationBody: 'Sharing your location with your own KARMAX server.',
      killServiceOnDestroy: false,
    },
  };
}

// startLocationSharing asks for "Always" permission (foreground first, as the
// OS requires) and starts background updates. Returns the permission state.
export async function startLocationSharing(): Promise<LocationPermission> {
  await loadSettings();
  const { deviceId } = useConnection.getState();
  if (!deviceId) throw new Error('Pair this phone first.');
  await locationQueue.claim(deviceId);
  const fg = await Location.requestForegroundPermissionsAsync();
  if (fg.status !== 'granted') {
    useLocationState.getState().patch({ permission: 'denied', enabled: false });
    return 'denied';
  }
  const bg = await Location.requestBackgroundPermissionsAsync();
  const permission: LocationPermission = bg.status === 'granted' ? 'always' : 'foreground-only';
  if (permission !== 'always') {
    useLocationState.getState().patch({
      permission,
      enabled: false,
      error: 'Allow location "Always" in Settings so KARMAX can follow you in the background.',
    });
    return permission;
  }
  const { intervalMin } = useLocationState.getState();
  await Location.startLocationUpdatesAsync(LOCATION_TASK, updateOptions(intervalMin));
  await SecureStore.setItemAsync(ENABLED_KEY, '1', { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY });
  useLocationState.getState().patch({ permission, enabled: true, error: null });

  // Send a first point now rather than waiting for the phone to move.
  try {
    const here = await Location.getCurrentPositionAsync({ accuracy: Location.Accuracy.Balanced });
    await locationQueue.add([
      {
        lat: here.coords.latitude,
        lon: here.coords.longitude,
        accuracy_m: Math.max(0, here.coords.accuracy ?? 0),
        at: new Date(here.timestamp).toISOString(),
      },
    ]);
    await flushLocations(true);
  } catch {
    // no fix yet; the background task will send one
  }
  return permission;
}

export async function stopLocationSharing(): Promise<void> {
  if (await Location.hasStartedLocationUpdatesAsync(LOCATION_TASK).catch(() => false)) {
    await Location.stopLocationUpdatesAsync(LOCATION_TASK);
  }
  await SecureStore.setItemAsync(ENABLED_KEY, '0', { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY });
  useLocationState.getState().patch({ enabled: false });
}

// setIntervalMin changes "at least every N minutes while moving" and
// restarts updates with it if sharing is on.
export async function setIntervalMin(intervalMin: number): Promise<void> {
  await SecureStore.setItemAsync(INTERVAL_KEY, String(intervalMin), { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY });
  locationQueue.setOptions({ intervalMin, minGapMs: Math.min(2, intervalMin) * 60_000 });
  useLocationState.getState().patch({ intervalMin });
  if (useLocationState.getState().enabled && (await Location.hasStartedLocationUpdatesAsync(LOCATION_TASK).catch(() => false))) {
    await Location.startLocationUpdatesAsync(LOCATION_TASK, updateOptions(intervalMin));
  }
}

// initLocation runs at launch: loads settings and the queue, reads the
// permission, resumes updates if sharing was on (the OS may have dropped
// them), and sends anything left queued.
// On unpair or a verified revoke: stop updates and delete what is queued.
onUnpair(async () => {
  await stopLocationSharing().catch(() => {});
  await locationQueue.clear();
  await refreshQueueState();
});

export async function initLocation(): Promise<void> {
  await loadSettings();
  if (!useConnection.getState().deviceId) {
    // Not paired: make sure nothing is collecting.
    if (await Location.hasStartedLocationUpdatesAsync(LOCATION_TASK).catch(() => false)) {
      await Location.stopLocationUpdatesAsync(LOCATION_TASK).catch(() => {});
    }
    await locationQueue.clear();
  }
  const permission = await readPermission();
  useLocationState.getState().patch({ permission });
  await refreshQueueState();
  const { enabled, intervalMin } = useLocationState.getState();
  if (enabled && permission === 'always' && useConnection.getState().deviceId) {
    const started = await Location.hasStartedLocationUpdatesAsync(LOCATION_TASK).catch(() => false);
    if (!started) await Location.startLocationUpdatesAsync(LOCATION_TASK, updateOptions(intervalMin)).catch(() => {});
  }
  await flushLocations().catch(() => 0);
}
