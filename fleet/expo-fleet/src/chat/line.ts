import { EventReader, type ServerEvent } from './sse';
import type {
  Ask,
  ChatState,
  Effort,
  Entry,
  FleetAnswer,
  FleetMessage,
  FleetQuestion,
  FleetSession,
  FleetSettings,
  OpenStream,
  Outcome,
  Refusal,
  SessionStatus,
  Watched,
} from './types';

/** fleetd pings every 15 s; a line that is silent for longer than this is dead. */
const SILENCE_MS = 40_000;
const HOLD_S = 50;
const FIRST_WAIT_MS = 800;
const LONGEST_WAIT_MS = 30_000;
/** How long a message whose answer was lost has to show up by itself. */
const DOUBT_MS = 6_000;

export type LineOptions = {
  /** The id of a session, or with `watch` the name of an agent's slot. */
  session: string;
  /** Watches what the agent does now, whatever session that is in. */
  watch?: boolean;
  ask: Ask;
  open: OpenStream;
  /**
   * Whether this server takes a client's own `id` for a message (`ids` of
   * /v1/chat/profiles, for a chat with a profile). Only then may a lost message be sent again.
   */
  ids: boolean;
  /** What was said before the session was there: the message that started it. */
  said?: Entry[];
  onChange: (state: ChatState) => void;
  /** Text that came for an entry which is not done. `anew`: it begins again with this. */
  onText?: (entry: string, text: string, anew: boolean) => void;
};

type Timer = ReturnType<typeof setTimeout>;

/**
 * One conversation with one session: what was said, what is being said, and what one
 * sends. It opens the stream, goes on after a cut from where it was, and falls back to
 * the long poll on a server that has no stream. No React in here.
 */
export class ChatLine {
  state: ChatState = { connection: 'connecting', loaded: false, status: 'idle', entries: [] };

  /** The last message there is, and the last thing the stream said: more than a message. */
  private cursor = '';
  private place = '';
  private polls = false;
  private failures = 0;
  private running: AbortController | undefined;
  private pause: { timer: Timer; go: () => void } | undefined;
  /** The server's id of a message, to the id it is shown under. */
  private names = new Map<string, string>();
  private stopped = true;

  constructor(private options: LineOptions) {
    if (options.said) this.state = { ...this.state, entries: options.said };
  }

  start() {
    if (!this.stopped) return;
    this.stopped = false;
    void this.run();
  }

  stop() {
    this.stopped = true;
    this.running?.abort();
    this.pause?.go();
  }

  /** Another model or effort, from the next answer on. */
  async choose(change: { model?: string; effort?: Effort }): Promise<Outcome> {
    const outcome = await this.post('/settings', change);
    // The stream says it too; a server that is polled does not.
    if (outcome.ok) await this.about().catch(() => {});
    return outcome;
  }

  /** The app is in front again, or the network is back: do not wait any longer. */
  wake() {
    this.failures = 0;
    this.pause?.go();
  }

  /**
   * Sends once. The id is the client's own: 8 to 64 of a-z, 0-9 and "-". To a watched agent
   * it is meant for what one looked at when one sent it, however long it takes to arrive.
   */
  async send(id: string, text: string, seen = this.state.watched?.session): Promise<Outcome> {
    const old = this.state.entries.find((entry) => entry.id === id);
    if (old?.sent === 'sending') return { ok: true };
    if (old) this.edit(id, { sent: 'sending' });
    else this.add({ id, role: 'user', text, at: Date.now(), done: true, sent: 'sending' });

    const tries = this.options.ids ? 3 : 1;
    let outcome: Outcome = { ok: false, why: 'lost' };
    let queued = false;
    for (let n = 0; n < tries; n++) {
      if (n > 0) await wait(FIRST_WAIT_MS * 2 ** n);
      outcome = await this.post('/messages', this.words(id, text, seen), (body) => {
        const { message: server, queued: waits } = body as { message?: unknown; queued?: unknown };
        queued = Boolean(waits);
        if (typeof server === 'string' && !this.names.has(server)) this.names.set(server, id);
      });
      if (outcome.ok || outcome.why !== 'lost') break;
    }
    // Without ids nobody may send it twice, but it can be there: the stream shows it.
    if (!outcome.ok && outcome.why === 'lost') {
      await wait(DOUBT_MS);
      if (this.sentOf(id) !== 'sending') return { ok: true };
    }
    if (outcome.ok) {
      if (this.sentOf(id) === 'sending') this.edit(id, { sent: queued ? 'waiting' : 'sent' });
    } else this.edit(id, { sent: 'failed' });
    if (this.options.watch && !outcome.ok && outcome.why === 'closed') void this.about().catch(() => {});
    return outcome;
  }

  /** A message that could not be sent, away from the list: its text goes back to the field. */
  drop(id: string) {
    this.set({ entries: this.state.entries.filter((entry) => entry.id !== id) });
  }

  async answer(question: string, answers: FleetAnswer[]): Promise<Outcome> {
    const outcome = await this.post('/answer', {
      question,
      answers,
      ...(this.options.watch ? { seen: this.state.watched?.session } : {}),
    });
    if (this.state.question?.id === question && (outcome.ok || outcome.why === 'closed'))
      this.set({ question: undefined });
    return outcome;
  }

  // -------------------------------------------------------------------------- the line

  private async run() {
    while (!this.stopped) {
      const control = new AbortController();
      this.running = control;
      try {
        if (!this.state.loaded)
          await Promise.all([this.history(control.signal), this.about(control.signal)]);
        else if (this.options.watch) await this.about(control.signal);
        if (this.polls) await this.poll(control.signal);
        else await this.stream(control);
        // It ended in good order: fleetd restarts, or a proxy had enough.
        await this.rest(FIRST_WAIT_MS);
      } catch (error) {
        if (this.stopped) return;
        if (error instanceof Closed) {
          this.set({ connection: error.connection });
          return;
        }
        this.failures += 1;
        // One short cut is nobody's business.
        if (this.failures > 1 || !this.state.loaded) this.set({ connection: 'cut' });
        const longest = Math.min(LONGEST_WAIT_MS, FIRST_WAIT_MS * 2 ** (this.failures - 1));
        await this.rest(longest * (0.75 + Math.random() / 2));
      } finally {
        control.abort();
      }
    }
  }

  private async about(signal?: AbortSignal) {
    const response = await this.options.ask(this.path(''), { signal });
    this.check(response.status);
    const body: unknown = await response.json();
    if (!this.options.watch) return this.set({ session: body as FleetSession });
    const next = body as Watched & { question?: FleetQuestion };
    const { watched } = this.state;
    // It began something else while nobody listened.
    if (watched && watched.session !== next.session) {
      this.place = '';
      this.begin(next);
    }
    const { question, ...about } = next;
    this.set({ watched: about, ...(question?.questions?.length ? { question } : {}) });
  }

  private words(id: string, text: string, seen?: string) {
    if (this.options.watch) return { text, request: id, seen };
    // A session on the host refuses a message with an id.
    return this.options.ids ? { text, id } : { text };
  }

  /** The agent began something else: nothing of the last thing stays. */
  private begin(next: Partial<Watched>) {
    const { watched } = this.state;
    this.names.clear();
    this.cursor = '';
    this.set({
      entries: [],
      question: undefined,
      thinking: undefined,
      watched: { agent: this.options.session, can: watched?.can, ...next, why: next.why ?? '' },
    });
  }

  private async history(signal: AbortSignal) {
    let more = true;
    while (more) {
      const page = await this.page(0, signal);
      more = page.more ?? false;
    }
    // What is on its way stands after all that was there before.
    const known = new Set(this.names.values());
    const own = ({ id, sent }: Entry) => sent === 'sending' && !known.has(id);
    const { entries } = this.state;
    this.set({
      loaded: true,
      connection: 'live',
      entries: [...entries.filter((entry) => !own(entry)), ...entries.filter(own)],
    });
  }

  private async poll(signal: AbortSignal) {
    for (;;) {
      await this.page(HOLD_S, signal);
      this.live();
    }
  }

  private async page(hold: number, signal: AbortSignal) {
    const query = new URLSearchParams();
    if (this.cursor) query.set('after', this.cursor);
    if (hold) query.set('wait', String(hold));
    const response = await this.options.ask(`${this.path('/messages')}?${query}`, {
      signal,
      timeoutMs: (hold + 15) * 1000,
    });
    this.check(response.status);
    const page = (await response.json()) as {
      messages?: FleetMessage[];
      cursor?: string;
      status?: SessionStatus;
      more?: boolean;
    };
    for (const message of page.messages ?? []) this.take(message, true);
    if (page.cursor) this.cursor = page.cursor;
    if (page.status && !page.more) this.status({ status: page.status });
    return page;
  }

  private async stream(control: AbortController) {
    const { signal } = control;
    let dead: Timer | undefined;
    const alive = () => {
      clearTimeout(dead);
      dead = setTimeout(() => control.abort(), SILENCE_MS);
    };
    alive();
    try {
      const after = this.place || this.cursor;
      const query = after ? `?after=${encodeURIComponent(after)}` : '';
      const response = await this.options.open(`${this.path('/stream')}${query}`, {
        headers: { accept: 'text/event-stream' },
        signal,
      });
      const kind = response.headers.get('content-type') ?? '';
      if (response.status === 404 || (response.ok && !kind.includes('text/event-stream'))) {
        // No such session, or a server that has no stream yet: /messages knows which.
        await this.page(0, signal);
        this.polls = true;
        return;
      }
      this.check(response.status);
      if (!response.body) throw new Error('no body');
      const reader = response.body.getReader();
      const events = new EventReader();
      // Told again at the start of a stream, if it is still so.
      this.thinks(false);
      this.live();
      for (;;) {
        const { done, value } = await reader.read();
        if (done) return;
        alive();
        for (const event of events.read(value)) this.hear(event);
      }
    } finally {
      clearTimeout(dead);
    }
  }

  private hear({ event, data, id }: ServerEvent) {
    if (id) this.place = id;
    let body: Record<string, unknown>;
    try {
      body = JSON.parse(data) as Record<string, unknown>;
    } catch {
      return;
    }
    switch (event) {
      case 'session':
        if (!this.options.watch) return;
        // A place in what is over says nothing about what begins.
        this.place = id ?? '';
        this.begin(body as Partial<Watched>);
        // It says what it is about; its model and one's rights come with the whole.
        void this.about().catch(() => {});
        return;
      case 'message': {
        if (body.role === 'assistant') this.thinks(false);
        this.take(body as unknown as FleetMessage);
        if (typeof body.cursor === 'string') this.cursor = body.cursor;
        return;
      }
      case 'delta': {
        const { id: answer, text, new: anew } = body as { id: string; text: string; new?: boolean };
        this.thinks(false);
        const shown = this.names.get(answer) ?? answer;
        const old = this.state.entries.find((entry) => entry.id === shown);
        if (old?.done) return;
        if (old) this.edit(shown, { text: anew ? text : old.text + text }, true);
        else this.add({ id: shown, role: 'assistant', text, at: Date.now(), done: false });
        this.options.onText?.(shown, text, anew === true || !old);
        return;
      }
      case 'tool': {
        const { id: use, tool, text, state } = body as Record<string, string>;
        if (!use) return;
        const old = this.state.entries.find((entry) => entry.id === use);
        const done = state === 'done';
        if (old) this.edit(use, { done, ...(text ? { text } : {}) });
        else this.add({ id: use, role: 'tool', tool, text: text ?? '', at: Date.now(), done });
        return;
      }
      case 'status':
        this.status(body as Parameters<ChatLine['status']>[0]);
        return;
      case 'settings':
        if (this.state.session)
          this.set({ session: { ...this.state.session, settings: body as FleetSettings } });
        return;
      case 'thinking':
        this.thinks(body.on === true);
        return;
      case 'question': {
        const question = body as unknown as FleetQuestion;
        if (question.questions?.length) this.set({ question });
        else if (this.state.question?.id === question.id) this.set({ question: undefined });
      }
    }
  }

  private status(next: { status: SessionStatus; since?: string; why?: string; place?: number }) {
    const { status, since, why, place } = next;
    const same = status === this.state.status && !since;
    // Nothing says when a message that waited is with the agent; that its turn begins or is over does.
    // One turn can follow another with no pause between them: then only `since` is new.
    const turns =
      status !== this.state.status ||
      (status === 'working' && !!since && Date.parse(since) > (this.state.since ?? Infinity));
    if (turns && !['queued', 'paused'].includes(status)) this.waitedFor();
    this.set({
      status,
      since: since ? Date.parse(since) : same ? this.state.since : Date.now(),
      why,
      ...(status === 'working' ? {} : { thinking: undefined }),
      place,
      ...(status === 'asking' ? {} : { question: undefined }),
      // Whatever ran when it stopped does not run any more.
      ...(status === 'idle' || status === 'ended'
        ? { entries: closeAll(this.state.entries) }
        : {}),
    });
  }

  private thinks(on: boolean) {
    if (on !== !!this.state.thinking) this.set({ thinking: on || undefined });
  }

  private waitedFor() {
    if (this.state.entries.some(({ sent }) => sent === 'waiting'))
      this.set({
        entries: this.state.entries.map((entry) =>
          entry.sent === 'waiting' ? { ...entry, sent: 'sent' } : entry,
        ),
      });
  }

  /** A whole message: a new one, the end of one that was arriving, or one of one's own. */
  private take(message: FleetMessage, listed = false) {
    const { id: server, role, tool, state } = message;
    const { text, by } = this.options.watch ? signed(message) : message;
    const at = Date.parse(message.time) || Date.now();
    const sent = role === 'user' ? (state === 'waiting' ? 'waiting' : 'sent') : undefined;
    const known = this.names.get(server) ?? server;
    let old = this.state.entries.find((entry) => entry.id === known);
    // One's own comes back under the server's name: the same bubble, not a second one.
    if (!old && role === 'user') {
      const taken = new Set(this.names.values());
      old = this.state.entries.find(
        (entry) => entry.sent && !taken.has(entry.id) && this.same(entry.text, text),
      );
      if (old) this.names.set(server, old.id);
    }
    // A list calls an agent's answer by another name than the stream did.
    if (!old && listed && role === 'assistant')
      old = this.state.entries.find((entry) => entry.role === 'assistant' && !entry.done);
    const own = old?.role === 'user' && this.same(old.text, text) ? old.text : text;
    const entry: Entry = { id: old?.id ?? known, role, text: own, at, done: true };
    if (tool) entry.tool = tool;
    if (sent) entry.sent = sent;
    if (by) entry.by = by;
    if (old && this.state.loaded) this.edit(old.id, entry);
    else {
      // The history comes in order, and so does the one that was here before it.
      const others = this.state.entries.filter(({ id }) => id !== entry.id);
      this.set({ entries: [...others, entry] });
    }
  }

  /** What one told an agent comes back with a line of the fleet's own before it. */
  private same(mine: string, theirs: string) {
    const [said, told] = [mine.trim(), theirs.trim()];
    return told === said || (this.options.watch === true && told.endsWith(`\n${said}`));
  }

  // -------------------------------------------------------------------------- small things

  private path = (rest: string) =>
    this.options.watch
      ? `/v1/agents/${encodeURIComponent(this.options.session)}/chat${rest}`
      : `/v1/chat/sessions/${encodeURIComponent(this.options.session)}${rest}`;

  private async post(
    rest: string,
    body: unknown,
    read?: (body: object) => void,
  ): Promise<Outcome> {
    let response: Response;
    try {
      // A message to a session on the host is answered when it is in: up to a minute.
      response = await this.options.ask(this.path(rest), { method: 'POST', body, timeoutMs: 75_000 });
    } catch {
      return { ok: false, why: 'lost' };
    }
    const said = (await response.json().catch(() => ({}))) as { error?: string };
    if (response.ok) {
      read?.(said);
      return { ok: true };
    }
    const { status } = response;
    const why: Refusal =
      status === 409 || status === 404 ? 'closed'
      : status === 429 ? 'limit'
      : status === 401 || status === 403 ? 'denied'
      : 'server';
    return { ok: false, why, ...(said.error ? { text: said.error } : {}) };
  }

  private check(status: number) {
    if (status === 401 || status === 403) throw new Closed('denied');
    if (status === 404) throw new Closed('gone');
    if (status < 200 || status > 299) throw new Error(`HTTP ${status}`);
  }

  private live() {
    this.failures = 0;
    if (this.state.connection !== 'live') this.set({ connection: 'live' });
  }

  private rest(ms: number): Promise<void> {
    if (this.stopped) return Promise.resolve();
    return new Promise((resolve) => {
      const go = () => {
        clearTimeout(timer);
        this.pause = undefined;
        resolve();
      };
      const timer = setTimeout(go, ms);
      this.pause = { timer, go };
    });
  }

  private sentOf = (id: string) => this.state.entries.find((entry) => entry.id === id)?.sent;

  private add(entry: Entry) {
    this.set({ entries: [...this.state.entries, entry] });
  }

  private edit(id: string, change: Partial<Entry>, quiet = false) {
    const entries = this.state.entries.map((entry) =>
      entry.id === id ? { ...entry, ...change } : entry,
    );
    // Text that streams goes by `onText`: nobody has to draw the list again for it.
    if (quiet) this.state = { ...this.state, entries };
    else this.set({ entries });
  }

  private set(change: Partial<ChatState>) {
    this.state = { ...this.state, ...change };
    if (!this.stopped) this.options.onChange(this.state);
  }
}

class Closed extends Error {
  constructor(readonly connection: 'denied' | 'gone') {
    super(connection);
  }
}

/** To a watched agent the fleet writes `[from <name>] ` before what others tell it. */
function signed({ role, text, by }: FleetMessage): Pick<FleetMessage, 'text' | 'by'> {
  const found = role === 'user' && !by && /^\[from ([^\]\n]{1,80})\] (?=\S)/.exec(text);
  return found ? { text: text.slice(found[0].length), by: { name: found[1] } } : { text, by };
}

const closeAll = (entries: Entry[]) =>
  entries.some((entry) => !entry.done && entry.role === 'tool')
    ? entries.map((entry) => (entry.role === 'tool' && !entry.done ? { ...entry, done: true } : entry))
    : entries;

const wait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));
