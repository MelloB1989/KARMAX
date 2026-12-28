import type { ChatCache, Kept, KeptEntry, Place, Stock } from './cache';
import { ServerClock } from './clock';
import { EventReader, type ServerEvent } from './sse';
import type {
  Ask,
  ChatState,
  Effort,
  Entry,
  FleetAnswer,
  FleetFile,
  FleetMessage,
  FleetQuestion,
  FleetSession,
  FleetSettings,
  OpenStream,
  Outcome,
  Refusal,
  QueuedMessage,
  SessionStatus,
  Watched,
  Writer,
} from './types';

/** fleetd pings every 15 s; a line that is silent for longer than this is dead. */
const SILENCE_MS = 40_000;
const HOLD_S = 50;
const FIRST_WAIT_MS = 800;
const LONGEST_WAIT_MS = 30_000;
/** How long a message whose answer was lost has to show up by itself. */
const DOUBT_MS = 6_000;
/** How many messages a chat opens with, about two screens, and how many more one request brings. */
const PAGE = 40;
/** When more than this came while the line was cut, it is read in one piece and only its end is shown. */
const LAST = 100;
/** When it is more than so many answers of the server, the chat is read from its end again. */
const FAR = 4;
/** A chat that goes on is written down so often, and when it is left. */
const KEEP_MS = 2_000;
/** A place that is no longer good twice in this time: the server means something else. */
const ANEW_MS = 5_000;
/** After a refusal the server is asked again so often, until what is kept goes. */
const REFUSED_MS = 3_000;
/** What is older is fetched only to be kept: a little at a time, and while nobody does anything. */
const FILL_MS = 600;
const QUIET_MS = 1_500;
/** How long a message that went in may take to be in the chat, after the queue does not have it any more. */
const LINGER_MS = 3_000;

/** So far may a time of the server and one of the phone be apart, once the difference of their clocks is taken off. */
const CLOCKS_MS = 10_000;

/** `at` is when it was first sent. */
export const unsentEntry = (id: string, text: string, files: FleetFile[], at = Date.now(), ahead?: number): Entry => ({
  ...{ id, role: 'user', text, at, done: true, sent: 'failed', files },
  ...(ahead === undefined ? {} : { ahead }),
});

/** An older fleet says this of a message with an id to a session on the host, before it does anything. */
const isNoId = (outcome: Outcome) =>
  !outcome.ok && outcome.why === 'server' && Boolean(outcome.text?.startsWith('id is for chats with a fleet agent'));

export type LineOptions = {
  /** The id of a session, or with `watch` the name of an agent's slot. */
  session: string;
  /** Watches what the agent does now, whatever session that is in. */
  watch?: boolean;
  ask: Ask;
  open: OpenStream;
  /**
   * Whether a message goes with the client's own `id`. Only then may a lost one be sent again
   * by itself, and words alone to a session on the host not even then (`triesOf`).
   * True for every chat: a fleet takes one for a session on the host as well. An older one that
   * refuses it there gets words alone once more without it. False for one that knows no ids.
   */
  ids: boolean;
  /** What was said before the session was there: the message that started it. */
  said?: Entry[];
  /** Where the last messages are kept, for the next time it is opened. */
  cache?: ChatCache;
  /** Until then nothing that came is read or shown: the screen is still moving in. */
  settled?: Promise<unknown>;
  onChange: (state: ChatState) => void;
  /** Text that came for an entry which is not done. `anew`: it begins again with this. */
  onText?: (entry: string, text: string, anew: boolean) => void;
};

type Timer = ReturnType<typeof setTimeout>;

/**
 * One conversation with one session: what was said, what is being said, and what one
 * sends. It opens the stream, goes on after a cut from where it was, and falls back to
 * the long poll on a server that has no stream. No React in here.
 *
 * What is true where: of the list on the screen it is `state`, `marks` and `cursor` here; of
 * what is on the device it is the shelf, which other lines of the same session change too. So
 * nothing about the shelf is remembered over an `await`: it is asked again after it. And after
 * an `await` a line asks whether it was left (`stopped`, `signal`), and whether its list began
 * anew (`round`): then what came is of something that is over.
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
  /** Of each entry the server has: its name in `/messages`, and where one goes on after it. */
  private marks = new Map<string, Mark>();
  private newest: Mark | undefined;
  private oldest = 0;
  /**
   * The first page of the shelf that is in the list. What is after it is in the list too. It
   * counts in the pages of this name; without one the list is not joined to the shelf.
   */
  private low = 0;
  private pages: string | undefined;
  /** What is before the first entry, as in `Kept`, whether that is on the shelf or not. */
  private before: string | boolean = false;
  private digging: Promise<void> | undefined;
  /** The round it is done for. */
  private filling = -1;
  /** Somebody scrolls or types, or an answer is being written: the filling waits until then. */
  private busyTill = 0;
  /** What came while the chat was closed is in. */
  private caught = true;
  /** What `unsent` found in the list, by the name there: which message it is. */
  private readonly found = new Map<string, string>();
  /** Messages of one's own that were asked back or put away, by the client's id, and what the server said. */
  private readonly askedBack = new Map<string, Promise<Outcome>>();
  /** Goes up when the list begins anew: what was asked for before that is void. */
  private round = 0;
  /** What is shown is no longer what the server has: all of it is read again. */
  private stale = false;
  private staleAt = 0;
  private looksBack = false;
  /** Whether the stream that is open has told the queue: it does so before its first status, if anything waits. */
  private toldQueue = false;
  private shelf: Place | undefined;
  private keeping: Timer | undefined;
  /** While it is above 0, changes are told together at the end. */
  private quiet = 0;
  private changed = false;
  private stopped = true;
  private readonly clock = new ServerClock();

  constructor(private options: LineOptions) {
    const { cache, session, watch, said = [] } = options;
    this.shelf = cache?.place(session, watch);
    const kept = this.shelf?.read();
    if (kept) {
      this.state = keptState(kept, session);
      this.cursor = kept.cursor;
      this.before = kept.older;
      this.joins(this.shelf?.stock());
      this.caught = false;
      for (const { id, cursor } of kept.entries) {
        this.names.set(id, id);
        this.mark(id, id, cursor);
      }
    }
    if (said.length > 0) this.state = { ...this.state, entries: [...this.state.entries, ...said] };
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
    if (this.keeping) this.keep();
  }

  /** What was said before the first entry: the chat asks for it when one scrolls up to it. */
  async older(): Promise<void> {
    if (this.looksBack) return;
    this.looksBack = true;
    this.hold();
    const { round } = this;
    try {
      // The chat asks once for each first entry, so this goes on until it has them.
      for (let n = 0; !this.stopped && round === this.round; ) {
        if (this.showPage()) return;
        if (!this.hasOlder()) return this.set({ older: false });
        try {
          const first = this.state.entries[0]?.id;
          await this.dig();
          // A page can have no message in it, and more before it.
          if (this.state.entries[0]?.id !== first) return;
        } catch {
          await wait(Math.min(LONGEST_WAIT_MS, FIRST_WAIT_MS * 2 ** n++));
        }
      }
    } finally {
      this.looksBack = false;
    }
  }

  /** Somebody scrolls or types: what is only fetched to be kept can wait. */
  hold() {
    this.busyTill = Date.now() + QUIET_MS;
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
   * Sends once. 'taken-back': its writer took it back meanwhile, so it leaves the list, and its
   * words are the caller's to keep; to go after all they need a new id. The id is the client's own: 8 to 64 of a-z, 0-9 and "-". To a watched agent
   * it is meant for what one looked at when one sent it, however long it takes to arrive.
   */
  async send(id: string, text: string, seen = this.state.watched?.session, given?: FleetFile[]): Promise<Outcome> {
    const old = this.state.entries.find((entry) => entry.id === id);
    const files = given ?? old?.files;
    if (old?.sent === 'sending') return { ok: true };
    if (old) this.edit(id, { sent: 'sending' });
    else this.add({ id, role: 'user', text, at: Date.now(), done: true, sent: 'sending', ...this.byClock(), ...(files?.length ? { files } : {}) });

    // Whoever presses again wants it to go after all.
    this.askedBack.delete(id);
    const tries = this.triesOf(files);
    let ended: Outcome | undefined;
    let outcome: Outcome = { ok: false, why: 'lost' };
    let queued = false;
    for (let n = 0; n < tries; n++) {
      if (n > 0) {
        await wait(FIRST_WAIT_MS * 2 ** n);
        ended = await this.endOf(id);
        if (ended) break;
      }
      outcome = await this.post('/messages', this.words(id, text, seen, files), (body) => {
        const { message: server, queued: waits } = body as { message?: unknown; queued?: unknown };
        queued = Boolean(waits);
        if (typeof server === 'string' && !this.names.has(server)) this.names.set(server, id);
      });
      if (outcome.ok || outcome.why !== 'lost') break;
    }
    // Refused at its only try, so it is not there. After one that was lost it could be.
    if (tries === 1 && isNoId(outcome)) outcome = await this.post('/messages', { text });
    // Without ids nobody may send it twice, but it can be there: the stream shows it.
    if (!ended && !outcome.ok && outcome.why === 'lost') {
      await wait(DOUBT_MS);
      ended = await this.endOf(id);
      if (!ended && this.sentOf(id) !== 'sending') return { ok: true };
    }
    if (ended) outcome = ended;
    if (outcome.ok) {
      if (this.sentOf(id) === 'sending') this.edit(id, { sent: queued ? 'waiting' : 'sent' });
    } else if (outcome.why === 'taken-back') this.drop(id);
    else this.edit(id, { sent: 'failed' });
    if (this.options.watch && !outcome.ok && outcome.why === 'closed') void this.about().catch(() => {});
    return outcome;
  }

  /**
   * A message of an earlier run that did not go: it stands there as one that failed, unless it
   * is in the list after all. `at` is when it was first sent. Without it the caller has looked:
   * of what is in the list nothing is it, however new, and only what arrives from now on can be.
   * `ahead` is what `ChatState.ahead` was at `at`: the phone's clock may have been set since.
   */
  unsent(id: string, text: string, files: FleetFile[], at?: number, ahead = this.clock.ahead) {
    if (this.state.queue?.some(({ client }) => client === id)) return;
    const mine = unsentEntry(id, text, files, at, ahead);
    // One that was sent in this run has an id of its own, and is another.
    const own = new Set([...this.names].flatMap(([server, name]) => (server === name ? [] : [name])));
    const { entries } = this.state;
    if (entries.some((entry) => entry.id === id || this.found.get(entry.id) === id)) return;
    const looked = at === undefined && this.state.loaded;
    const there = entries.find(
      (entry) =>
        !looked && entry.role === 'user' && entry.sent === 'sent' && !own.has(entry.id) && !this.found.has(entry.id) && this.arrived(mine, entry, entry.at),
    );
    if (there) this.found.set(there.id, id);
    else this.add(mine);
  }

  /** A message that could not be sent, away from the list: its text goes back to the field. */
  drop(id: string) {
    this.set({ entries: this.state.entries.filter((entry) => entry.id !== id) });
  }

  /**
   * How the sending of a message ends that was asked back or put away meanwhile: it does not go
   * once more by itself, also when nobody knows whether the server let go of it. Undefined when
   * nobody asked, or when the server said that it has it still.
   */
  private async endOf(id: string): Promise<Outcome | undefined> {
    const said = await this.askedBack.get(id);
    if (!said) return undefined;
    if (said.ok) return { ok: false, why: 'taken-back' };
    return said.why === 'closed' ? undefined : { ok: false, why: 'lost' };
  }

  /** Asks the server to let go of a message in `queue`. */
  private async letGo(id: string, ask: () => Promise<Outcome>): Promise<Outcome> {
    const { mine, client = this.names.get(id) } = this.state.queue?.find((one) => one.id === id) ?? {};
    const asked = ask();
    if (mine && client) this.askedBack.set(client, asked);
    const outcome = await asked;
    if (outcome.ok) this.waits((this.state.queue ?? []).filter((one) => one.id !== id));
    return outcome;
  }

  /**
   * Takes back a message of one's own that waits in `queue`, by the id it has there, or puts away
   * one that did not go. 'closed': it is on its way in already. If it is still being sent, no
   * further try of it is made, and `send` answers 'taken-back'.
   */
  async takeBack(id: string): Promise<Outcome> {
    return this.letGo(id, () => this.post(`/messages/${encodeURIComponent(id)}`, undefined, undefined, 'DELETE'));
  }

  /**
   * Takes a message with `out` out of the session's input box, where it stands unsent. When it
   * cannot be, `text` says why: somebody is at the terminal, or something stands beside it.
   */
  async takeOut(id: string): Promise<Outcome> {
    return this.letGo(id, () => this.post(`/messages/${encodeURIComponent(id)}/out`, {}));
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
      this.toldQueue = false;
      try {
        const { signal } = control;
        const whole = !this.state.loaded || this.stale;
        // What a watched agent does now decides whether what is here still counts.
        if (whole) await Promise.all([this.history(signal), this.about(signal)]);
        else if (this.options.watch) await this.about(signal);
        if (!this.caught) await this.catchUp(signal);
        void this.fill();
        const goesOn = this.polls ? this.poll(signal) : this.stream(control);
        // What was kept is shown already: who one is here, and what one may, comes beside it.
        await (this.state.session || this.options.watch
          ? goesOn
          : Promise.all([goesOn, this.about(signal)]));
        // It ended in good order: fleetd restarts, or a proxy had enough.
        await this.rest(FIRST_WAIT_MS);
      } catch (error) {
        if (this.stopped) return;
        if (error instanceof Closed) {
          // Not to be read here either, by who may not or when it is gone; a sign-in that has
          // run out says nothing about that.
          const once = error.over && this.shelf?.refuse() === false;
          if (error.over && !once) this.forget();
          const entries = error.over ? this.state.entries.filter(({ id, sent }) => sent && !this.marks.has(id)) : this.state.entries;
          this.set({ connection: error.connection, entries, asksAgain: once || undefined, ...(error.over ? { older: undefined, question: undefined, answered: undefined, queue: own(this.state.queue), settings: undefined } : {}) });
          if (!once) return;
          this.hidden();
          await this.rest(REFUSED_MS);
          continue;
        }
        // At once, unless that is all it ever says.
        if (error instanceof Anew) {
          const again = Date.now() - this.staleAt < ANEW_MS;
          if (error.far && !again) {
            this.staleAt = Date.now();
            this.caught = false;
          } else this.outdated();
          if (!again) continue;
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

  private async about(signal?: AbortSignal): Promise<void> {
    const was = this.state.watched?.session;
    const response = await this.ask(this.path(''), { signal });
    this.check(response.status);
    const body: unknown = await response.json();
    if (!this.options.watch) {
      const session = body as FleetSession;
      this.set({ session, settings: session.settings });
      return this.keepSoon();
    }
    const next = body as Watched & { question?: FleetQuestion };
    const { watched } = this.state;
    // The stream was faster: this may be about what is over.
    if (watched?.session !== was) return this.about(signal);
    // It began something else while nobody listened.
    if (watched && watched.session !== next.session) {
      this.place = '';
      this.begin(next);
    }
    const { question, ...about } = next;
    this.set({ watched: about, ...(question?.questions?.length ? { question } : {}) });
    this.keepSoon();
  }

  private words(id: string, text: string, seen?: string, files?: FleetFile[]) {
    const said = { text, ...(files?.length ? { files: files.map((file) => file.id) } : {}) };
    if (this.options.watch) return { ...said, request: id, seen };
    return { ...said, ...(this.takesIds(files) ? { id } : {}), queue: true };
  }

  /** One that takes files takes an id with them, for a session on the host too. */
  private takesIds = (files?: FleetFile[]) => this.options.ids || Boolean(files?.length);

  /**
   * How often a message goes by itself while its answer is lost. Words alone to a session on the
   * host go once: fleetd has the ids of those in memory only, so after a restart between two tries
   * it would paste them twice. Whoever presses again sends them with the same id.
   */
  private triesOf(files?: FleetFile[]) {
    const { session, watch } = this.options;
    // fleetd itself tells a chat with an agent by this start of its id.
    const host = !watch && !session.startsWith('agent-');
    return this.takesIds(files) && (!host || files?.length) ? 3 : 1;
  }

  /** The agent began something else: nothing of the last thing stays. */
  private begin(next: Partial<Watched>) {
    const { watched } = this.state;
    this.names.clear();
    this.unmark();
    this.cursor = '';
    this.before = false;
    this.joins(undefined);
    this.caught = true;
    this.anew();
    this.forget(true);
    this.set({
      entries: [],
      older: undefined,
      question: undefined,
      answered: undefined,
      thinking: undefined,
      watched: { agent: this.options.session, can: watched?.can, ...next, why: next.why ?? '' },
    });
  }

  /** The end of what was said, or on an older server all of it; then in one step on the screen. */
  private async history(signal: AbortSignal): Promise<void> {
    const { round } = this;
    const all: FleetMessage[] = [];
    let cursor = '';
    let older: string | undefined;
    let page: Page;
    do {
      page = await this.page(cursor, { last: PAGE }, signal);
      if (page.anew || isAnother(cursor, page.cursor)) throw new Anew();
      older ??= page.older;
      all.push(...page.messages);
      cursor = page.cursor || cursor;
    } while (page.more);
    // It began something else in the meantime.
    if (round !== this.round) return this.history(signal);

    // An older server gives all of it: only the end is shown, the rest is kept.
    const rest = all.splice(0, Math.max(0, all.length - PAGE));
    this.together(() => {
      const waits = this.state.entries.filter(({ id, sent }) => sent && !this.marks.has(id));
      this.anew();
      this.unmark();
      this.state = { ...this.state, loaded: false, entries: waits };
      for (const message of all) this.take(message, { listed: true });
      this.reached(cursor);
      this.before = rest.length > 0 || older || false;
      this.joins(undefined);
      this.caught = true;
      // What is on its way stands after all that was there before.
      const { entries } = this.state;
      const own = ({ id }: Entry) => !this.marks.has(id);
      this.stale = false;
      this.set({
        loaded: true,
        asksAgain: undefined,
        older: this.before !== false,
        connection: 'live',
        entries: [...entries.filter((entry) => !own(entry)), ...entries.filter(own)],
      });
      if (page.status) this.status({ status: page.status });
    });
    // What was kept is of the conversation as it was.
    this.forget(true);
    if (all.length > 0) this.keepSoon(0);
    if (rest.length > 0 && this.shelf) void this.digs(this.putAway(rest, older || false));
  }

  /** What came while the chat was closed. A lot of it goes to the shelf, and only its end into the list. */
  private async catchUp(signal: AbortSignal): Promise<void> {
    const { round } = this;
    const came: FleetMessage[] = [];
    let { cursor } = this;
    let page: Page;
    let n = 0;
    do {
      page = await this.page(cursor, {}, signal);
      if (page.anew || isAnother(cursor, page.cursor) || n++ === FAR) throw new Anew();
      came.push(...page.messages);
      cursor = page.cursor || cursor;
    } while (page.more);
    if (round !== this.round) return;

    this.place = '';
    if (came.length <= PAGE || !this.shelf)
      this.together(() => {
        for (const message of came) this.take(message, { listed: true });
        this.reached(cursor);
      });
    else if (!(await this.renew(came, cursor))) return;
    this.caught = true;
    if (page.status) this.status({ status: page.status });
  }

  private async renew(came: FleetMessage[], cursor: string): Promise<boolean> {
    const { round, shelf } = this;
    const over = () => this.stopped || round !== this.round;
    while (this.keep()) {
      await wait(0);
      if (over()) return false;
    }
    // What came is joined to the shelf only if that ends where the list does. It does not when a
    // message of one's own waits in the list, or when another line has written.
    const base = shelf?.read();
    if (!base || base.cursor !== this.cursor) throw this.fromTheEnd();
    const known = new Set(base.entries.map(({ id }) => id));
    const entries = [...base.entries];
    for (const message of came) if (!known.has(message.id)) entries.push(this.made(message));
    while (shelf?.write({ entries, cursor, older: this.before, ...this.beside() })) {
      await wait(0);
      if (over()) return false;
    }
    const kept = shelf?.read();
    if (kept?.cursor !== cursor) throw this.fromTheEnd();
    // One's own that the server has are in there under its names.
    const open = this.state.entries.filter(({ id, sent }) => sent && !this.marks.has(id));
    const found = new Set<string>();
    const there = new Set<FleetMessage>();
    for (const mine of open.filter(({ sent }) => sent !== 'failed'))
      for (const one of came) if (one.role === 'user' && this.isOne(mine, one)) this.found.set(one.id, mine.id) && found.add(mine.id) && there.add(one);
    // Each message is one that failed at most once: the other one with these words did not arrive.
    for (const mine of open.filter(({ sent }) => sent === 'failed')) {
      const one = came.find((it) => it.role === 'user' && !there.has(it) && !this.names.has(it.id) && this.arrived(mine, it, Date.parse(it.time)));
      if (one) this.found.set(one.id, mine.id) && found.add(mine.id) && there.add(one);
    }
    const waits = open.filter(({ id }) => !found.has(id));
    this.anew();
    // What was said in this run stays taken: another one with the same words is not it.
    for (const [server, name] of this.names) if (server !== name) this.found.set(server, name);
    this.names.clear();
    this.unmark();
    this.cursor = cursor;
    this.before = kept.older;
    this.joins(shelf?.stock());
    this.set({ entries: [...kept.entries.map((entry) => this.shown(entry)), ...waits], older: this.hasOlder() });
    return true;
  }

  /** The list is read again from its end, at once: it is not the server that is at a loss. */
  private fromTheEnd(): Anew {
    this.staleAt = 0;
    return new Anew();
  }

  private async poll(signal: AbortSignal) {
    // The answer to a long one can be most of a minute away.
    if (this.state.connection !== 'live') {
      await this.goOn(0, signal);
      this.live();
    }
    for (;;) {
      await this.goOn(HOLD_S, signal);
      this.live();
    }
  }

  /** What came since, by a request. */
  private async goOn(hold: number, signal: AbortSignal) {
    const { round } = this;
    const page = await this.page(this.cursor, { hold }, signal);
    if (round !== this.round) return;
    if (page.anew || isAnother(this.cursor, page.cursor)) throw new Anew();
    this.together(() => {
      for (const message of page.messages) this.take(message, { listed: true });
      this.reached(page.cursor);
      if (page.status && !page.more) this.status({ status: page.status });
    });
  }

  private async page(
    after: string,
    { hold = 0, last, before }: { hold?: number; last?: number; before?: string },
    signal?: AbortSignal,
  ): Promise<Page> {
    const query = new URLSearchParams();
    if (after) query.set('after', after);
    if (before) query.set('before', before);
    if (last && !after) query.set('last', String(last));
    if (hold) query.set('wait', String(hold));
    const response = await this.ask(`${this.path('/messages')}?${query}`, {
      signal,
      timeoutMs: (hold + 15) * 1000,
    });
    // It does not know this place, and says so with a refusal: a fleetd of another version.
    if (response.status === 400 && (after || before)) throw new Anew();
    this.check(response.status);
    await this.options.settled;
    const page = (await response.json()) as Partial<Page>;
    // Not every `ask` ends when it is told to.
    if (signal?.aborted) throw new Error('aborted');
    // It is all that waits now, whichever messages were asked for. A stream that told it is newer.
    if (!this.options.watch && !this.toldQueue) this.waits(page.queue ?? []);
    return { ...page, messages: page.messages ?? [] };
  }

  // ------------------------------------------------------------------------- what is older

  /** The shelf, if what is before the list can be found by its pages. */
  private joined(): Stock | undefined {
    const stock = this.shelf?.stock();
    return stock && stock.name === this.pages && this.low >= stock.cut ? stock : undefined;
  }

  /** The list begins where the end of the shelf does, or with that page. */
  private joins(stock: Stock | undefined, low = stock?.to ?? 0) {
    this.pages = stock?.name;
    this.low = low;
  }

  private hasOlder(): boolean {
    const stock = this.joined();
    return stock ? this.low > stock.from || stock.older !== false : this.before !== false;
  }

  /** The page before the list, from the shelf. */
  private showPage(): boolean {
    const page = this.joined() && this.shelf?.page(this.low - 1);
    if (!page) return false;
    this.low -= 1;
    const stock = this.joined();
    this.before = stock && this.low === stock.from ? stock.older : true;
    this.prepend(page);
    return true;
  }

  private prepend(entries: KeptEntry[]) {
    const known = this.known();
    const older = entries.filter(({ id }) => !known.has(id)).map(({ cursor, ...entry }): Entry => entry);
    this.oldest -= older.length;
    const cursors = new Map(entries.map(({ id, cursor }) => [id, cursor]));
    older.forEach(({ id }, i) => {
      this.names.set(id, id);
      this.marks.set(id, { id, cursor: cursors.get(id), n: this.oldest + i });
    });
    this.set({ entries: [...older, ...this.state.entries], older: this.hasOlder() });
  }

  /** An entry of the shelf as the list has it. */
  private shown({ cursor, ...entry }: KeptEntry): Entry {
    this.names.set(entry.id, entry.id);
    this.mark(entry.id, entry.id, cursor);
    return entry;
  }

  /** One request for what is older: onto the shelf, or into the list when the shelf ends after it. */
  private dig(): Promise<void> {
    return this.digging ?? this.digs(this.fetchOlder());
  }

  /** One at a time: two would bring the same. */
  private digs(work: Promise<void>): Promise<void> {
    const now = work.finally(() => {
      if (this.digging === now) this.digging = undefined;
    });
    this.digging = now;
    return now;
  }

  private async fetchOlder(): Promise<void> {
    const { round, shelf } = this;
    const kept = this.joined();
    const token = kept ? kept.older : this.before;
    if (token === false) return;
    const first = kept
      ? kept.from < kept.to ? shelf?.page(kept.from) : shelf?.read()?.entries
      : this.inOrder().map(({ entry, mark }) => ({ ...entry, ...mark }));
    // That page was broken, and is gone now.
    if (!first) return;
    const front = this.inOrder()[0]?.mark.id;
    const known = new Set(first.map(({ id }) => id));
    let found: FleetMessage[];
    let older: string | boolean = false;
    try {
      const before = typeof token === 'string' ? token : first.find(({ cursor }) => cursor)?.cursor;
      const page = before ? await this.page('', { before, last: PAGE }) : undefined;
      if (page?.anew) throw new Anew();
      // One that does not say what is older did not understand, and gave its beginning.
      found = page?.older === undefined ? await this.fromTheStart(known) : page.messages;
      // The same place again would be asked for without end.
      older = (page?.older !== before && page?.older) || false;
    } catch (error) {
      if (!(error instanceof Anew)) throw error;
      // The place is gone, and so is what the line goes on from.
      if (round !== this.round) return;
      this.outdated();
      this.anew();
      this.running?.abort();
      this.pause?.go();
      return;
    }
    if (this.stopped || round !== this.round) return;
    found = found.filter(({ id }) => !known.has(id));
    if (kept && found.length > PAGE) return this.putAway(found, older, kept);
    const entries = found.slice(-PAGE).map((message) => this.made(message));
    if (found.length > PAGE) older = true;
    if (kept) {
      if (shelf?.push(entries, older, kept)) return;
      // The shelf is full: into the list, if that begins where the shelf does. Or the shelf has
      // changed, and what came is before something that is not its first any more.
      const now = this.joined();
      if (now?.name !== kept.name || now.from !== kept.from || now.older !== kept.older || this.low !== now.from) return;
    } else if (front !== this.inOrder()[0]?.mark.id) return;
    this.joins(undefined);
    this.before = older;
    this.prepend(entries);
  }

  /** Much that is older, onto the shelf in small pieces, the newest first: before `at`, or before the list. */
  private async putAway(found: FleetMessage[], older: string | boolean, at?: Stock): Promise<void> {
    const { round, shelf } = this;
    const over = () => round !== this.round || this.stopped;
    await wait(0);
    // The end of the conversation first: the rest is put before it.
    while (!at && !over() && !shelf?.stock() && this.keep()) await wait(0);
    if (over()) return;
    let before = at ?? this.joined();
    for (let end = found.length; end > 0; end -= PAGE) {
      const piece = found.slice(Math.max(0, end - PAGE), end).map((message) => this.made(message));
      if (!before || !shelf?.push(piece, end > PAGE || older, before)) return;
      before = shelf.stock();
      await wait(0);
      if (over()) return;
    }
  }

  /** What is older comes to the device by itself, as far as there is room for it. */
  private async fill() {
    const { shelf, round } = this;
    if (!shelf || this.options.watch || this.filling === round) return;
    this.filling = round;
    this.hold();
    for (;;) {
      await wait(FILL_MS);
      if (this.stopped || round !== this.round) return;
      const stock = shelf.stock();
      if (!stock) continue;
      if (!stock.room || stock.older === false || !this.joined()) return;
      const writing = this.state.entries.some(({ role, done }) => role === 'assistant' && !done);
      if (writing || Date.now() < this.busyTill || this.state.connection !== 'live') continue;
      // The line itself sees what is wrong.
      await this.dig().catch(() => wait(LONGEST_WAIT_MS));
    }
  }

  /** An older server only reads forward: from its beginning up to what is here. */
  private async fromTheStart(known: Set<string>): Promise<FleetMessage[]> {
    const found: FleetMessage[] = [];
    for (let cursor = '', more = true; more; ) {
      const page = await this.page(cursor, {});
      if (cursor && isAnother(cursor, page.cursor)) throw new Anew();
      for (const message of page.messages) {
        if (known.has(message.id)) return found;
        found.push(message);
      }
      more = page.more ?? false;
      cursor = page.cursor ?? '';
    }
    // What is here is not in there: it is of another conversation.
    throw new Anew();
  }

  /** What the server calls all that is here. */
  private known = () =>
    new Set(this.state.entries.flatMap(({ id, role }) => this.marks.get(id)?.id ?? (role === 'tool' ? id : [])));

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
      // With `last` it says so when much more than that came since: then the end of it is read.
      const query = new URLSearchParams({ last: String(LAST) });
      if (after) query.set('after', after);
      const asked = Date.now();
      const response = await this.options.open(`${this.path('/stream')}?${query}`, {
        headers: { accept: 'text/event-stream' },
        signal,
      });
      this.timed(response.headers, asked);
      const kind = response.headers.get('content-type') ?? '';
      if (response.status === 404 || (response.ok && !kind.includes('text/event-stream'))) {
        // No such session, or a server that has no stream yet: /messages knows which.
        await this.goOn(0, signal);
        this.live();
        this.polls = true;
        return;
      }
      if (response.status === 400 && after) throw new Anew();
      this.check(response.status);
      if (!response.body) throw new Error('no body');
      const reader = response.body.getReader();
      const events = new EventReader();
      // Told again at the start of a stream, if it is still so.
      this.thinks(false);
      this.live();
      for (;;) {
        const { done, value } = await reader.read();
        if (done || signal.aborted) return;
        alive();
        this.together(() => {
          for (const event of events.read(value)) this.hear(event);
        });
      }
    } finally {
      clearTimeout(dead);
    }
  }

  private hear({ event, data, id }: ServerEvent) {
    // The session has another transcript: a /clear, or a new start.
    if (event === 'anew') throw new Anew(true);
    if (id && event !== 'session' && isAnother(this.place || this.cursor, id)) throw new Anew();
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
        if (typeof body.cursor === 'string') this.reached(body.cursor);
        return;
      }
      case 'delta': {
        const { id: answer, text, new: anew } = body as { id: string; text: string; new?: boolean };
        this.thinks(false);
        this.hold();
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
        else {
          this.add({ id: use, role: 'tool', tool, text: text ?? '', at: Date.now(), done });
          this.mark(use, use, undefined);
        }
        return;
      }
      case 'queue':
        this.toldQueue = true;
        this.waits((body.messages as QueuedMessage[] | undefined) ?? []);
        return;
      case 'status':
        // What waited when the line was cut does not any more.
        if (!this.toldQueue && !this.options.watch) this.waits([]);
        this.toldQueue = true;
        this.status(body as Parameters<ChatLine['status']>[0]);
        return;
      case 'settings':
        if (this.state.session) {
          const settings = body as FleetSettings;
          this.set({ session: { ...this.state.session, settings }, settings });
          this.keepSoon();
        }
        return;
      case 'thinking':
        this.thinks(body.on === true);
        return;
      case 'question': {
        const question = body as unknown as FleetQuestion;
        if (question.questions?.length) {
          this.set({ question, answered: undefined });
          return;
        }
        if (this.state.question?.id === question.id) this.set({ question: undefined });
        // Who it was may come a moment later, for the same question.
        const { id: over, answered, by, answer } = body as { id: string; answered?: boolean; by?: Writer; answer?: string };
        if (answered && !this.state.question) this.set({ answered: { question: over, ...(by ? { by } : {}), ...(answer ? { answer } : {}) } });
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

  /**
   * All that waits, as the server has it now. One's own is there and no longer among the entries,
   * where it only stood until the server had it; it comes back under the same id once it is in.
   */
  private waits(all: QueuedMessage[]) {
    const there = ({ id }: QueuedMessage) => this.marks.has(this.names.get(id) ?? id);
    // One that did not go, and is just being sent again under the same id, is an entry again.
    const again = ({ client, state }: QueuedMessage) =>
      !!client && !['waiting', 'going', 'sent'].includes(state) && this.sentOf(client) === 'sending';
    const queue = all.filter((one) => !there(one) && !again(one));
    // It went in, and its message is a moment behind. Of one that stood in the box nobody knows: it may have been taken out.
    for (const [n, one] of (this.state.queue ?? []).entries())
      if (['going', 'sent'].includes(one.state) && one.why !== 'stands' && !there(one) && !all.some(({ id }) => id === one.id)) {
        queue.splice(n, 0, { ...one, state: 'sent', why: undefined, place: undefined });
        setTimeout(() => this.gone(one.id), LINGER_MS);
      }
    if (queue.length === 0 && !this.state.queue) return;
    const mine = new Set<string>();
    for (const { id, client, mine: own, text } of queue) {
      // Without an id of one's own it is the text that says which one it is.
      const entry =
        client ??
        (own
          ? this.state.entries.find((one) => one.sent && !this.marks.has(one.id) && !mine.has(one.id) && this.same(one.text, text))?.id
          : undefined);
      if (!entry) continue;
      mine.add(entry);
      this.names.set(id, entry);
    }
    const entries = this.state.entries.filter(({ id }) => !mine.has(id) || this.marks.has(id));
    this.set({
      queue: queue.length > 0 ? queue : undefined,
      ...(entries.length < this.state.entries.length ? { entries } : {}),
    });
  }

  /** It is in the chat now, or nothing more is known of it. */
  private gone(id: string) {
    const queue = this.state.queue?.filter((one) => one.id !== id);
    if (!queue || queue.length === this.state.queue?.length || this.stopped) return;
    this.set({ queue: queue.length > 0 ? queue : undefined });
  }

  private waitedFor() {
    if (!this.state.entries.some(({ sent }) => sent === 'waiting')) return;
    this.set({
      entries: this.state.entries.map((entry) =>
        entry.sent === 'waiting' ? { ...entry, sent: 'sent' } : entry,
      ),
    });
    this.keepSoon();
  }

  /** A whole message: a new one, the end of one that was arriving, or one of one's own. */
  private take(message: FleetMessage, { listed = false } = {}) {
    const { id: server, role, tool, state, cursor } = message;
    const { text, by } = this.options.watch ? signed(message) : message;
    const at = Date.parse(message.time) || Date.now();
    const sent = role === 'user' ? (state === 'waiting' ? 'waiting' : 'sent') : undefined;
    const known = this.names.get(server) ?? server;
    let old = this.state.entries.find((entry) => entry.id === known);
    // One's own comes back under the server's name: the same bubble, not a second one.
    if (!old && role === 'user') {
      const taken = new Set(this.names.values());
      // One that failed can still turn out to be there. A list that is read again has what was
      // said before it too, and the same words there are another message.
      const news = this.state.loaded && this.caught;
      old = this.state.entries.find(
        (entry) =>
          entry.sent &&
          !taken.has(entry.id) &&
          (news || entry.sent !== 'failed'
            ? this.isOne(entry, { ...message, text }) && (entry.sent !== 'failed' || this.alike(entry, message))
            : !this.names.has(server) && this.arrived(entry, { ...message, text }, at)),
      );
    }
    // A list calls an agent's answer by another name than the stream did.
    if (!old && listed && role === 'assistant')
      old = this.state.entries.find((entry) => entry.role === 'assistant' && !entry.done);
    const own = old?.role === 'user' && this.same(old.text, text) ? old.text : text;
    const entry: Entry = { id: old?.id ?? known, role, text: own, at, done: true };
    if (tool) entry.tool = tool;
    if (message.files?.length) entry.files = message.files;
    if (sent) entry.sent = sent;
    if (by) entry.by = by;
    // The stream calls an agent's answer by its number, a list by the place it is at.
    const called = role === 'assistant' && cursor && /^answer-\d+$/.test(server) ? cursor : server;
    this.names.set(server, entry.id).set(called, entry.id);
    this.mark(entry.id, called, cursor);
    this.gone(server);
    if (old && this.state.loaded) this.edit(old.id, entry);
    else {
      // The history comes in order.
      const others = old ? this.state.entries.filter(({ id }) => id !== entry.id) : this.state.entries;
      this.set({ entries: [...others, entry] });
    }
    this.keepSoon();
  }

  /** A message that only goes to the shelf, or before the list: under the server's own name. */
  private made(message: FleetMessage): KeptEntry {
    const { id, role, tool, cursor } = message;
    const { text, by } = this.options.watch ? signed(message) : message;
    const entry: KeptEntry = { id, role, text, at: Date.parse(message.time) || Date.now(), done: true };
    if (tool) entry.tool = tool;
    if (message.files?.length) entry.files = message.files;
    if (role === 'user') entry.sent = 'sent';
    if (by) entry.by = by;
    if (cursor) entry.cursor = cursor;
    return entry;
  }

  private mark(entry: string, id: string, cursor: string | undefined) {
    const n = this.marks.get(entry)?.n;
    const mark = { id, cursor, n: n ?? (this.newest?.n ?? 0) + 1 };
    this.marks.set(entry, mark);
    if (n === undefined || n === this.newest?.n) this.newest = mark;
  }

  /** What is on its way for the list as it was is void, and nobody waits for it. */
  private anew() {
    this.round += 1;
    this.digging = undefined;
  }

  private unmark() {
    this.marks.clear();
    this.newest = undefined;
    this.oldest = 0;
  }

  /**
   * What the server has, in its order. In the list one's own message stands where it was
   * written, before an answer that the server had first: cut there, one of them would be lost.
   */
  private inOrder() {
    return this.state.entries
      .flatMap((entry) => {
        const mark = this.marks.get(entry.id);
        return mark ? [{ entry, mark }] : [];
      })
      .sort((one, other) => one.mark.n - other.mark.n);
  }

  /** All up to here is in the list: one goes on from it, now or the next time. */
  private reached(cursor: string | undefined) {
    if (!cursor || cursor === this.cursor) return;
    this.cursor = cursor;
    const mark = this.newest;
    if (!mark || mark.cursor === cursor) return;
    mark.cursor = cursor;
    this.keepSoon();
  }

  // ------------------------------------------------------------------------- what is kept

  private keepSoon(ms = KEEP_MS) {
    if (!this.shelf || this.stopped) return;
    if (ms < KEEP_MS) clearTimeout(this.keeping);
    if (ms < KEEP_MS || !this.keeping) this.keeping = setTimeout(() => this.keep(), ms);
  }

  /**
   * Only what the server has, whole, and up to a place one can go on from. What comes after
   * that place comes again the next time, so nothing is lost by leaving it out. True: it was
   * too much for one go, and goes on by itself, also when the chat was left.
   */
  private keep(): boolean {
    clearTimeout(this.keeping);
    this.keeping = undefined;
    const { loaded } = this.state;
    if (!this.shelf || !loaded || this.stale) return false;
    const all: KeptEntry[] = [];
    let whole = 0;
    for (const { entry, mark } of this.inOrder()) {
      // Nobody tells a second time when it is with the agent, but whoever reads it again.
      if (entry.sent === 'waiting') break;
      all.push(this.kept(entry, mark));
      if (mark.cursor) whole = all.length;
    }
    const cursor = all[whole - 1]?.cursor;
    if (!cursor) return false;
    const was = this.shelf.stock()?.name;
    const more = this.shelf.write({ entries: all.slice(0, whole), cursor, older: this.before, ...this.beside() });
    const stock = this.shelf.stock();
    // A shelf that this list began: all of the list is on it.
    if (stock && stock.name !== was) this.joins(stock, 0);
    if (more) this.keeping = setTimeout(() => this.keep(), 0);
    return more;
  }

  /** What is kept with the messages. */
  private beside(): Pick<Kept, 'of' | 'settings'> {
    const { settings, watched } = this.state;
    return this.options.watch ? { of: watched?.session, settings: watched?.settings } : { settings };
  }

  /** The same object again for an entry that did not change: it is written out only once. */
  private kept(entry: Entry, mark: Mark): KeptEntry {
    const old = this.written.get(entry);
    if (old && old.cursor === mark.cursor) return old;
    const next: KeptEntry = { ...entry, id: mark.id, done: true };
    if (mark.cursor) next.cursor = mark.cursor;
    this.written.set(entry, next);
    return next;
  }
  private written = new WeakMap<Entry, KeptEntry>();

  /** Away from the device. `goesOn`: what comes next is kept again. */
  private forget(goesOn = false) {
    clearTimeout(this.keeping);
    this.keeping = undefined;
    this.shelf?.forget();
    if (!goesOn) this.shelf = undefined;
  }

  /** Nothing of it is on the screen, and what is on its way for it is void: it is read as if for the first time. */
  private hidden() {
    clearTimeout(this.keeping);
    this.keeping = undefined;
    this.outdated();
    this.anew();
    this.before = false;
    this.joins(undefined);
  }

  /** What is here stays on the screen until what the server has now is read. */
  private outdated() {
    this.stale = true;
    this.staleAt = Date.now();
    this.cursor = '';
    this.place = '';
  }

  /** What one told an agent comes back with a line of the fleet's own before it. */
  /** Files have names of their own; without them it is the text that says which one it is. */
  private isOne(mine: Entry, theirs: Pick<FleetMessage, 'text' | 'files'>) {
    if (mine.files?.length && theirs.files?.length) {
      const there = new Set(theirs.files.map(({ id }) => id));
      return mine.files.every(({ id }) => there.has(id));
    }
    // Of a message without words nothing else says which one it is.
    if (!mine.text.trim() && mine.files?.length) return false;
    return this.same(mine.text, theirs.text);
  }

  /** Whether one that failed is this one of the server's all the same: not one from before it was sent. `at` is by the server's clock. */
  private arrived(mine: Entry, theirs: Pick<FleetMessage, 'text' | 'files'>, at: number) {
    return this.isOne(mine, theirs) && this.alike(mine, theirs) && (Boolean(mine.files?.length) || at >= mine.at + (mine.ahead ?? this.clock.ahead ?? 0) - CLOCKS_MS);
  }

  /** One that failed with files is not the same words alone, nor the other way round: it would be lost. */
  private alike(mine: Entry, theirs: Pick<FleetMessage, 'files'>) {
    return Boolean(mine.files?.length) === Boolean(theirs.files?.length);
  }

  private same(mine: string, theirs: string) {
    const [said, told] = [mine.trim(), theirs.trim()];
    return told === said || (this.options.watch === true && told.endsWith(`\n${said}`));
  }

  // -------------------------------------------------------------------------- small things

  private path = (rest: string) =>
    this.options.watch
      ? `/v1/agents/${encodeURIComponent(this.options.session)}/chat${rest}`
      : `/v1/chat/sessions/${encodeURIComponent(this.options.session)}${rest}`;

  private async ask(...[path, more]: Parameters<Ask>): Promise<Response> {
    const asked = Date.now();
    const response = await this.options.ask(path, more);
    this.timed(response.headers, asked);
    return response;
  }

  /** How far the server's clock is ahead now, for an entry with the phone's time of now. */
  private byClock() {
    const { ahead } = this.clock;
    return ahead === undefined ? {} : { ahead };
  }

  private timed(headers: Parameters<ServerClock['hear']>[0], asked: number) {
    if (this.clock.hear(headers, asked)) this.set({ ahead: this.clock.ahead });
  }

  private async post(
    rest: string,
    body: unknown,
    read?: (body: object) => void,
    method: 'POST' | 'DELETE' = 'POST',
  ): Promise<Outcome> {
    let response: Response;
    try {
      // A message to a session on the host is answered when it is in: up to a minute.
      response = await this.ask(this.path(rest), { method, body, timeoutMs: 75_000 });
    } catch {
      return { ok: false, why: 'lost' };
    }
    const said = (await response.json().catch(() => ({}))) as { error?: string; code?: string };
    if (response.ok) {
      read?.(said);
      return { ok: true };
    }
    const { status } = response;
    const why: Refusal =
      status === 409 && said.code === 'taken_back' ? 'taken-back'
      : status === 409 || status === 404 ? 'closed'
      : status === 429 ? 'limit'
      : status === 401 || status === 403 ? 'denied'
      : 'server';
    return { ok: false, why, ...(said.error ? { text: said.error } : {}) };
  }

  private check(status: number) {
    if (status === 401 || status === 403) throw new Closed('denied', status === 403);
    if (status === 404) throw new Closed('gone', true);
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
    this.changed = true;
    this.tell();
  }

  private tell() {
    if (this.quiet > 0 || !this.changed) return;
    this.changed = false;
    if (!this.stopped) this.options.onChange(this.state);
  }

  /** Many changes, one picture. */
  private together(change: () => void) {
    this.quiet += 1;
    try {
      change();
    } finally {
      this.quiet -= 1;
      this.tell();
    }
  }
}

/** What an opened chat shows before anything has been asked. */
export function keptState({ entries, older, of, settings }: Kept, session: string): ChatState {
  return {
    connection: 'connecting',
    loaded: true,
    status: 'idle',
    older: older !== false,
    entries: entries.map(({ cursor: _, ...entry }) => entry),
    ...(of === undefined ? settings && { settings } : { watched: { agent: session, session: of, ...(settings && { settings }) } }),
  };
}

/** Of an entry the server has: its name there, where one goes on after it, and its place in the server's order. */
type Mark = { id: string; cursor?: string; n: number };

type Page = {
  messages: FleetMessage[];
  cursor?: string;
  status?: SessionStatus;
  more?: boolean;
  /** What is before the first of them; an older server does not say it, and has given all. */
  older?: string;
  /** The place that was asked for is no longer good. */
  anew?: boolean;
  queue?: QueuedMessage[];
};

/** Of a chat one may not see any more, or that is gone, only what one wrote oneself stays. */
const own = (queue?: QueuedMessage[]) => {
  const mine = queue?.filter((one) => one.mine);
  return mine?.length ? mine : undefined;
};

/** The place is gone: the session was cleared, or has another transcript. */
class Anew extends Error {
  /** `far`: or so much came since that the server does not send it one by one. */
  constructor(readonly far = false) {
    super();
  }
}

/**
 * Whether two places are in different transcripts. A server that has no word for it begins
 * the new one silently from its start; "<transcript>.<byte>" is how its places look.
 */
function isAnother(was: string, is: string | undefined): boolean {
  const [of, next] = [was, is ?? ''].map((place) => /^([^.~]+)\./.exec(place)?.[1]);
  return of !== undefined && next !== undefined && of !== next;
}

class Closed extends Error {
  constructor(readonly connection: 'denied' | 'gone', readonly over: boolean) {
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
