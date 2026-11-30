import * as SecureStore from 'expo-secure-store';
import { Platform } from 'react-native';
import { create } from 'zustand';

import { ApiError, fetchDeviceMe, fetchHello, fetchPairChallenge, pairDevice, ping } from '@/lib/api';
import { checkHello, checkPairChallenge, newNonce } from '@/lib/identity';
import { orderCandidates, orderPairedCandidates, resolveReachable, type PairLink } from '@/lib/urls';

const URL_KEY = 'karmax.baseUrl'; // the URL that last proved itself
const URLS_KEY = 'karmax.urls'; // the daemon's addresses, as it told this phone after proving itself
const TOKEN_KEY = 'karmax.token';
const DEVICE_KEY = 'karmax.deviceName';
const DEVICE_ID_KEY = 'karmax.deviceId';
const SERVER_KEY = 'karmax.serverKey'; // checks the daemon's proofs (lib/identity.ts)
const LAST_SYNC_KEY = 'karmax.lastSyncAt';

// Readable after the first unlock since boot, so a background location or
// sync wake with the phone locked still works — and THIS_DEVICE_ONLY, so the
// token and server key never travel in a backup to another phone.
const KEYCHAIN = { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY };

// A paired phone's token starts with this (see the daemon's
// store.DeviceTokenPrefix). Anything else is the operator's full-scope
// KARMAX_API_TOKEN from before pairing existed, which this app no longer
// holds; 'open' is the placeholder for a daemon running without auth.
const DEVICE_TOKEN_PREFIX = 'kmxd_';

// Where an UNPAIRED phone looks, to show whether a daemon is around and to
// pair by typed code. Nothing secret goes to them unchecked: a pairing code
// is sent only to a host that proved it holds that code.
export const DEFAULT_CANDIDATES = [
  'http://localhost:9091', // simulator / same host
  'http://karmax.local:9091', // mDNS (same network)
];

export type ConnStatus = 'unknown' | 'connecting' | 'connected' | 'error' | 'unpaired';

// unpairHooks run on unpair or a verified revoke: location sharing stops and
// its queue is deleted (lib/location.ts registers itself here, so this store
// does not import it and there is no import cycle).
const unpairHooks: (() => Promise<void>)[] = [];
export function onUnpair(fn: () => Promise<void>) {
  unpairHooks.push(fn);
}

type ConnectionState = {
  baseUrl: string | null;
  urls: string[];
  token: string;
  deviceId: string | null;
  serverKey: string | null;
  deviceName: string | null;
  agent: string | null;
  chat: boolean;
  status: ConnStatus;
  lastError: string | null;
  lastSyncAt: string | null;
  hydrated: boolean;
  // A pairing link the app was opened with, waiting for the person to
  // confirm it on the config screen. Never acted on by itself.
  pendingPair: PairLink | null;
  requestPair: (link: PairLink) => void;
  dismissPair: () => void;
  hydrate: () => Promise<void>;
  init: () => Promise<void>;
  detect: () => Promise<boolean>;
  pair: (code: string, urls: string[], name?: string) => Promise<void>;
  addUrl: (url: string) => Promise<void>;
  unpair: (reason?: string) => Promise<void>;
  markSynced: () => Promise<void>;
};

let hydrating: Promise<void> | null = null;

export const useConnection = create<ConnectionState>((set, get) => ({
  baseUrl: null,
  urls: [],
  token: '',
  deviceId: null,
  serverKey: null,
  deviceName: null,
  agent: null,
  chat: true,
  status: 'unknown',
  lastError: null,
  lastSyncAt: null,
  hydrated: false,
  pendingPair: null,
  requestPair: (link) => set({ pendingPair: link }),
  dismissPair: () => set({ pendingPair: null }),

  // hydrate loads what is saved, once. Background tasks call it too: the OS
  // can launch the app straight into a task with no screen ever mounted.
  hydrate: () => {
    if (get().hydrated) return Promise.resolve();
    hydrating ??= (async () => {
      const [savedUrl, savedUrls, savedToken, deviceName, deviceId, serverKey, lastSyncAt] = await Promise.all([
        SecureStore.getItemAsync(URL_KEY),
        SecureStore.getItemAsync(URLS_KEY),
        SecureStore.getItemAsync(TOKEN_KEY),
        SecureStore.getItemAsync(DEVICE_KEY),
        SecureStore.getItemAsync(DEVICE_ID_KEY),
        SecureStore.getItemAsync(SERVER_KEY),
        SecureStore.getItemAsync(LAST_SYNC_KEY),
      ]);
      let token = savedToken ?? '';
      // The old full-scope token, or a device token from before the daemon
      // could prove itself (no server key): drop it. The phone pairs again.
      if (token && token !== 'open' && (!token.startsWith(DEVICE_TOKEN_PREFIX) || !serverKey || !deviceId)) {
        token = '';
        await SecureStore.deleteItemAsync(TOKEN_KEY);
      }
      let urls: string[] = [];
      try {
        urls = savedUrls ? (JSON.parse(savedUrls) as string[]) : [];
      } catch {
        urls = [];
      }
      set({ baseUrl: savedUrl ?? null, urls, token, deviceName, deviceId, serverKey, lastSyncAt, hydrated: true });
    })();
    return hydrating;
  },

  init: async () => {
    await get().hydrate();
    await get().detect();
  },

  // detect finds the daemon. A paired phone tries its paired addresses in
  // the order of orderPairedCandidates and takes the first that PROVES it is
  // the daemon this phone paired with; only then does the token go to it, its
  // address list get believed, or a 401 from it count as being unpaired.
  detect: async () => {
    await get().hydrate();
    set({ status: 'connecting', lastError: null });
    const { baseUrl, urls, token, deviceId, serverKey } = get();

    if (!token || token === 'open' || !deviceId || !serverKey) {
      // Not paired: look around, but send nothing.
      const hit = await resolveReachable(orderCandidates([...urls, ...DEFAULT_CANDIDATES], baseUrl), (u) => ping(u));
      if (hit && hit.result.auth === false) {
        // A daemon running without auth needs no pairing.
        set({ baseUrl: hit.url, agent: hit.result.agent ?? null, token: 'open', status: 'connected' });
        return true;
      }
      set({ baseUrl: hit?.url ?? null, agent: hit?.result.agent ?? null, status: 'unpaired' });
      return false;
    }

    let nonce: string;
    try {
      nonce = newNonce();
    } catch (e) {
      set({ status: 'error', lastError: (e as Error).message });
      return false;
    }
    const hit = await resolveReachable(orderPairedCandidates(urls, baseUrl), async (u) => {
      const proof = await fetchHello(u, deviceId, nonce);
      return checkHello(serverKey, deviceId, nonce, proof) ? true : null;
    });
    if (!hit) {
      set({ status: 'error', lastError: 'no address proved to be your KARMAX' });
      return false;
    }
    set({ baseUrl: hit.url });
    await SecureStore.setItemAsync(URL_KEY, hit.url, KEYCHAIN);

    try {
      const me = await fetchDeviceMe(hit.url, token);
      if (me.urls.length) await saveUrls(set, me.urls);
      set({ deviceName: me.device?.name ?? get().deviceName, chat: me.chat ?? true });
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        // From the verified daemon: this phone was revoked.
        await get().unpair('this phone was unpaired on the daemon — pair it again');
        return false;
      }
      // 503 (the daemon's store), a timeout: still paired, try again later.
      set({ status: 'error', lastError: (e as Error).message });
      return false;
    }
    set({ status: 'connected' });
    return true;
  },

  // pair trades a one-time code for this phone's token. It runs only from
  // the config screen, after the person has seen the hosts and confirmed,
  // and only while unpaired. The code goes only to a host that first proves
  // it holds that code; the token, server key and addresses come back from
  // that host.
  pair: async (code, urls, name) => {
    await get().hydrate();
    const st = get();
    if (st.token && st.token !== 'open') {
      throw new Error('This phone is already paired. Unpair it first.');
    }
    set({ status: 'connecting', lastError: null, pendingPair: null });
    const nonce = newNonce();
    const candidates = orderCandidates(urls.length ? urls : DEFAULT_CANDIDATES);
    const hit = await resolveReachable(candidates, async (u) => {
      const proofs = await fetchPairChallenge(u, nonce);
      return checkPairChallenge(code, nonce, proofs) ? true : null;
    });
    if (!hit) {
      const msg = 'No address proved it holds this pairing code (expired, mistyped, or not your KARMAX).';
      set({ status: 'unpaired', lastError: msg });
      throw new Error(msg);
    }
    const deviceName = name?.trim() || defaultDeviceName();
    let res;
    try {
      res = await pairDevice(hit.url, code, deviceName, Platform.OS);
    } catch (e) {
      set({ status: 'unpaired', lastError: (e as Error).message });
      throw e;
    }
    await Promise.all([
      SecureStore.setItemAsync(TOKEN_KEY, res.token, KEYCHAIN),
      SecureStore.setItemAsync(SERVER_KEY, res.server_key, KEYCHAIN),
      SecureStore.setItemAsync(DEVICE_ID_KEY, res.device.id, KEYCHAIN),
      SecureStore.setItemAsync(URL_KEY, hit.url, KEYCHAIN),
      SecureStore.setItemAsync(DEVICE_KEY, res.device.name, KEYCHAIN),
    ]);
    set({
      token: res.token,
      serverKey: res.server_key,
      deviceId: res.device.id,
      baseUrl: hit.url,
      deviceName: res.device.name,
      chat: res.chat ?? true,
    });
    await saveUrls(set, [hit.url, ...res.urls]);
    await get().detect();
  },

  // addUrl puts a typed address in the list. It is used only once it proves
  // itself like any other.
  addUrl: async (url) => {
    await saveUrls(set, [url, ...get().urls]);
    await get().detect();
  },

  // unpair forgets the pairing on this phone: token, server key, addresses,
  // and — through the hooks — location sharing and its queued points.
  unpair: async (reason) => {
    for (const hook of unpairHooks) {
      await hook().catch(() => {});
    }
    await Promise.all(
      [TOKEN_KEY, SERVER_KEY, DEVICE_ID_KEY, DEVICE_KEY, URLS_KEY, URL_KEY].map((k) => SecureStore.deleteItemAsync(k)),
    );
    set({
      token: '',
      serverKey: null,
      deviceId: null,
      deviceName: null,
      urls: [],
      baseUrl: null,
      status: 'unpaired',
      lastError: reason ?? null,
    });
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
// with the daemon re-proved when this JS context has not done so yet.
export async function connectionForBackground(): Promise<{ baseUrl: string; token: string; deviceId: string } | null> {
  await useConnection.getState().hydrate();
  if (useConnection.getState().status !== 'connected') await useConnection.getState().detect();
  const { baseUrl, token, deviceId, status } = useConnection.getState();
  if (status !== 'connected' || !baseUrl || !token || !deviceId) return null;
  return { baseUrl, token, deviceId };
}
