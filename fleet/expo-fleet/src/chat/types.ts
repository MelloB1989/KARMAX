/** What fleetd's chat API says: docs/FLEET-CHAT-API.md. Only what a client reads. */

export type SessionStatus =
  | 'starting'
  | 'working'
  /** Nobody has it at hand; the next message wakes it. */
  | 'asleep'
  | 'idle'
  | 'asking'
  | 'ended'
  | 'queued'
  | 'paused';

/** A file of a message. The bytes are had by `GET /v1/files/{id}`. */
export type FleetFile = { id: string; name: string; size?: number; type?: string };

export type FleetMessage = {
  id: string;
  role: 'user' | 'assistant' | 'tool';
  text: string;
  tool?: string;
  time: string;
  /** `waiting`: it is not with the agent yet. */
  state?: string;
  /** What came with it. Then the text may be empty. */
  files?: FleetFile[];
  /** The person who wrote it, where the server says so. */
  by?: Writer;
  /** Where one goes on after it. In `/messages` only newer servers say it. */
  cursor?: string;
};

export type Writer = { name?: string; email?: string };

export type FleetQuestion = {
  id: string;
  questions: {
    header: string;
    text: string;
    multi: boolean;
    options: { label: string; about?: string }[];
  }[];
};

export type Effort = 'low' | 'medium' | 'high' | 'xhigh' | 'max';
export type FleetModel = { id: string; label: string };

/** What a session answers with. `may` is there only for one who may switch. */
export type FleetSettings = {
  model?: FleetModel;
  effort?: Effort;
  may?: { models: (FleetModel & { efforts?: Effort[] })[] };
};

/** One session, as the list and the single one give it. */
export type FleetSession = {
  id: string;
  title: string;
  status: SessionStatus;
  created: string;
  owner: string;
  kind?: 'lead' | 'desk' | 'chat' | 'agent';
  profile?: string;
  /** The app's own key for what it is about. */
  subject?: string;
  project?: string;
  dir?: string;
  settings?: FleetSettings;
  last?: { role: FleetMessage['role']; text: string; time: string };
  question?: boolean;
  /** What the caller may do now. */
  can?: ('send' | 'answer' | 'end' | 'remove')[];
  /** Of a start: there was one on this subject already, and this is it. */
  existing?: boolean;
  /** Of a start: the session is there, but its first message did not reach it. */
  warning?: string;
};

export type FleetAnswer = { choices: string[]; text?: string };

/** The request function of the package: every HTTP status resolves, no answer throws. */
export type Ask = (
  path: string,
  options?: {
    method?: 'GET' | 'POST' | 'PATCH' | 'DELETE';
    body?: unknown;
    timeoutMs?: number;
    signal?: AbortSignal;
  },
) => Promise<Response>;

/** Opens the stream: `fetch` of `expo/fetch`, whose body can be read as it comes. */
export type OpenStream = (
  path: string,
  options: { headers: Record<string, string>; signal: AbortSignal },
) => Promise<{
  ok: boolean;
  status: number;
  headers: { get(name: string): string | null };
  body: ReadableStream<Uint8Array> | null;
}>;

export type Entry = {
  /** Stays the same while it is shown, whatever the server calls it. */
  id: string;
  role: 'user' | 'assistant' | 'tool';
  text: string;
  tool?: string;
  /** Milliseconds. */
  at: number;
  /** false while more of its text comes, or while the tool runs. */
  done: boolean;
  /** Of a message of one's own. */
  sent?: 'sending' | 'waiting' | 'sent' | 'failed';
  by?: Writer;
  files?: FleetFile[];
};

export type Connection =
  | 'connecting'
  /** The stream is open, or the long poll of a server that has none. */
  | 'live'
  /** No answer: it tries again by itself. */
  | 'cut'
  /** 403: this person may not, or not any more. */
  | 'denied'
  /** 404: there is no such session any more. */
  | 'gone';

/**
 * What an agent's slot shows now, of `/v1/agents/{slot}/chat`. It changes when the agent
 * begins something else.
 */
export type Watched = {
  agent: string;
  /** As on the board. */
  state?: string;
  since?: string;
  title?: string;
  project?: string;
  repo?: string;
  settings?: FleetSettings;
  can?: ('read' | 'write')[];
  /** Why there is nothing to see; empty when there is. */
  why?: 'idle' | 'private' | 'offline' | (string & {});
  /** What one is looking at. It goes back with every word, so that none lands in another task. */
  session?: string;
};

export type ChatState = {
  connection: Connection;
  /** Whether what there was before is here; the end of it is enough. */
  loaded: boolean;
  /** Whether there is more before the first entry: `older()` brings it. */
  older?: boolean;
  status: SessionStatus;
  /** Milliseconds; since when it has this status. */
  since?: number;
  why?: string;
  place?: number;
  /** It thinks, after its tools or before its words. Older servers do not tell. */
  thinking?: boolean;
  entries: Entry[];
  /** Its title, rights and settings; absent until they are here. */
  session?: FleetSession;
  /** The server refuses this chat, which can be a mistake: nothing of it is shown, and it is asked again. */
  asksAgain?: boolean;
  /** Those of `session`, and until that is here those it had when the chat was open last. */
  settings?: FleetSettings;
  /** Only while an agent is watched. */
  watched?: Watched;
  question?: FleetQuestion;
};

/** Why a message or an answer did not arrive. */
export type Refusal =
  /** No answer came: nobody knows whether it is there. */
  | 'lost'
  | 'denied'
  /** 409: ended, or the question is no longer open. */
  | 'closed'
  /** 429: `text` says which limit and until when. */
  | 'limit'
  | 'server';

export type Outcome = { ok: true } | { ok: false; why: Refusal; text?: string };
