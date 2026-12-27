import type { ChatCache } from './cache';
import type { Ask, FleetSession, Outcome, Refusal } from './types';

export type Started = { ok: true; session: FleetSession } | Exclude<Outcome, { ok: true }>;

const read = async (response: Response): Promise<Started> => {
  const body = (await response.json().catch(() => ({}))) as FleetSession & { error?: string };
  if (response.ok && body.id) return { ok: true, session: body };
  const { status } = response;
  const why: Refusal =
    status === 401 || status === 403 ? 'denied' : status === 409 ? 'closed' : status === 429 ? 'limit' : 'server';
  return { ok: false, why, text: body.error };
};

/**
 * A new chat, with the first message. `id` is the client's own: sent again with it,
 * the server answers with the chat the first one made, so an answer that was lost is
 * asked for again and no second chat comes of it.
 */
export async function startChat(
  ask: Ask,
  body: { id: string; text: string; files?: string[]; profile?: string; subject?: string; title?: string; name?: string; dir?: string },
): Promise<Started> {
  // Only a chat with a profile takes an id.
  const { id, ...rest } = body;
  const tries = body.profile ? 3 : 1;
  for (let n = 1; ; n++) {
    try {
      return await read(
        await ask('/v1/chat/sessions', {
          method: 'POST',
          body: body.profile ? body : rest,
          timeoutMs: 75_000,
        }),
      );
    } catch {
      if (n === tries) return { ok: false, why: 'lost' };
      await new Promise((go) => setTimeout(go, 800 * 2 ** n));
    }
  }
}

/**
 * One's own chat with a profile on a subject, or on none yet (`none`). Whoever looks
 * after the fleet is given other people's too, so the owner is compared.
 */
export async function ownChat(
  ask: Ask,
  about: { profile: string; subject: string | 'none' },
  signal?: AbortSignal,
): Promise<FleetSession | undefined> {
  const read = async <T>(path: string): Promise<T> => {
    const response = await ask(path, { signal });
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    return (await response.json()) as T;
  };
  const [{ sessions }, { name }] = await Promise.all([
    read<{ sessions: FleetSession[] }>(
      `/v1/chat/sessions?subject=${encodeURIComponent(about.subject)}`,
    ),
    read<{ name: string }>('/v1/whoami'),
  ]);
  // An older server does not filter.
  const subject = about.subject === 'none' ? undefined : about.subject;
  return sessions.find(
    (session) =>
      session.owner === name &&
      session.profile === about.profile &&
      (session.subject || undefined) === subject &&
      session.status !== 'ended',
  );
}

/** Takes a chat that has ended out of the list, for good: where its `can` has `remove`; and off the device. */
export async function removeChat(ask: Ask, session: string, cache?: ChatCache): Promise<Outcome> {
  try {
    const response = await ask(`/v1/chat/sessions/${encodeURIComponent(session)}?remove=1`, { method: 'DELETE' });
    // Not there: an answer that was lost had removed it.
    if (response.ok || response.status === 404) {
      cache?.forget(session);
      return { ok: true };
    }
    const refused = await read(response);
    return refused.ok ? { ok: true } : refused;
  } catch {
    return { ok: false, why: 'lost' };
  }
}

/** Gives a chat without a subject its own. */
export async function giveSubject(ask: Ask, session: string, subject: string): Promise<Started> {
  try {
    return await read(
      await ask(`/v1/chat/sessions/${encodeURIComponent(session)}`, { method: 'PATCH', body: { subject } }),
    );
  } catch {
    return { ok: false, why: 'lost' };
  }
}
