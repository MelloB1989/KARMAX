import { create } from 'zustand';
import { askForCode, renewPair, waitForPair, type Attempt, type Pair, type SignInProblem } from './device-flow';
import type { Account, Keychain } from './keychain';

export type SignInPhase = 'idle' | 'starting' | 'code' | 'checking' | 'error';

export type SignInState<Whose> = {
  account?: Account<Whose>;
  /** GitHub refused to renew the sign-in, or it is over. Nobody signed out. */
  ended: boolean;
  signIn: { phase: SignInPhase; code?: string; url?: string; reason?: string };
};

export type SignInOptions<Whose extends object> = {
  /** The public id of the GitHub App; a build may have none. */
  clientId: () => string | undefined;
  keychain: Keychain<Whose>;
  /** Whether this sign-in is good for the app: whose it is, or the sentence why not. */
  accept: (pair: Pair) => Promise<{ ok: true; whose: Whose } | { ok: false; reason: string }>;
  words: Record<SignInProblem | 'no-client' | 'not-kept', string>;
  /** An access token with less than this left is not handed out. */
  leastLeftMs: number;
};

export type TokenRead =
  | { ok: true; token: string }
  | { ok: false; why: 'signed-out' | 'locked' | 'no-answer' };

/** A token that ends within the hour is renewed while the keychain is open anyway. */
const RENEW_AHEAD_MS = 60 * 60_000;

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
  const fail = (reason: string) => set({ signIn: { phase: 'error', reason } });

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

  async function keep(pair: Pair): Promise<string | undefined> {
    const answer = await accept(pair);
    if (!answer.ok) return answer.reason;
    try {
      era += 1;
      const account = await inTurn(() => keychain.keepPair(pair, answer.whose));
      once = account.lock === 'none' ? pair.access : undefined;
      unsaved = undefined;
      set({ account, ended: false });
      return undefined;
    } catch {
      // The error of the keychain is not shown or passed on: it is not ours to vouch for.
      return words['not-kept'];
    }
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
    const reason = await keep(answer.pair);
    if (cancelled()) {
      // Cancelled while it was checked: it must not stay.
      if (!reason) await signOut();
      return;
    }
    if (reason) fail(reason);
    else set({ signIn: { phase: 'idle' } });
  }

  function cancel(): void {
    attempt += 1;
    set({ signIn: { phase: 'idle' } });
    void keychain.clearAttempt();
  }

  const signOut = (): Promise<void> => inTurn(forgetNow(false));

  /** What the screens read changes at once; the keychain follows in its turn. */
  function forgetNow(ended: boolean): () => Promise<void> {
    era += 1;
    once = undefined;
    unsaved = undefined;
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
  ): Promise<{ token: string } | 'locked' | 'no-answer' | 'ended'> {
    // From before the first wait: whoever signs out during any of them stays signed out.
    const mine = era;
    if (unsaved) {
      // The next read asks for a face as always, so it has to be in the keychain first.
      try {
        const kept = await keychain.replacePair(unsaved, account);
        if (mine !== era) return 'locked';
        set({ account: kept });
        unsaved = undefined;
      } catch {
        return 'locked';
      }
    }
    const read = await keychain.readPair(account);
    if (!read.ok) return read.why === 'locked' ? 'locked' : 'ended';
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
    return typeof read === 'string' ? { ok: false, why: read } : { ok: true, token: read.token };
  }

  /** The app went to the background: a token that nothing guards is not kept there. */
  function leave(): void {
    if (once === undefined) return;
    once = undefined;
    set({ account: undefined });
  }

  return { useStore, start, resume, cancel, signOut, inTurn, readToken, leave };
}
