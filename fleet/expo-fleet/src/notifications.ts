import { z } from 'zod';
import { noOf, readAs, type Ask, type FleetNo } from './approvals';
import { rowsOf, text, time } from './rows';

const personSchema = z.object({ login: z.string(), name: text });

const noteSchema = z.object({
  id: z.number(),
  /** `message`, `approval`, `question`, `answer`, `change`; a newer fleet may know more. */
  kind: z.string().catch(''),
  title: z.string(),
  body: text,
  /** A path of the app (`/intent/7`) or an https address. */
  link: text,
  /** Who sent a message; without it, the fleet itself. */
  from: personSchema.optional().catch(undefined),
  at: time,
  /** Without it, it is unread. */
  read: time,
});
export type FleetNotification = z.output<typeof noteSchema>;

export const inboxSchema = z.object({
  unread: z.number().catch(0),
  items: rowsOf(noteSchema),
  more: z.boolean().catch(false),
});
export type Inbox = z.output<typeof inboxSchema>;

export type InboxAnswer = { kind: 'inbox'; inbox: Inbox; etag?: string } | { kind: 'same' } | FleetNo;

/**
 * One's own notifications of the last 30 days, the newest first. `before` reads on from the last id one has. With the
 * `etag` of the last answer the fleet holds the request until something comes, as `readApprovals` does.
 */
export async function readInbox(
  ask: Ask,
  { before, etag, waitS = 50, signal }: { before?: number; etag?: string; waitS?: number; signal?: AbortSignal } = {},
): Promise<InboxAnswer> {
  const held = etag !== undefined && waitS > 0;
  const query = [before === undefined ? '' : `before=${before}`, held ? `wait=${waitS}s` : ''].filter(Boolean).join('&');
  const answer = await ask(`/v1/notifications${query ? `?${query}` : ''}`, {
    etag,
    signal,
    ...(held ? { timeoutMs: (waitS + 15) * 1000 } : {}),
  });
  if (answer.status === 304) return { kind: 'same' };
  return inboxOf(answer);
}

async function inboxOf(answer: Response): Promise<Exclude<InboxAnswer, { kind: 'same' }>> {
  if (!answer.ok) return noOf(answer);
  const inbox = await readAs(answer, inboxSchema);
  if (!inbox) return { kind: 'failed', status: answer.status };
  return { kind: 'inbox', inbox, etag: answer.headers.get('ETag') ?? undefined };
}

/** Marks some as read, or all up to an id, and answers the inbox as it is then. */
export const markRead = async (ask: Ask, which: { ids: number[] } | { upto: number }) =>
  inboxOf(await ask('/v1/notifications/read', { method: 'POST', body: which }));

const deviceSchema = z.object({ id: z.string(), platform: z.string(), version: text, added: time, seen: time });
export type NotifyDevice = z.output<typeof deviceSchema>;

export type DeviceAnswer = { kind: 'device'; device: NotifyDevice } | FleetNo;

/**
 * Has this phone get one's notifications. Call it at each start of the app and when the token changes: a phone the
 * fleet has not heard of for 60 days is forgotten. Keep the `id` for `forgetDevice`.
 */
export async function registerDevice(
  ask: Ask,
  phone: { token: string; platform: 'ios' | 'android'; version?: string },
): Promise<DeviceAnswer> {
  const answer = await ask('/v1/devices', { method: 'POST', body: phone });
  if (!answer.ok) return noOf(answer);
  const device = await readAs(answer, deviceSchema);
  return device ? { kind: 'device', device } : { kind: 'failed', status: answer.status };
}

/** Call it before one signs out. One that is gone already is no failure. */
export async function forgetDevice(ask: Ask, id: string): Promise<{ kind: 'done' } | FleetNo> {
  const answer = await ask(`/v1/devices/${encodeURIComponent(id)}`, { method: 'DELETE' });
  return answer.ok || answer.status === 404 ? { kind: 'done' } : noOf(answer);
}

/**
 * Ends the registration of this phone's push token, whoever made it: for a phone that somebody else uses now. A fleet
 * older than this has no such route and answers 404 or 405, which is a failure here: nothing was ended.
 */
export async function forgetToken(ask: Ask, token: string): Promise<{ kind: 'done' } | FleetNo> {
  const answer = await ask('/v1/devices', { method: 'DELETE', body: { token } });
  return answer.ok ? { kind: 'done' } : noOf(answer);
}

const settingsSchema = z.object({
  /** The kinds that stay in the inbox. */
  off: rowsOf(z.string()),
  /** No push from `from` to `to` ("22:00", "07:00") in the time zone `zone` ("" is the fleet's own). */
  quiet: z.boolean(),
  from: z.string(),
  to: z.string(),
  zone: z.string().catch(''),
  /** Approvals pass the quiet hours. */
  approvals: z.boolean().catch(false),
});
export type NotifySettings = z.output<typeof settingsSchema>;

export type SettingsAnswer = { kind: 'settings'; settings: NotifySettings } | FleetNo;

const settingsOf = async (answer: Response): Promise<SettingsAnswer> => {
  if (!answer.ok) return noOf(answer);
  const settings = await readAs(answer, settingsSchema);
  return settings ? { kind: 'settings', settings } : { kind: 'failed', status: answer.status };
};

export const readNotifySettings = async (ask: Ask, signal?: AbortSignal) =>
  settingsOf(await ask('/v1/notifications/settings', { signal }));

export const saveNotifySettings = async (ask: Ask, settings: NotifySettings) =>
  settingsOf(await ask('/v1/notifications/settings', { method: 'PUT', body: settings }));

const pushSchema = z.object({ id: z.number().optional().catch(undefined), link: text });

/**
 * What a tap on a push opens, from the push's `data`: a path of the app, or nothing, which is the inbox. A push seldom
 * has a link, as the fleet keeps it: find it by `id` in the inbox. An address outside the app is not opened from a push.
 */
export function openedBy(data: unknown): { id?: number; path?: string } {
  const read = pushSchema.safeParse(data);
  if (!read.success) return {};
  const { id, link } = read.data;
  return { ...(id === undefined ? {} : { id }), ...(isAppPath(link) ? { path: link } : {}) };
}

/** Whether a notification's link is a path of the app. */
export const isAppPath = (link: string | undefined): link is string => link !== undefined && /^\/(?![/\\])/.test(link);
