/**
 * Signing in with the device flow of a GitHub App: GitHub shows a page, the
 * person types a code, and the app asks until GitHub hands out a pair of tokens.
 *
 * The access token lives 8 hours and comes FROM here; it is never sent here. The
 * refresh token lives 6 months and is sent here only, for the next pair. A pair
 * from the device flow is renewed without a client secret.
 */
const CODE_URL = 'https://github.com/login/device/code';
const TOKEN_URL = 'https://github.com/login/oauth/access_token';

/** Why nobody was signed in. The app has the words. */
export type SignInProblem = 'failed' | 'not-allowed' | 'denied' | 'expired';

type Answer = Record<string, unknown>;

export type Pair = {
  access: string;
  /** Epoch ms; absent when the app hands out tokens that do not end. */
  accessUntil?: number;
  refresh?: string;
  refreshUntil?: number;
};

function readPair(answer: Answer | undefined): Pair | undefined {
  if (typeof answer?.access_token !== 'string' || !answer.access_token) return undefined;
  const until = (seconds: unknown) =>
    typeof seconds === 'number' ? Date.now() + seconds * 1000 : undefined;
  return {
    access: answer.access_token,
    accessUntil: until(answer.expires_in),
    refresh: typeof answer.refresh_token === 'string' ? answer.refresh_token : undefined,
    refreshUntil: until(answer.refresh_token_expires_in),
  };
}

async function ask(url: string, fields: Record<string, string>): Promise<Answer | undefined> {
  try {
    const response = await fetch(url, {
      method: 'POST',
      headers: { Accept: 'application/json', 'Content-Type': 'application/json' },
      body: JSON.stringify(fields),
      cache: 'no-store',
      credentials: 'omit',
    });
    const body: unknown = await response.json();
    return body && typeof body === 'object' ? (body as Answer) : undefined;
  } catch {
    return undefined;
  }
}

/** One sign-in under way. It is kept, for a phone that ends the app while GitHub's page is open. */
export type Attempt = {
  deviceCode: string;
  code: string;
  url: string;
  until: number;
  pauseS: number;
};

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

export async function askForCode(clientId: string): Promise<Attempt | { why: SignInProblem }> {
  const answer = await ask(CODE_URL, { client_id: clientId });
  if (!answer) return { why: 'failed' };
  const { device_code: deviceCode, user_code: code, verification_uri: url } = answer;
  if (typeof deviceCode !== 'string' || typeof code !== 'string' || typeof url !== 'string') {
    return { why: 'not-allowed' };
  }
  if (!url.startsWith('https://github.com/')) return { why: 'failed' };

  const lifeMs = (typeof answer.expires_in === 'number' ? answer.expires_in : 900) * 1000;
  return {
    deviceCode,
    code,
    url,
    until: Date.now() + lifeMs,
    pauseS: typeof answer.interval === 'number' ? answer.interval : 5,
  };
}

/** Resolves with the pair, a reason, or nothing when it was cancelled. */
export async function waitForPair(
  clientId: string,
  { deviceCode, until, pauseS }: Attempt,
  cancelled: () => boolean,
): Promise<{ pair: Pair } | { why: SignInProblem } | undefined> {
  let pause = pauseS;
  while (Date.now() < until) {
    await sleep(pause * 1000);
    if (cancelled()) return undefined;
    const next = await ask(TOKEN_URL, {
      client_id: clientId,
      device_code: deviceCode,
      grant_type: 'urn:ietf:params:oauth:grant-type:device_code',
    });
    if (cancelled()) return undefined;
    const pair = readPair(next);
    if (pair) return { pair };
    if (next?.error === 'slow_down') pause += 5;
    else if (next?.error === 'access_denied') return { why: 'denied' };
    else if (next?.error === 'expired_token') break;
    // No answer, or "authorization_pending": ask again.
    else if (next?.error && next.error !== 'authorization_pending') return { why: 'failed' };
  }
  return { why: 'expired' };
}

/** What GitHub says when it is not about this token, but about GitHub. */
const LATER = ['slow_down', 'server_error', 'temporarily_unavailable'];

/**
 * The next pair. GitHub ends the old one, both tokens of it, in the same moment.
 * `refused` is GitHub's own no; everything unclear is `no-answer`, and may be tried again.
 */
export async function renewPair(
  clientId: string,
  refresh: string,
): Promise<Pair | 'refused' | 'no-answer'> {
  const answer = await ask(TOKEN_URL, {
    client_id: clientId,
    grant_type: 'refresh_token',
    refresh_token: refresh,
  });
  const pair = readPair(answer);
  if (pair) return pair;
  const error = answer?.error;
  return typeof error === 'string' && !LATER.includes(error) ? 'refused' : 'no-answer';
}
