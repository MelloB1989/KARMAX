import { Platform } from 'react-native';
import * as LocalAuthentication from 'expo-local-authentication';
import * as SecureStore from 'expo-secure-store';
import type { Attempt, Pair } from './device-flow';
import { troubleOf, troubleOfError, type LockTrouble } from './lock-trouble';

export type Lock = 'face' | 'passcode' | 'none';

/** What keeping a pair will be like on this phone, as it is set up now. */
export type Guard = {
  lock: Lock;
  /** The phone shows its question when the pair is written, not only when it is read. */
  asksToKeep: boolean;
};

export type Account<Whose> = Whose & {
  /** When one has to sign in again: the end of the refresh token. */
  expiresAt?: string;
  lock: Lock;
};

/** Where the app keeps what is no secret. */
export type Notes = {
  get: (key: string) => unknown;
  set: (key: string, value: object) => void;
  remove: (key: string) => void;
};

export type KeychainOptions<Whose> = {
  /** Before the names of the entries. */
  name: string;
  /** What the phone says when it asks for a face or a passcode. */
  prompt: string;
  notes: Notes;
  /** What was kept about the person, or nothing when it cannot be read any more. */
  readWhose: (kept: object) => Whose | undefined;
};

export type PairRead =
  | { ok: true; pair: Pair }
  /** The person cancelled, or was not recognised. The pair is still there. */
  | { ok: false; why: 'locked'; trouble: LockTrouble }
  /** Never there, or made unreadable by a new face, or by a passcode switched off. */
  | { ok: false; why: 'gone' };

/**
 * The pair of tokens, in the keychain and nowhere else. It is ONE entry, so that a
 * new pair replaces the old one at once and one look at a face opens both.
 *
 * What stands before it depends on the phone:
 *   - `face`: Face ID, Touch ID or a fingerprint. The entry is written with
 *     `requireAuthentication`, so the OS itself asks before it hands it out.
 *   - `passcode`: only a passcode. The keychain cannot ask for that, so the app
 *     does, before each read.
 *   - neither: the pair is NOT kept. Anybody who holds the phone could approve.
 *     `sign-in.ts` then has it in memory for one write.
 *
 * What is NOT secret (whose token, for what, until when) is in `notes`, so that a
 * screen can say who is signed in without a prompt.
 */
export function createKeychain<Whose extends object>({
  name,
  prompt,
  notes,
  readWhose,
}: KeychainOptions<Whose>) {
  const TOKEN_KEY = `${name}.token`;
  const ACCOUNT_KEY = `${name}.account`;
  const ATTEMPT_KEY = `${name}.attempt`;

  const optionsFor = (guarded: boolean): SecureStore.SecureStoreOptions => ({
    requireAuthentication: guarded,
    authenticationPrompt: prompt,
    keychainAccessible: guarded
      ? SecureStore.WHEN_UNLOCKED_THIS_DEVICE_ONLY
      : SecureStore.WHEN_PASSCODE_SET_THIS_DEVICE_ONLY,
  });

  function readAccount(): Account<Whose> | undefined {
    const { lock, expiresAt, ...rest } = (notes.get(ACCOUNT_KEY) ?? {}) as Partial<Account<object>>;
    const whose = readWhose(rest);
    if (!whose || (lock !== 'face' && lock !== 'passcode')) return undefined;
    return { ...whose, lock, expiresAt: typeof expiresAt === 'string' ? expiresAt : undefined };
  }

  async function clearToken(): Promise<void> {
    notes.remove(ACCOUNT_KEY);
    // Both kinds: the setting of the phone may have changed since it was written.
    for (const guarded of [true, false]) {
      await SecureStore.deleteItemAsync(TOKEN_KEY, optionsFor(guarded)).catch(() => undefined);
    }
  }

  async function hasPasscode(): Promise<boolean> {
    try {
      const level = await LocalAuthentication.getEnrolledLevelAsync();
      return level !== LocalAuthentication.SecurityLevel.NONE;
    } catch {
      return false;
    }
  }

  async function lockOfPhone(): Promise<Lock> {
    try {
      if (SecureStore.canUseBiometricAuthentication()) return 'face';
    } catch {
      // Then the passcode decides.
    }
    return (await hasPasscode()) ? 'passcode' : 'none';
  }

  /** Android asks for a finger to write such an entry; iOS only to read it. */
  async function guardOfPhone(): Promise<Guard> {
    const lock = await lockOfPhone();
    return { lock, asksToKeep: lock === 'face' && Platform.OS === 'android' };
  }

  const endOf = ({ refreshUntil, accessUntil }: Pair): string | undefined => {
    const end = refreshUntil ?? accessUntil;
    return end === undefined ? undefined : new Date(end).toISOString();
  };

  /** Keeps the pair, unless nothing on this phone would guard it (`lock: 'none'`). */
  async function keepPair(
    pair: Pair,
    whose: Whose,
  ): Promise<Account<Whose>> {
    await clearToken();
    const account: Account<Whose> = { ...whose, expiresAt: endOf(pair), lock: await lockOfPhone() };
    if (account.lock === 'none') return account;
    await write(pair, account);
    notes.set(ACCOUNT_KEY, account);
    return account;
  }

  const write = (pair: Pair, { lock }: Account<Whose>) =>
    SecureStore.setItemAsync(TOKEN_KEY, JSON.stringify(pair), optionsFor(lock === 'face'));

  /** The new pair over the old one. Throws when the phone did not take it. */
  async function replacePair(pair: Pair, account: Account<Whose>): Promise<Account<Whose>> {
    await write(pair, account);
    const next = { ...account, expiresAt: endOf(pair) };
    notes.set(ACCOUNT_KEY, next);
    return next;
  }

  async function readPair({ lock }: Account<Whose>): Promise<PairRead> {
    try {
      if (lock === 'passcode') {
        if (!(await hasPasscode())) return { ok: false, why: 'gone' };
        const answer = await LocalAuthentication.authenticateAsync({ promptMessage: prompt });
        if (!answer.success) return { ok: false, why: 'locked', trouble: troubleOf(answer.error) };
      }
      const token = await SecureStore.getItemAsync(TOKEN_KEY, optionsFor(lock === 'face'));
      const pair = token ? parsePair(token) : undefined;
      return pair ? { ok: true, pair } : { ok: false, why: 'gone' };
    } catch (error) {
      return { ok: false, why: 'locked', trouble: troubleOfError(error) };
    }
  }

  /** An entry of an older version of the app, one pasted token, is not a pair: then one signs in again. */
  function parsePair(text: string): Pair | undefined {
    try {
      const pair = JSON.parse(text) as Partial<Pair> | null;
      return typeof pair?.access === 'string' ? (pair as Pair) : undefined;
    } catch {
      return undefined;
    }
  }

  /**
   * The code of a sign-in under way is worth a token once the person has said yes, so
   * it is in the keychain too. No face: nothing is open yet, and it ends in 15 minutes.
   */
  async function keepAttempt(attempt: Attempt): Promise<void> {
    await SecureStore.setItemAsync(ATTEMPT_KEY, JSON.stringify(attempt), optionsFor(false)).catch(
      () => undefined,
    );
  }

  async function clearAttempt(): Promise<void> {
    await SecureStore.deleteItemAsync(ATTEMPT_KEY, optionsFor(false)).catch(() => undefined);
  }

  async function readAttempt(): Promise<Attempt | undefined> {
    try {
      const text = await SecureStore.getItemAsync(ATTEMPT_KEY, optionsFor(false));
      const attempt = text ? (JSON.parse(text) as Attempt) : undefined;
      return attempt && attempt.until > Date.now() ? attempt : undefined;
    } catch {
      return undefined;
    }
  }

  return {
    readAccount,
    guardOfPhone,
    clearToken,
    keepPair,
    replacePair,
    readPair,
    keepAttempt,
    clearAttempt,
    readAttempt,
  };
}

export type Keychain<Whose extends object> = ReturnType<typeof createKeychain<Whose>>;
