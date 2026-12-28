import NetInfo from '@react-native-community/netinfo';
import { hostOf, isTailnetHost } from './address';

const TIMEOUT_MS = 12_000;

export type NoAnswerKind = 'no-network' | 'tailscale-off' | 'unreachable';

/** Nothing came back. Every status that did come back is an answer, and no error here. */
export class NoAnswer extends Error {
  constructor(readonly kind: NoAnswerKind) {
    super(`The fleet did not answer: ${kind}`);
    this.name = 'NoAnswer';
  }
}

export type AskOptions = {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  body?: unknown;
  etag?: string;
  timeoutMs?: number;
  signal?: AbortSignal;
};

/** Any answer the fleet gives, whatever its status. Throws when there is none. */
export async function askFleet(url: string, path: string, options: AskOptions = {}): Promise<Response> {
  const { method = 'GET', body, etag, timeoutMs = TIMEOUT_MS, signal } = options;
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal?.aborted) abort();
  signal?.addEventListener('abort', abort);
  const timer = setTimeout(abort, timeoutMs);

  try {
    return await fetch(`${url}${path}`, {
      method,
      headers: {
        Accept: 'application/json',
        ...(etag ? { 'If-None-Match': etag } : {}),
        ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      cache: 'no-store',
      signal: controller.signal,
    });
  } catch (error) {
    // Cancelled by the app itself (sent to the background, a refresh): no problem to show.
    if (signal?.aborted) throw error;
    throw await noAnswer(url);
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', abort);
  }
}

/**
 * No app can ask iOS or Android whether Tailscale is on. "Online, a ts.net name,
 * and no answer" is the closest there is, so the text asks rather than claims.
 */
async function noAnswer(url: string): Promise<NoAnswer> {
  const network = await NetInfo.fetch().catch(() => null);
  if (network?.isConnected === false) return new NoAnswer('no-network');
  return new NoAnswer(isTailnetHost(hostOf(url)) ? 'tailscale-off' : 'unreachable');
}
