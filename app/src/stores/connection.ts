import * as SecureStore from 'expo-secure-store';
import { Platform } from 'react-native';
import { create } from 'zustand';

import { ApiError, fetchDeviceMe, pairDevice, ping } from '@/lib/api';
import { orderCandidates, resolveReachable, type PairLink } from '@/lib/urls';

const URL_KEY = 'karmax.baseUrl'; // the URL that last worked
const URLS_KEY = 'karmax.urls'; // every URL the pairing (or /api/device/me) gave, in order
const TOKEN_KEY = 'karmax.token';
const DEVICE_KEY = 'karmax.deviceName';
const LAST_SYNC_KEY = 'karmax.lastSyncAt';

// Readable after the first unlock since boot, so a background location or
// sync wake with the phone locked can still find the daemon and its token.
const KEYCHAIN = { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK };

// A paired phone's token starts with this (see the daemon's
// store.DeviceTokenPrefix). Anything else is the operator's full-scope
// KARMAX_API_TOKEN from before pairing existed, which this app no longer
// holds; 'open' is the placeholder for a daemon running without auth.
const DEVICE_TOKEN_PREFIX = 'kmxd_';

// Tried when nothing better is known — before the phone is paired, or when
// every paired address fails. Pairing adds the LAN, tailnet and MagicDNS ones.
export const DEFAULT_CANDIDATES = [
  'http://localhost:9091', // simulator / same host
  'http://karmax.local:9091', // mDNS (same network)
];

export type ConnStatus = 'unknown' | 'connecting' | 'connected' | 'error' | 'unpaired';

type ConnectionState = {
  baseUrl: string | null;
  urls: string[];
  token: string;
  deviceName: string | null;
  agent: string | null;
  status: ConnStatus;
  lastError: string | null;
  lastSyncAt: string | null;
  hydrated: boolean;
  // A pairing link the app was opened with, waiting for AppBootstrap.
  pendingPair: PairLink | null;
  requestPair: (link: PairLink) => void;
  hydrate: () => Promise<void>;
  init: () => Promise<void>;
  detect: () => Promise<boolean>;
  pair: (code: string, urls: string[], name?: string) => Promise<void>;
  addUrl: (url: string) => Promise<void>;
  unpair: () => Promise<void>;
  markSynced: () => Promise<void>;
};

let hydrating: Promise<void> | null = null;

export const useConnection = create<ConnectionState>((set, get) => ({
  baseUrl: null,
  urls: [],
  token: '',
  deviceName: null,
  agent: null,
  status: 'unknown',
  lastError: null,
  lastSyncAt: null,
  hydrated: false,
  pendingPair: null,
  requestPair: (link) => set({ pendingPair: link }),

  // hydrate loads what is saved, once. Background tasks call it too: the OS
  // can launch the app straight into a task with no screen ever mounted.
  hydrate: () => {
    if (get().hydrated) return Promise.resolve();
    hydrating ??= (async () => {
      const [savedUrl, savedUrls, savedToken, deviceName, lastSyncAt] = await Promise.all([
        SecureStore.getItemAsync(URL_KEY),
        SecureStore.getItemAsync(URLS_KEY),
        SecureStore.getItemAsync(TOKEN_KEY),
        SecureStore.getItemAsync(DEVICE_KEY),
        SecureStore.getItemAsync(LAST_SYNC_KEY),
      ]);
      let token = savedToken ?? '';
      if (token && token !== 'open' && !token.startsWith(DEVICE_TOKEN_PREFIX)) {
        // The old full-scope token: drop it. The phone pairs instead.
        token = '';
        await SecureStore.deleteItemAsync(TOKEN_KEY);
      }
      let urls: string[] = [];
      try {
        urls = savedUrls ? (JSON.parse(savedUrls) as string[]) : [];
      } catch {
        urls = [];
      }
      set({ baseUrl: savedUrl ?? null, urls, token, deviceName, lastSyncAt, hydrated: true });
    })();
    return hydrating;
  },

  init: async () => {
    await get().hydrate();
    await get().detect();
  },

  // detect tries the URL that last worked, then the paired URLs in order,
  // then the defaults — one at a time, so the preferred route wins — and
  // with a device token also refreshes the address list and notices a
  // revoked token.
  detect: async () => {
    await get().hydrate();
    set({ status: 'connecting', lastError: null });
    const { baseUrl, urls } = get();
    const hit = await resolveReachable(orderCandidates([...urls, ...DEFAULT_CANDIDATES], baseUrl), (u) => ping(u));
    if (!hit) {
      set({ status: 'error', lastError: 'no address answered' });
      return false;
    }

    let token = get().token;
    // A daemon without auth needs no pairing; the placeholder keeps the
    // token-gated screens enabled. It ignores the header.
    if (hit.result.auth === false && !token) token = 'open';
    set({ baseUrl: hit.url, agent: hit.result.agent ?? null, token });
    await SecureStore.setItemAsync(URL_KEY, hit.url, KEYCHAIN);

    if (!token) {
      set({ status: 'unpaired' });
      return false;
    }
    if (token.startsWith(DEVICE_TOKEN_PREFIX)) {
      try {
        const me = await fetchDeviceMe(hit.url, token);
        if (me.urls.length) await saveUrls(set, me.urls);
        if (me.device?.name) set({ deviceName: me.device.name });
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) {
          // Revoked (or the daemon's store was reset): pair again.
          await SecureStore.deleteItemAsync(TOKEN_KEY);
          set({ token: '', status: 'unpaired', lastError: 'this phone was unpaired — pair it again' });
          return false;
        }
      }
    }
    set({ status: 'connected' });
    return true;
  },

  // pair finds the daemon among the URLs the pairing link carried (or
  // the saved/default ones when the code was typed) and trades the code for
  // this phone's token.
  pair: async (code, urls, name) => {
    await get().hydrate();
    set({ status: 'connecting', lastError: null });
    const candidates = orderCandidates([...urls, ...get().urls, ...DEFAULT_CANDIDATES], get().baseUrl);
    const hit = await resolveReachable(candidates, (u) => ping(u));
    if (!hit) {
      set({ status: 'error', lastError: 'could not reach KARMAX at any address' });
      throw new Error('Could not reach KARMAX. Are you on the same network or the tailnet?');
    }
    const deviceName = name?.trim() || defaultDeviceName();
    let res;
    try {
      res = await pairDevice(hit.url, code, deviceName, Platform.OS);
    } catch (e) {
      set({ status: 'unpaired', lastError: (e as Error).message });
      throw e;
    }
    await SecureStore.setItemAsync(TOKEN_KEY, res.token, KEYCHAIN);
    await SecureStore.setItemAsync(URL_KEY, hit.url, KEYCHAIN);
    await SecureStore.setItemAsync(DEVICE_KEY, res.device.name, KEYCHAIN);
    set({ token: res.token, baseUrl: hit.url, deviceName: res.device.name });
    await saveUrls(set, res.urls.length ? res.urls : urls);
    await get().detect();
  },

  // addUrl puts a typed address at the front of the list.
  addUrl: async (url) => {
    await saveUrls(set, [url, ...get().urls]);
    set({ baseUrl: null });
    await get().detect();
  },

  unpair: async () => {
    await Promise.all([SecureStore.deleteItemAsync(TOKEN_KEY), SecureStore.deleteItemAsync(DEVICE_KEY)]);
    set({ token: '', deviceName: null, status: 'unpaired' });
  },

  markSynced: async () => {
    const at = new Date().toISOString();
    set({ lastSyncAt: at });
    await SecureStore.setItemAsync(LAST_SYNC_KEY, at, KEYCHAIN);
  },
}));

async function saveUrls(set: (s: Partial<ConnectionState>) => void, urls: string[]) {
  const ordered = orderCandidates(urls);
  set({ urls: ordered });
  await SecureStore.setItemAsync(URLS_KEY, JSON.stringify(ordered), KEYCHAIN);
}

function defaultDeviceName(): string {
  return Platform.OS === 'ios' ? 'iPhone' : Platform.OS === 'android' ? 'Android phone' : 'phone';
}

// connectionForBackground is what a background task uses: hydrated state,
// re-detected only when there is no address yet.
export async function connectionForBackground(): Promise<{ baseUrl: string; token: string } | null> {
  const st = useConnection.getState();
  await st.hydrate();
  let { baseUrl, token } = useConnection.getState();
  if (!token) return null;
  if (!baseUrl || useConnection.getState().status !== 'connected') {
    await useConnection.getState().detect();
    ({ baseUrl, token } = useConnection.getState());
  }
  return baseUrl && token ? { baseUrl, token } : null;
}
