import { z } from 'zod';

import { newNonce } from './random';
import { decodeCred, signHeaders, verifyResponse, verifySignedStream } from './signing';

// ---- Schemas (validate everything the daemon returns) ----

export const PingSchema = z.object({
  service: z.string(),
  version: z.string().optional(),
  agent: z.string().optional(),
  auth: z.boolean().optional(),
  addresses: z.array(z.string()).optional(),
  time: z.string().optional(),
});
export type Ping = z.infer<typeof PingSchema>;

export const MessageSchema = z.object({
  role: z.string(),
  content: z.string(),
  created_at: z.string().optional(),
});
export type Message = z.infer<typeof MessageSchema>;

export const MessagesResponseSchema = z.object({
  agent: z.string().optional(),
  messages: z.array(MessageSchema).default([]),
});

export const ChatReplySchema = z.object({
  reply: z.string(),
  agent: z.string().optional(),
});

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

// The daemon's clock minus this phone's, learned from a signed "clock skew"
// answer, so a phone with a wrong clock still signs acceptable timestamps.
let clockOffsetSec = 0;
let nonceSource: () => string = () => newNonce();

// The daemon's signature window (internal/api identity.go): how far a
// stamp may be from the daemon's clock.
const SIGNATURE_WINDOW_SEC = 120;
let sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

// Tests only: a fixed nonce source, and a sleep that does not wait.
export function setNonceSourceForTests(fn: () => string) {
  nonceSource = fn;
}
export function setSleepForTests(fn: (ms: number) => Promise<void>) {
  sleep = fn;
}

// ResponseUnverified is an answer that did not come signed by this phone's
// daemon: nothing in it is believed (not a urls list, not a 401 meaning
// "unpaired").
export class ResponseUnverified extends Error {
  status: number;
  constructor(status: number) {
    super(`the answer was not signed by your KARMAX (${status})`);
    this.name = 'ResponseUnverified';
    this.status = status;
  }
}

// refuseRedirect: the daemon's API never redirects, so a 3xx can only send
// this phone somewhere it should not go. Checked here, in the app's own
// code, whatever the platform's fetch does with redirect: 'error'.
export function refuseRedirect(res: Response): void {
  if ((res.status >= 300 && res.status < 400) || res.type === 'opaqueredirect' || res.redirected) {
    throw new ApiError(`refused a redirect (${res.status})`, res.status);
  }
}

// apiFetch is how every request reaches the daemon. With this phone's device
// credential it signs the request instead of sending a token, and returns
// the answer only if the daemon signed it; a signed 409 carrying the daemon's
// time is retried once with the clock corrected (and, when the daemon names
// a first stamp it will take, at that stamp — never one further ahead of
// the daemon's clock than its window). Redirects are refused.
export async function apiFetch(url: string, init: RequestInit = {}): Promise<Response> {
  const headers: Record<string, string> = { ...((init.headers as Record<string, string>) ?? {}) };
  const auth = headers.Authorization ?? '';
  const cred = auth.startsWith('Bearer ') ? decodeCred(auth.slice('Bearer '.length)) : null;
  if (!cred) {
    const res = await fetch(url, { ...init, redirect: 'error' });
    refuseRedirect(res);
    return res;
  }
  delete headers.Authorization;
  const body = typeof init.body === 'string' ? init.body : '';
  const method = (init.method ?? 'GET').toUpperCase();
  let minStamp = 0;
  for (let attempt = 0; ; attempt++) {
    const nonce = nonceSource();
    const stamp = Math.max(Date.now() / 1000 + clockOffsetSec, minStamp);
    const signed = signHeaders(cred, method, url, body, nonce, stamp);
    const res = await fetch(url, { ...init, method, headers: { ...headers, ...signed }, redirect: 'error' });
    refuseRedirect(res);
    const text = await res.text();
    const sigHeader = res.headers.get('X-Karmax-Signature');
    if (sigHeader === 'lines') {
      // A stream: every line is followed by its signature. Only the lines
      // that verify, in order, are passed on; the first that does not ends
      // the stream, and the answer says it was cut short.
      if (res.headers.get('X-Karmax-Nonce') !== nonce) throw new ResponseUnverified(res.status);
      const { lines, complete } = verifySignedStream(cred.key, nonce, text);
      return new Response(lines.join('\n'), {
        status: res.status,
        headers: { 'Content-Type': 'application/x-ndjson', 'X-Karmax-Stream-Complete': String(complete) },
      });
    }
    if (!verifyResponse(cred.key, nonce, res.status, text, sigHeader)) {
      throw new ResponseUnverified(res.status);
    }
    if (res.status === 409 && attempt === 0) {
      let skew: { server_time?: unknown; not_before?: unknown } = {};
      try {
        skew = JSON.parse(text) as typeof skew;
      } catch {
        // not a clock answer
      }
      const st = skew.server_time;
      const nb = skew.not_before;
      if (typeof st === 'number') {
        // server_time is the daemon's own clock, signed: adopt it.
        clockOffsetSec = st - Date.now() / 1000;
        if (typeof nb === 'number') {
          // The first stamp the daemon will take. It is never more than the
          // window ahead of its clock; one that is, is not followed.
          const lead = nb - st;
          if (lead > SIGNATURE_WINDOW_SEC + 1) {
            return new Response(text === '' ? null : text, { status: res.status, headers: res.headers });
          }
          // Wait until that stamp is inside the window, then sign at it.
          const waitSec = Math.max(0, lead - SIGNATURE_WINDOW_SEC + 1);
          if (waitSec > 0) await sleep(waitSec * 1000);
          minStamp = nb;
        }
        continue;
      }
    }
    return new Response(text === '' ? null : text, { status: res.status, headers: res.headers });
  }
}
function authHeaders(token: string): Record<string, string> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' };
  if (token) headers.Authorization = `Bearer ${token}`;
  return headers;
}

// ping probes a candidate base URL. Returns the parsed ping (only if it is a
// genuine KARMAX server) or null on any failure/timeout. No auth required.
export async function ping(baseUrl: string, timeoutMs = 2500): Promise<Ping | null> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const res = await apiFetch(`${baseUrl}/api/ping`, { signal: controller.signal });
    if (!res.ok) return null;
    const parsed = PingSchema.safeParse(await res.json());
    if (!parsed.success || parsed.data.service !== 'karmax') return null;
    return parsed.data;
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

export async function fetchMessages(baseUrl: string, token: string, limit = 50): Promise<Message[]> {
  const res = await apiFetch(`${baseUrl}/api/messages?limit=${limit}`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Failed to load messages (${res.status})`, res.status);
  return MessagesResponseSchema.parse(await res.json()).messages;
}

export async function sendChat(baseUrl: string, token: string, message: string): Promise<string> {
  const res = await apiFetch(`${baseUrl}/api/chat`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ message }),
  });
  if (!res.ok) {
    let detail = `Chat failed (${res.status})`;
    try {
      const body = await res.json();
      if (body?.error) detail = String(body.error);
    } catch {
      // ignore non-JSON error bodies
    }
    throw new ApiError(detail, res.status);
  }
  return ChatReplySchema.parse(await res.json()).reply;
}

export async function resetConversation(baseUrl: string, token: string): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/conversation/reset`, {
    method: 'POST',
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Reset failed (${res.status})`, res.status);
}

export type CleanupQuestion = {
  done?: boolean;
  memory_id?: string;
  memory?: string;
  question?: string;
  options?: string[];
};

export async function fetchCleanupQuestion(baseUrl: string, token: string): Promise<CleanupQuestion> {
  const res = await apiFetch(`${baseUrl}/api/memory/cleanup/question`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Cleanup failed (${res.status})`, res.status);
  return (await res.json()) as CleanupQuestion;
}

export async function submitCleanupAnswer(
  baseUrl: string,
  token: string,
  body: { memory_id: string; memory: string; question: string; answer: string },
): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/memory/cleanup/answer`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new ApiError(`Answer failed (${res.status})`, res.status);
}

export async function syncContacts(
  baseUrl: string,
  token: string,
  contacts: { name: string; phones: string[] }[],
): Promise<{ synced: number; total: number }> {
  const res = await apiFetch(`${baseUrl}/api/contacts/sync`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ contacts }),
  });
  if (!res.ok) throw new ApiError(`Contacts sync failed (${res.status})`, res.status);
  return (await res.json()) as { synced: number; total: number };
}

export async function fetchContactsCount(baseUrl: string, token: string): Promise<number> {
  const res = await apiFetch(`${baseUrl}/api/contacts`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Contacts status failed (${res.status})`, res.status);
  const j = (await res.json()) as { count?: number };
  return j.count ?? 0;
}

export async function registerPushToken(
  baseUrl: string,
  token: string,
  expoPushToken: string,
  platform: string,
): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/push/register`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ token: expoPushToken, platform }),
  });
  if (!res.ok) throw new ApiError(`Push registration failed (${res.status})`, res.status);
}

// ---- Proposals (human-in-the-loop approvals) ----

export const ProposalSchema = z.object({
  id: z.string(),
  kind: z.string().optional().default(''),
  title: z.string(),
  summary: z.string().optional().default(''),
  context: z.string().optional().default(''),
  action: z.string().optional().default(''),
  status: z.string(),
  note: z.string().optional().default(''),
  result: z.string().optional().default(''),
  created_at: z.string().optional(),
  decided_at: z.string().optional(),
});
export type Proposal = z.infer<typeof ProposalSchema>;

const ProposalsResponseSchema = z.object({ proposals: z.array(ProposalSchema).default([]) });

export async function fetchProposals(
  baseUrl: string,
  token: string,
  status = 'pending',
): Promise<Proposal[]> {
  const res = await apiFetch(`${baseUrl}/api/proposals?status=${encodeURIComponent(status)}`, {
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to load approvals (${res.status})`, res.status);
  return ProposalsResponseSchema.parse(await res.json()).proposals;
}

export async function decideProposal(
  baseUrl: string,
  token: string,
  id: string,
  decision: 'approve' | 'reject',
  edit?: string,
  note?: string,
): Promise<Proposal> {
  const res = await apiFetch(`${baseUrl}/api/proposals/${id}/decision`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ decision, edit, note }),
  });
  const json = await res.json().catch(() => ({}) as Record<string, unknown>);
  if (!res.ok) {
    throw new ApiError(String((json as { error?: string }).error ?? `Decision failed (${res.status})`), res.status);
  }
  return ProposalSchema.parse((json as { proposal: unknown }).proposal);
}

// ---- Notifications (agent updates/alerts feed) ----

export const NotificationSchema = z.object({
  id: z.string(),
  kind: z.string().optional().default(''),
  title: z.string().optional().default(''),
  body: z.string(),
  data: z.string().optional().default(''),
  read: z.boolean().optional().default(false),
  created_at: z.string().optional(),
});
export type Notification = z.infer<typeof NotificationSchema>;

const NotificationsResponseSchema = z.object({
  notifications: z.array(NotificationSchema).default([]),
  unread: z.number().optional().default(0),
});

export async function fetchNotifications(
  baseUrl: string,
  token: string,
  limit = 50,
): Promise<{ notifications: Notification[]; unread: number }> {
  const res = await apiFetch(`${baseUrl}/api/notifications?limit=${limit}`, {
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to load notifications (${res.status})`, res.status);
  return NotificationsResponseSchema.parse(await res.json());
}

export async function markNotificationRead(
  baseUrl: string,
  token: string,
  id: string,
): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/notifications/${id}/read`, {
    method: 'POST',
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to mark read (${res.status})`, res.status);
}

export async function markAllNotificationsRead(baseUrl: string, token: string): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/notifications/read-all`, {
    method: 'POST',
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to mark all read (${res.status})`, res.status);
}

// ---- Activity ----

export const JobSchema = z.object({
  id: z.string(),
  name: z.string(),
  cron: z.string().optional().default(''),
  agent: z.string().optional().default(''),
  enabled: z.boolean().optional().default(true),
  run_count: z.number().optional().default(0),
  next_run: z.string().optional(),
  last_run: z.string().optional(),
});
export type Job = z.infer<typeof JobSchema>;

export const ActivitySchema = z.object({
  jobs: z.array(JobSchema).default([]),
  webhooks: z
    .array(z.object({ id: z.string(), route: z.string(), method: z.string(), received_at: z.string().optional() }))
    .default([]),
  coding_sessions: z
    .array(
      z.object({
        id: z.string(),
        tool: z.string().optional().default(''),
        description: z.string().optional().default(''),
        status: z.string().optional().default(''),
        session_id: z.string().optional().default(''),
        updated_at: z.string().optional(),
      }),
    )
    .default([]),
  events: z
    .array(z.object({ id: z.string(), kind: z.string(), agent: z.string().optional().default(''), created_at: z.string().optional() }))
    .default([]),
});
export type Activity = z.infer<typeof ActivitySchema>;

export async function fetchActivity(baseUrl: string, token: string): Promise<Activity> {
  const res = await apiFetch(`${baseUrl}/api/activity`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Failed to load activity (${res.status})`, res.status);
  return ActivitySchema.parse(await res.json());
}

export async function runJob(baseUrl: string, token: string, id: string): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/jobs/${id}/run`, { method: 'POST', headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Run failed (${res.status})`, res.status);
}

// ---- Memory ----

export const MemoryEntrySchema = z.object({
  id: z.string(),
  role: z.string().optional().default(''),
  content: z.string(),
  tags: z.array(z.string()).optional().default([]),
  created_at: z.string().optional(),
});
export type MemoryEntry = z.infer<typeof MemoryEntrySchema>;

const MemoryEntriesResponseSchema = z.object({
  namespace: z.string().optional(),
  entries: z.array(MemoryEntrySchema).default([]),
});

export type MemTreeNode = {
  node_id?: string;
  title?: string;
  summary?: string;
  content?: string;
  children?: MemTreeNode[];
};

export async function fetchMemoryEntries(baseUrl: string, token: string, q = ''): Promise<MemoryEntry[]> {
  const res = await apiFetch(`${baseUrl}/api/memory/entries?q=${encodeURIComponent(q)}`, {
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to load memory (${res.status})`, res.status);
  return MemoryEntriesResponseSchema.parse(await res.json()).entries;
}

export async function forgetMemoryEntry(baseUrl: string, token: string, id: string): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/memory/entries/${id}`, {
    method: 'DELETE',
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Forget failed (${res.status})`, res.status);
}

export async function fetchMemoryTree(baseUrl: string, token: string): Promise<MemTreeNode | null> {
  const res = await apiFetch(`${baseUrl}/api/memory/tree`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Failed to load tree (${res.status})`, res.status);
  const json = (await res.json()) as { tree?: MemTreeNode | null };
  return json.tree ?? null;
}

export type GraphNode = { id: string; title: string; content?: string; category?: string };
export type GraphLink = { from: string; to: string; relation?: string };
export type MemoryGraph = { nodes: GraphNode[]; links: GraphLink[] };

export async function fetchMemoryGraph(baseUrl: string, token: string): Promise<MemoryGraph> {
  const res = await apiFetch(`${baseUrl}/api/memory/graph`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Graph failed (${res.status})`, res.status);
  const j = (await res.json()) as Partial<MemoryGraph>;
  return { nodes: j.nodes ?? [], links: j.links ?? [] };
}

export async function rebuildMemoryGraph(baseUrl: string, token: string): Promise<MemoryGraph> {
  const res = await apiFetch(`${baseUrl}/api/memory/graph/rebuild`, {
    method: 'POST',
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Rebuild failed (${res.status})`, res.status);
  const j = (await res.json()) as Partial<MemoryGraph>;
  return { nodes: j.nodes ?? [], links: j.links ?? [] };
}

export async function fetchProfile(baseUrl: string, token: string): Promise<string> {
  const res = await apiFetch(`${baseUrl}/api/profile`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Failed to load profile (${res.status})`, res.status);
  const json = (await res.json()) as { profile?: string };
  return json.profile ?? '';
}

export async function saveProfile(baseUrl: string, token: string, content: string): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/profile`, {
    method: 'PUT',
    headers: authHeaders(token),
    body: JSON.stringify({ content }),
  });
  if (!res.ok) throw new ApiError(`Save failed (${res.status})`, res.status);
}

// ---- Device actions (on-device calendar / reminders) ----

export const DeviceActionSchema = z.object({
  id: z.string(),
  kind: z.string(),
  payload: z.record(z.string(), z.unknown()).nullable().optional(),
  status: z.string(),
  result: z.string().optional().default(''),
  created_at: z.string().optional(),
});
export type DeviceAction = z.infer<typeof DeviceActionSchema>;

const DeviceActionsResponseSchema = z.object({ actions: z.array(DeviceActionSchema).default([]) });

export async function fetchDeviceActions(baseUrl: string, token: string, status = ''): Promise<DeviceAction[]> {
  const res = await apiFetch(`${baseUrl}/api/device/actions?status=${encodeURIComponent(status)}`, {
    headers: authHeaders(token),
  });
  if (!res.ok) throw new ApiError(`Failed to load device actions (${res.status})`, res.status);
  return DeviceActionsResponseSchema.parse(await res.json()).actions;
}

export async function completeDeviceAction(
  baseUrl: string,
  token: string,
  id: string,
  status: string,
  result: string,
): Promise<void> {
  const res = await apiFetch(`${baseUrl}/api/device/actions/${id}/complete`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ status, result }),
  });
  if (!res.ok) throw new ApiError(`Complete failed (${res.status})`, res.status);
}

// ---- Integrations ----

export const IntegrationSchema = z.object({
  id: z.string(),
  name: z.string(),
  status: z.string(),
  detail: z.string().optional().default(''),
});
export type Integration = z.infer<typeof IntegrationSchema>;

const IntegrationsResponseSchema = z.object({ integrations: z.array(IntegrationSchema).default([]) });

export async function fetchIntegrations(baseUrl: string, token: string): Promise<Integration[]> {
  const res = await apiFetch(`${baseUrl}/api/integrations`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(`Failed to load integrations (${res.status})`, res.status);
  return IntegrationsResponseSchema.parse(await res.json()).integrations;
}

// ---- Paired device ----

async function errorDetail(res: Response, fallback: string): Promise<string> {
  try {
    const body = (await res.json()) as { error?: string };
    if (body?.error) return String(body.error);
  } catch {
    // non-JSON error body
  }
  return `${fallback} (${res.status})`;
}

export const DeviceSchema = z.object({
  id: z.string(),
  name: z.string().optional().default(''),
  platform: z.string().optional().default(''),
  created_at: z.string().optional(),
  last_seen_at: z.string().optional(),
});
export type PairedDevice = z.infer<typeof DeviceSchema>;

const PairResponseSchema = z.object({
  device: DeviceSchema,
  urls: z.array(z.string()).default([]),
  chat: z.boolean().default(true),
  private: z.boolean().default(true),
  server_nonce: z.string(),
  sealed_key: z.string().regex(/^[0-9a-f]{64}$/),
  mac: z.string(),
});
export type PairResponse = z.infer<typeof PairResponseSchema>;

// fetchPairChallenge asks a host to prove it holds the pairing secret,
// before anything is sent to it. Sends only the pairing id and a nonce.
export async function fetchPairChallenge(
  baseUrl: string,
  pairId: string,
  nonce: string,
  timeoutMs = 3000,
): Promise<{ server_nonce: string; proof: string } | null> {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    const res = await apiFetch(`${baseUrl}/api/device/pair/challenge?p=${encodeURIComponent(pairId)}&nonce=${nonce}`, {
      signal: controller.signal,
    });
    if (!res.ok) return null;
    const body = (await res.json()) as { service?: string; server_nonce?: unknown; proof?: unknown };
    if (body.service !== 'karmax' || typeof body.server_nonce !== 'string' || typeof body.proof !== 'string') return null;
    return { server_nonce: body.server_nonce, proof: body.proof };
  } catch {
    return null;
  } finally {
    clearTimeout(timer);
  }
}

// pairWithSecret completes a QR pairing: the phone's proof of the secret
// for the device key, sealed (lib/signing.ts unsealPairing opens it).
export async function pairWithSecret(
  baseUrl: string,
  body: { p: string; nonce: string; server_nonce: string; proof: string; name: string; platform: string },
): Promise<PairResponse> {
  const res = await apiFetch(`${baseUrl}/api/device/pair`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Pairing failed'), res.status);
  return PairResponseSchema.parse(await res.json());
}

// pairWithCode completes a pairing from a typed code. The daemon accepts it
// only over the tailnet, https or its own machine; the app sends it nowhere
// else either (stores/connection.ts).
export async function pairWithCode(
  baseUrl: string,
  body: { code: string; nonce: string; name: string; platform: string },
): Promise<PairResponse> {
  const res = await apiFetch(`${baseUrl}/api/device/pair/code`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Pairing failed'), res.status);
  return PairResponseSchema.parse(await res.json());
}

const DeviceMeSchema = z.object({
  device: DeviceSchema.optional(),
  urls: z.array(z.string()).default([]),
  chat: z.boolean().optional(),
  private: z.boolean().default(true),
});

// fetchDeviceMe checks the token still works and refreshes the list of
// addresses the daemon can be reached at.
export async function fetchDeviceMe(baseUrl: string, token: string): Promise<z.infer<typeof DeviceMeSchema>> {
  const res = await apiFetch(`${baseUrl}/api/device/me`, { headers: authHeaders(token) });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Device check failed'), res.status);
  return DeviceMeSchema.parse(await res.json());
}

export async function postLocations(
  baseUrl: string,
  token: string,
  points: { lat: number; lon: number; accuracy_m: number; at: string }[],
): Promise<{ stored: number; rejected: number }> {
  const res = await apiFetch(`${baseUrl}/api/device/location`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ points }),
  });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Location upload failed'), res.status);
  return (await res.json()) as { stored: number; rejected: number };
}

// sendTestPing asks the daemon to push a "ping" to this phone.
export async function sendTestPing(baseUrl: string, token: string): Promise<number> {
  const res = await apiFetch(`${baseUrl}/api/device/ping`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify({ screen: 'settings', body: 'Test ping — push reaches this phone.' }),
  });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Ping failed'), res.status);
  return ((await res.json()) as { devices?: number }).devices ?? 0;
}

// streamChat sends one chat turn on the streaming route and returns its
// events — only those the daemon signed, in order (apiFetch). complete is
// false when the stream was cut short or a line did not verify.
export async function streamChat(
  baseUrl: string,
  token: string,
  message: string,
  conversationId?: string,
): Promise<{ events: Record<string, unknown>[]; complete: boolean }> {
  const res = await apiFetch(`${baseUrl}/api/chat/stream`, {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify(conversationId ? { message, conversationId } : { message }),
  });
  if (!res.ok) throw new ApiError(await errorDetail(res, 'Chat failed'), res.status);
  const text = await res.text();
  const events = text
    .split('\n')
    .filter(Boolean)
    .map((l) => {
      try {
        return JSON.parse(l) as Record<string, unknown>;
      } catch {
        return null;
      }
    })
    .filter((e): e is Record<string, unknown> => e !== null);
  return { events, complete: res.headers.get('X-Karmax-Stream-Complete') !== 'false' };
}
