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

export type FleetMessage = {
  id: string;
  role: 'user' | 'assistant' | 'tool';
  text: string;
  tool?: string;
  time: string;
  /** `waiting`: it is not with the agent yet. */
  state?: string;
};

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

export type ChatState = {
  connection: Connection;
  /** Whether what there was before is here. */
  loaded: boolean;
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
