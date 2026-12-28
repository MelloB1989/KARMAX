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

/**
 * A message that waits in fleetd for a session on its host, or one of one's own that did not go
 * in: docs/FLEET-CHAT-API.md, "Messages that wait". `state` and `why` can have words of a newer server.
 */
export type QueuedMessage = {
  /** The server's; the message has it in the chat too. */
  id: string;
  text: string;
  /** Their names. */
  files?: string[];
  time: string;
  by?: Writer;
  /** One's own, and `client` the id it was sent with. Only these can be taken back. */
  mine?: boolean;
  client?: string;
  /** `waiting` can be taken back; `expired`, `refused` and `unsure` are over, and one's own, or with `out` another's. */
  state: 'waiting' | 'going' | 'sent' | 'expired' | 'refused' | 'unsure' | (string & {});
  why?: 'behind' | 'box' | 'asks' | 'starting' | 'screen' | 'stands' | 'rights' | 'device' | 'out' | 'over' | 'files' | 'fleet' | (string & {});
  /** It stands in the session's input box, unsent, and one may take it out: `takeOut`. An admin sees another's too. */
  out?: boolean;
  /** Why it stands there and one cannot take it out now, only at the terminal: instead of `out`. */
  no_out?: 'terminal' | 'part' | 'screen' | 'words' | (string & {});
  /** Whose message stands in the input box and was not sent: this one waits for that. Its `why` is `box`. */
  holds?: Writer;
  /** 1 goes in next. */
  place?: number;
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
  /** Of a message of one's own, whose `at` is the phone's: so far was the server's clock ahead of it then. */
  ahead?: number;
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
  /** The question that was answered last, and by whom and what, in short: neither is told when it was at the terminal. */
  answered?: { question: string; by?: Writer; answer?: string };
  /**
   * What waits for a session on fleetd's host, everybody's, in the order in which it goes in. It
   * stands after `entries`, and is in there only once the session has it. Absent: nothing waits.
   */
  queue?: QueuedMessage[];
  /** Milliseconds: the server's clock is ahead of the phone's by so much. Absent until an answer has told it. */
  ahead?: number;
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
  | 'server'
  /** The writer took it back or put it away, here or on another phone. Under its id it never goes again. */
  | 'taken-back';

export type Outcome = { ok: true } | { ok: false; why: Refusal; text?: string };
