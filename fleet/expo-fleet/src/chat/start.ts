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
  body: { id: string; text: string; profile?: string; subject?: string; title?: string; name?: string; dir?: string },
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

/** The one chat on a subject, if there is one. */
export async function chatOn(ask: Ask, subject: string, signal?: AbortSignal): Promise<FleetSession | undefined> {
  const response = await ask(`/v1/chat/sessions?subject=${encodeURIComponent(subject)}`, { signal });
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const { sessions } = (await response.json()) as { sessions: FleetSession[] };
  // An older server does not filter.
  return sessions.find((session) => session.subject === subject);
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
