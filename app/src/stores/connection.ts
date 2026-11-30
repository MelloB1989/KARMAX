import * as SecureStore from 'expo-secure-store';
import { Platform } from 'react-native';
import { create } from 'zustand';

import { ApiError, fetchDeviceMe, fetchPairChallenge, pairWithCode, pairWithSecret, ping, ResponseUnverified } from '@/lib/api';
import { newNonce } from '@/lib/random';
import { decodeCred, encodeCred, pairKeyFromCode, pairKeyFromSecret, phoneProof, serverProof, unsealPairing } from '@/lib/signing';
import { isPrivateUrl, isTypedCodeUrl, orderCandidates, orderPairedCandidates, type PairLink } from '@/lib/urls';

const URL_KEY = 'karmax.baseUrl'; // the URL that last answered signed
const URLS_KEY = 'karmax.urls'; // the daemon's addresses, as it told this phone in a signed answer
const TOKEN_KEY = 'karmax.token'; // the device credential (kmxs:<id>:<key>), or 'open'
const DEVICE_KEY = 'karmax.deviceName';
const LAST_SYNC_KEY = 'karmax.lastSyncAt';
// Whether the daemon requires private transport (tailnet or https), as it
// last said in a signed answer. Unknown counts as yes.
const PRIVATE_KEY = 'karmax.privateOnly';
// Left behind by earlier builds; deleted on sight.
const OLD_KEYS = ['karmax.deviceId', 'karmax.serverKey'];

// Readable after the first unlock since boot, so a background location or
// sync wake with the phone locked still works — and THIS_DEVICE_ONLY, so the
// device key never travels in a backup to another phone.
const KEYCHAIN = { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY };

// Where an UNPAIRED phone looks, to show whether a daemon is around. Nothing
// secret goes to them: a QR pairing proves the daemon before anything is
// sent, and a typed code goes only to a protected address (isProtectedUrl).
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
  // token is the device credential (signing.ts encodeCred) or 'open' for a
  // daemon without auth; the API layer signs with it, never sends it.
  token: string;
  deviceId: string | null;
  deviceName: string | null;
  agent: string | null;
  chat: boolean;
  privateOnly: boolean;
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
  pair: (link: PairLink, name?: string) => Promise<void>;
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
  deviceName: null,
  agent: null,
  chat: true,
  privateOnly: true,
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
      const [savedUrl, savedUrls, savedToken, deviceName, lastSyncAt, savedPrivate] = await Promise.all([
        SecureStore.getItemAsync(URL_KEY),
        SecureStore.getItemAsync(URLS_KEY),
        SecureStore.getItemAsync(TOKEN_KEY),
        SecureStore.getItemAsync(DEVICE_KEY),
        SecureStore.getItemAsync(LAST_SYNC_KEY),
        SecureStore.getItemAsync(PRIVATE_KEY),
      ]);
      await Promise.all(OLD_KEYS.map((k) => SecureStore.deleteItemAsync(k).catch(() => {})));
      let token = savedToken ?? '';
      const cred = decodeCred(token);
      // Anything but a device credential — the old full-scope token, an old
      // bearer device token — is dropped. The phone pairs again.
      if (token && token !== 'open' && !cred) {
        token = '';
        await SecureStore.deleteItemAsync(TOKEN_KEY);
      }
      let urls: string[] = [];
      try {
        urls = savedUrls ? (JSON.parse(savedUrls) as string[]) : [];
      } catch {
        urls = [];
      }
      set({
        baseUrl: savedUrl ?? null,
        urls,
        token,
        deviceId: cred?.id ?? null,
        deviceName,
        lastSyncAt,
        privateOnly: savedPrivate !== '0',
        hydrated: true,
      });
    })();
    return hydrating;
  },

  init: async () => {
    await get().hydrate();
    await get().detect();
  },

  // detect finds the daemon. A paired phone tries its paired addresses in
  // the order of orderPairedCandidates with a signed request and takes the
  // first whose answer is signed by its daemon. Only a signed answer is
  // believed: its urls list, and a 401 meaning this phone was revoked.
  detect: async () => {
    await get().hydrate();
    set({ status: 'connecting', lastError: null });
    const { baseUrl, urls, token } = get();

    if (!decodeCred(token)) {
      // Not paired: look around, but send nothing.
      for (const u of orderCandidates([...urls, ...DEFAULT_CANDIDATES], baseUrl)) {
        const p = await ping(u);
        if (!p) continue;
        if (p.auth === false) {
          set({ baseUrl: u, agent: p.agent ?? null, token: 'open', status: 'connected' });
          return true;
        }
        set({ baseUrl: u, agent: p.agent ?? null, status: 'unpaired' });
        return false;
      }
      set({ baseUrl: null, status: token === 'open' ? 'error' : 'unpaired' });
      return false;
    }

    for (const u of orderPairedCandidates(urls, baseUrl, get().privateOnly)) {
      try {
        const me = await withTimeout(fetchDeviceMe(u, token), 4000);
        set({ baseUrl: u, chat: me.chat ?? true, privateOnly: me.private, deviceName: me.device?.name ?? get().deviceName });
        await SecureStore.setItemAsync(PRIVATE_KEY, me.private ? '1' : '0', KEYCHAIN);
        await SecureStore.setItemAsync(URL_KEY, u, KEYCHAIN);
        if (me.urls.length) await saveUrls(set, me.urls);
        set({ status: 'connected' });
        return true;
      } catch (e) {
        if (e instanceof ApiError && e.status === 401) {
          // Signed by the daemon (apiFetch verified it): revoked.
          await get().unpair('this phone was unpaired on the daemon — pair it again');
          return false;
        }
        if (e instanceof ApiError && e.status === 503) {
          // The daemon, signed, but its store is down: still paired.
          set({ baseUrl: u, status: 'error', lastError: e.message });
          return false;
        }
        // Unreachable, unsigned (not our daemon: ResponseUnverified), timed
        // out: try the next address.
        if (e instanceof ResponseUnverified) continue;
      }
    }
    set({
      status: 'error',
      lastError: get().privateOnly
        ? 'no tailnet or https address answered as your KARMAX (is Tailscale on?)'
        : 'no address answered as your KARMAX',
    });
    return false;
  },

  // pair runs only from the config screen, after the person has seen the
  // addresses and confirmed, and only while unpaired.
  //  - A QR link: each address is asked to prove it holds the pairing
  //    secret (with a fresh server nonce); the phone proves it back and gets
  //    its device key sealed under the secret. Nothing usable crosses the
  //    wire, whoever answers.
  //  - A typed code: sent only to a protected address (https, tailnet, this
  //    device), which the daemon also insists on.
  pair: async (link, name) => {
    await get().hydrate();
    if (decodeCred(get().token)) throw new Error('This phone is already paired. Unpair it first.');
    set({ status: 'connecting', lastError: null, pendingPair: null });
    const deviceName = name?.trim() || defaultDeviceName();
    const nonce = newNonce();
    const fail = (msg: string): never => {
      set({ status: 'unpaired', lastError: msg });
      throw new Error(msg);
    };

    let cred: { id: string; key: string } | null = null;
    let answer: Awaited<ReturnType<typeof pairWithSecret>> | null = null;
    let used = '';
    if (link.kind === 'link') {
      const pairKey = pairKeyFromSecret(link.secret);
      // While the daemon requires private transport, pair only over it.
      for (const u of orderCandidates(link.urls).filter((x) => !link.privateOnly || isPrivateUrl(x))) {
        const ch = await fetchPairChallenge(u, link.pairId, nonce);
        if (!ch || ch.proof !== serverProof(pairKey, link.pairId, nonce, ch.server_nonce)) continue;
        try {
          answer = await pairWithSecret(u, {
            p: link.pairId,
            nonce,
            server_nonce: ch.server_nonce,
            proof: phoneProof(pairKey, link.pairId, nonce, ch.server_nonce, deviceName, Platform.OS),
            name: deviceName,
            platform: Platform.OS,
          });
          cred = unsealPairing(pairKey, link.pairId, nonce, answer);
          used = u;
          break;
        } catch (e) {
          fail((e as Error).message);
        }
      }
      if (!cred) fail('No address proved it holds this pairing (expired, already used, or not your KARMAX).');
    } else {
      const targets = orderCandidates(link.urls).filter(isTypedCodeUrl);
      if (!targets.length) {
        fail('A typed code goes only to an https address (or scan the QR code). Add the address.');
      }
      const pairKey = pairKeyFromCode(link.code);
      for (const u of targets) {
        try {
          answer = await pairWithCode(u, { code: link.code, nonce, name: deviceName, platform: Platform.OS });
          cred = unsealPairing(pairKey, 'code', nonce, answer);
          used = u;
          break;
        } catch (e) {
          if (e instanceof ApiError && e.status > 0) fail(e.message);
          // unreachable: try the next
        }
      }
      if (!cred) fail('Could not reach KARMAX at that address.');
    }

    const token = encodeCred(cred!);
    await Promise.all([
      SecureStore.setItemAsync(TOKEN_KEY, token, KEYCHAIN),
      SecureStore.setItemAsync(URL_KEY, used, KEYCHAIN),
    ]);
    set({
      token,
      deviceId: cred!.id,
      baseUrl: used,
      chat: answer!.chat,
      privateOnly: answer!.private,
      deviceName: answer!.device.name ?? deviceName,
    });
    await SecureStore.setItemAsync(PRIVATE_KEY, answer!.private ? '1' : '0', KEYCHAIN);
    await SecureStore.setItemAsync(DEVICE_KEY, get().deviceName ?? deviceName, KEYCHAIN);
    await saveUrls(set, [used, ...answer!.urls]);
    await get().detect();
  },

  // addUrl puts a typed address in the list. It is used only if it answers
  // signed, like any other.
  addUrl: async (url) => {
    await saveUrls(set, [url, ...get().urls]);
    await get().detect();
  },

  // unpair forgets the pairing on this phone: the device key, addresses,
  // and — through the hooks — location sharing and its queued points.
  unpair: async (reason) => {
    for (const hook of unpairHooks) {
      await hook().catch(() => {});
    }
    await Promise.all([TOKEN_KEY, DEVICE_KEY, URLS_KEY, URL_KEY, PRIVATE_KEY].map((k) => SecureStore.deleteItemAsync(k)));
    set({
      token: '',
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

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  return new Promise((resolve, reject) => {
    const t = setTimeout(() => reject(new Error('timed out')), ms);
    p.then(
      (v) => {
        clearTimeout(t);
        resolve(v);
      },
      (e) => {
        clearTimeout(t);
        reject(e);
      },
    );
  });
}

function defaultDeviceName(): string {
  return Platform.OS === 'ios' ? 'iPhone' : Platform.OS === 'android' ? 'Android phone' : 'phone';
}

// connectionForBackground is what a background task uses: hydrated state,
// with the daemon re-found when this JS context has not done so yet.
export async function connectionForBackground(): Promise<{ baseUrl: string; token: string; deviceId: string } | null> {
  await useConnection.getState().hydrate();
  if (useConnection.getState().status !== 'connected') await useConnection.getState().detect();
  const { baseUrl, token, deviceId, status } = useConnection.getState();
  if (status !== 'connected' || !baseUrl || !token || !deviceId) return null;
  return { baseUrl, token, deviceId };
}
