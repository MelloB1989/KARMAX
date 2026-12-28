import { create } from 'zustand';
import { askForCode, renewPair, waitForPair, type Attempt, type Pair, type SignInProblem } from './device-flow';
import type { Account, Keychain, Lock } from './keychain';
import { troubleOfError, type LockTrouble } from './lock-trouble';

/** `keep`: GitHub has said yes, and the phone has to take it. `save()` goes on from there. */
export type SignInPhase = 'idle' | 'starting' | 'code' | 'checking' | 'keep' | 'error';

/** What a screen has to say before the phone asks, or after it did not take the sign-in. */
export type Keeping = {
  lock: Lock;
  /** The phone will show its own question on `save()`. */
  asks: boolean;
  /** The phone is asked now. */
  saving: boolean;
  /** Why the last try did not keep it. */
  trouble?: LockTrouble;
};

export type SignInState<Whose> = {
  account?: Account<Whose>;
  /** GitHub refused to renew the sign-in, or it is over. Nobody signed out. */
  ended: boolean;
  signIn: {
    phase: SignInPhase;
    code?: string;
    url?: string;
    reason?: string;
    /** What `accept` called its refusal, for a screen that can help with it. */
    refusal?: string;
    keeping?: Keeping;
  };
};

export type SignInOptions<Whose extends object> = {
  /** The public id of the GitHub App; a build may have none. */
  clientId: () => string | undefined;
  keychain: Keychain<Whose>;
  /** Whether this sign-in is good for the app: whose it is, or the sentence why not. */
  accept: (
    pair: Pair,
  ) => Promise<{ ok: true; whose: Whose } | { ok: false; reason: string; refusal?: string }>;
  /** `not-kept`: the sign-in waited too long for `save()` and is forgotten. */
  words: Record<SignInProblem | 'no-client' | 'not-kept', string>;
  /** An access token with less than this left is not handed out. */
  leastLeftMs: number;
};

export type TokenRead =
  | { ok: true; token: string }
  | { ok: false; why: 'signed-out' | 'no-answer' }
  | { ok: false; why: 'locked'; trouble: LockTrouble };

/** A token that ends within the hour is renewed while the keychain is open anyway. */
const RENEW_AHEAD_MS = 60 * 60_000;

/** How long a pair the phone has not taken yet may wait in memory. */
const KEEP_MS = 5 * 60_000;
/** And in the background: long enough to set up a finger in the settings. */
const KEEP_AWAY_MS = 2 * 60_000;

/**
 * Signing in to GitHub and staying so. The state never holds a token: it is what
 * screens read, and what a debugger shows.
 */
export function createSignIn<Whose extends object>({
  clientId,
  keychain,
  accept,
  words,
  leastLeftMs,
}: SignInOptions<Whose>) {
  const useStore = create<SignInState<Whose>>()(() => ({
    account: keychain.readAccount(),
    ended: false,
    signIn: { phase: 'idle' },
  }));
  const set = (state: Partial<SignInState<Whose>>) => useStore.setState(state);
  const fail = (reason: string, refusal?: string) =>
    set({ signIn: { phase: 'error', reason, refusal } });

  /**
   * Everything that reads or writes the keychain, one after the other. GitHub takes a
   * refresh token ONCE: two renewals side by side would end the sign-in.
   */
  let turn: Promise<unknown> = Promise.resolve();
  function inTurn<T>(work: () => Promise<T>): Promise<T> {
    const mine = turn.then(work, work);
    turn = mine.catch(() => undefined);
    return mine;
  }

  /** Counts sign-ins and sign-outs: a renewal that ends after one of them is not kept. */
  let era = 0;
  /** Counts attempts, so that an old one that still waits cannot finish a new one. */
  let attempt = 0;
  /** On a phone without any lock: the token of the next write, in memory only. */
  let once: string | undefined;
  /** A new pair the phone did not take yet. The old one in the keychain is worth nothing any more. */
  let unsaved: Pair | undefined;

  /**
   * A sign-in GitHub has said yes to and the phone has not taken yet. In memory
   * only, and not for long: `save()` can ask again without asking GitHub again.
   */
  let held: { pair: Pair; whose: Whose; until: number; awaySince?: number } | undefined;
  let forgetting: ReturnType<typeof setTimeout> | undefined;
  /** The app is in the background: often the yes comes while GitHub's page is in front. */
  let away = false;

  function hold(next: typeof held): void {
    clearTimeout(forgetting);
    held = next;
    if (next) forgetting = setTimeout(isHeld, KEEP_MS);
  }

  /** Whether it is still there. What waited too long goes, and the screen says so. */
  function isHeld(): boolean {
    if (!held) return false;
    // While the phone is asked, that try decides.
    if (useStore.getState().signIn.keeping?.saving) return true;
    const now = Date.now();
    const { until, awaySince } = held;
    if (now < until && (awaySince === undefined || now - awaySince < KEEP_AWAY_MS)) return true;
    hold(undefined);
    fail(words['not-kept']);
    return false;
  }

  /** Shows what the phone will ask, as it is set up now. */
  async function showKeeping(trouble?: LockTrouble): Promise<void> {
    const mine = held;
    const { lock, asksToKeep } = await keychain.guardOfPhone();
    if (!mine || held !== mine) return;
    set({ signIn: { phase: 'keep', keeping: { lock, asks: asksToKeep, saving: false, trouble } } });
  }

  /**
   * Puts the held sign-in into the keychain. It is the phone alone that is asked
   * here, so it may be called again after every trouble.
   */
  async function save(): Promise<void> {
    const { keeping } = useStore.getState().signIn;
    if (!isHeld() || !held || keeping?.saving) return;
    const mine = held;
    set({
      signIn: { phase: 'keep', keeping: { lock: 'face', asks: false, ...keeping, saving: true } },
    });
    try {
      era += 1;
      const account = await inTurn(async () => {
        const kept = await keychain.keepPair(mine.pair, mine.whose);
        if (held === mine) return kept;
        // Left while the phone was asked: it must not stay.
        await keychain.clearToken();
        return undefined;
      });
      if (!account) return set({ account: undefined });
      once = account.lock === 'none' ? mine.pair.access : undefined;
      unsaved = undefined;
      hold(undefined);
      set({ account, ended: false, signIn: { phase: 'idle' } });
    } catch (error) {
      // Only what kind of trouble it was is passed on, never the keychain's own words.
      if (held !== mine) return;
      await showKeeping(troubleOfError(error));
      isHeld();
    }
  }

  /** The screen of the sign-in is gone: what the phone has not taken is forgotten. */
  function letGo(): void {
    const { phase } = useStore.getState().signIn;
    if (phase === 'keep' || phase === 'checking') cancel();
  }

  /** Resolves with the code as soon as it is there, while the app waits for the yes. */
  async function start(): Promise<{ code: string; url: string } | undefined> {
    if (useStore.getState().signIn.phase === 'starting') return undefined;
    const client = clientId();
    if (!client) {
      fail(words['no-client']);
      return undefined;
    }
    attempt += 1;
    const mine = attempt;
    hold(undefined);

    set({ signIn: { phase: 'starting' } });
    const asked = await askForCode(client);
    if (mine !== attempt) return undefined;
    if ('why' in asked) {
      fail(words[asked.why]);
      return undefined;
    }
    await keychain.keepAttempt(asked);
    if (mine !== attempt) return undefined;
    void follow(client, asked, mine);
    return { code: asked.code, url: asked.url };
  }

  /** Android ends the app when GitHub's page needs the memory. The yes on it still counts. */
  async function resume(): Promise<void> {
    const client = clientId();
    const { account, signIn } = useStore.getState();
    if (!client || account || signIn.phase !== 'idle') return;
    const before = attempt;
    const kept = await keychain.readAttempt();
    if (!kept || before !== attempt) return;
    attempt += 1;
    await follow(client, kept, attempt);
  }

  async function follow(client: string, asked: Attempt, mine: number): Promise<void> {
    const cancelled = () => mine !== attempt;
    set({ signIn: { phase: 'code', code: asked.code, url: asked.url } });
    const answer = await waitForPair(client, asked, cancelled);
    if (!answer || cancelled()) return;
    await keychain.clearAttempt();
    if (cancelled()) return;
    if ('why' in answer) return fail(words[answer.why]);
    set({ signIn: { phase: 'checking' } });
    const accepted = await accept(answer.pair);
    if (cancelled()) return;
    if (!accepted.ok) return fail(accepted.reason, accepted.refusal);
    const now = Date.now();
    hold({
      pair: answer.pair,
      whose: accepted.whose,
      until: now + KEEP_MS,
      awaySince: away ? now : undefined,
    });
    const { lock, asksToKeep } = await keychain.guardOfPhone();
    if (cancelled()) return;
    // Nothing comes that has to be announced.
    if (lock === 'face' && !asksToKeep) return save();
    await showKeeping();
  }

  function cancel(): void {
    attempt += 1;
    hold(undefined);
    set({ signIn: { phase: 'idle' } });
    void keychain.clearAttempt();
  }

  const signOut = (): Promise<void> => inTurn(forgetNow(false));

  /** What the screens read changes at once; the keychain follows in its turn. */
  function forgetNow(ended: boolean): () => Promise<void> {
    era += 1;
    once = undefined;
    unsaved = undefined;
    hold(undefined);
    set({ account: undefined, ended, signIn: { phase: 'idle' } });
    return keychain.clearToken;
  }

  /**
   * The access token, renewed when its end is near. It happens here and not on a timer:
   * the refresh token is behind the same face as the access token, and nobody should be
   * asked for a face without doing something.
   */
  async function freshToken(
    account: Account<Whose>,
  ): Promise<{ token: string } | { trouble: LockTrouble } | 'no-answer' | 'ended'> {
    // From before the first wait: whoever signs out during any of them stays signed out.
    const mine = era;
    if (unsaved) {
      // The next read asks for a face as always, so it has to be in the keychain first.
      try {
        const kept = await keychain.replacePair(unsaved, account);
        if (mine !== era) return 'ended';
        set({ account: kept });
        unsaved = undefined;
      } catch (error) {
        return { trouble: troubleOfError(error) };
      }
    }
    const read = await keychain.readPair(account);
    if (!read.ok) return read.why === 'locked' ? { trouble: read.trouble } : 'ended';
    const { access, accessUntil, refresh } = read.pair;
    const left = accessUntil === undefined ? Infinity : accessUntil - Date.now();
    if (left > RENEW_AHEAD_MS) return { token: access };

    const client = clientId();
    const next = refresh && client ? await renewPair(client, refresh) : 'refused';
    if (next === 'no-answer') return left > leastLeftMs ? { token: access } : 'no-answer';
    if (next === 'refused') return refresh || left <= leastLeftMs ? 'ended' : { token: access };

    try {
      const kept = await keychain.replacePair(next, account);
      if (mine === era) set({ account: kept });
    } catch {
      // The face was right a moment ago: this write goes on, the next one keeps it first.
      if (mine === era) unsaved = next;
    }
    return { token: next.access };
  }

  /** The token for one write: the phone asks for a face here. Only inside `inTurn`. */
  async function readToken(): Promise<TokenRead> {
    const { account } = useStore.getState();
    if (!account) return { ok: false, why: 'signed-out' };
    const mine = era;
    const unkept = once === undefined ? ('ended' as const) : { token: once };
    const read = account.lock === 'none' ? unkept : await freshToken(account);
    // Signed out, or in as somebody else, while the phone or GitHub was asked. The
    // sign-out waits for its turn and clears the keychain after this.
    if (mine !== era) return { ok: false, why: 'signed-out' };
    if (read === 'ended') {
      await forgetNow(true)();
      return { ok: false, why: 'signed-out' };
    }
    if (read === 'no-answer') return { ok: false, why: read };
    return 'trouble' in read
      ? { ok: false, why: 'locked', trouble: read.trouble }
      : { ok: true, token: read.token };
  }

  /** The app went to the background: a token that nothing guards is not kept there. */
  function leave(): void {
    away = true;
    if (held) held.awaySince ??= Date.now();
    if (once === undefined) return;
    once = undefined;
    set({ account: undefined });
  }

  /** The app is in front again. The phone may be set up differently now. */
  function comeBack(): void {
    away = false;
    if (!isHeld() || !held) return;
    held.awaySince = undefined;
    const { keeping } = useStore.getState().signIn;
    if (keeping && !keeping.saving) void showKeeping(keeping.trouble);
  }

  return {
    useStore,
    start,
    save,
    resume,
    cancel,
    letGo,
    signOut,
    inTurn,
    readToken,
    leave,
    comeBack,
  };
}
