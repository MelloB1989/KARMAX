import type { Entry, FleetSettings } from './types';

/**
 * Where an app keeps text on the device, by a key. It answers at once: what is kept is on
 * the screen in the first frame. MMKV has all four, and can encrypt what it writes.
 */
export type ChatStore = {
  get: (key: string) => string | undefined;
  set: (key: string, value: string) => void;
  remove: (key: string) => void;
  keys: () => string[];
};

/** An entry the server has, by the server's name for it, and where one goes on after it. */
export type KeptEntry = Entry & { cursor?: string };

/** The end of a session, as the screen opens with it. */
export type Kept = {
  entries: KeptEntry[];
  /** What comes after the last entry. */
  cursor: string;
  /** What is before the first: a cursor to ask for it with, or whether there is anything. */
  older: string | boolean;
  /** Of a watched agent: which session it was in. */
  of?: string;
  /** What it answers with, for the first frame: what one may is asked again beside it. */
  settings?: FleetSettings;
};

export type Whose = { address: string; login: string };

/** `session` and `all` are bytes; `sessions` is how many. */
export type CacheLimits = { session: number; all: number; sessions: number };
const LIMITS: CacheLimits = { session: 2 << 20, all: 10 << 20, sessions: 40 };

/**
 * A session is its end, which the first frame reads, and pages of what is before it. Each is
 * small enough to be read or written between two frames.
 */
const END = { entries: 60, bytes: 64 << 10 };
const PAGE = { entries: 30, bytes: 32 << 10 };
/** So many pages are written in one go. */
const AT_ONCE = 3;

const ALL = 'fleet-chat.';
/** The number is the format's: what an app of another version wrote is thrown away. */
const FORMAT = `${ALL}4.`;
const WHOSE = `${FORMAT}whose`;
/** In the store no two are alike, so that a piece that could not be removed is never read as another's. */
const aName = () => `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 12)}`;

/** What is kept of what is before the end: the pages `from` to `to`, that one not. */
export type Stock = {
  /** The pages are numbered anew under another name. */
  name: string;
  from: number;
  to: number;
  /** What is before the first page. */
  older: string | boolean;
  /** Whether more of it may be fetched only to be kept. */
  room: boolean;
  /**
   * Pages before this one went once. Their numbers may be used again, for other pieces: a list
   * that goes further back than this is not joined to the shelf any more.
   */
  cut: number;
};

/** One conversation's place in the cache. Once the cache is somebody else's it is dead. */
export type Place = {
  read: () => Kept | undefined;
  /**
   * The conversation from any point in its end, or before it, up to now. True: it was too much
   * for one go, and is to be called again; until then the device has what it had.
   */
  write: (kept: Kept) => boolean;
  stock: () => Stock | undefined;
  page: (n: number) => KeptEntry[] | undefined;
  /** What was said just before all that was kept at `at`. False: something else is before it by now, or there is no place. */
  push: (entries: KeptEntry[], older: string | boolean, at: Stock) => boolean;
  forget: () => void;
  /**
   * The server does not let it be read. Once can be a mistake: nothing of it is given out until
   * it is written anew. True: it was refused a minute before too, or there was nothing, and it is
   * gone. While nobody knows who looks no refusal counts.
   */
  refuse: () => boolean;
};

/** A refusal within this time of the first one is still the same mistake. */
const STILL_REFUSED_MS = 60_000;

/**
 * What was said in the sessions one has opened, on the device. An app has one, for as
 * long as it runs, and says whose they are:
 *
 *     const cache = new ChatCache(store);
 *     cache.use({ address, login });   // signed in; another login or address empties it
 *     cache.use(undefined);            // signed out: all of it is gone
 *
 * Until the first `use` it is empty, and what is on the device stays there.
 * What a watched agent says is never written: it is in memory until the app ends.
 */
export class ChatCache {
  private whose: string | undefined;
  /** It is not known who looks: nothing is read or written, and nothing is lost. */
  private rests = false;
  /** Goes up when all that was is void: a line that still runs may not write any more. */
  private round = 0;
  private disk: Box;
  private memory: Box;
  private limits: CacheLimits;
  /** How often a session was taken away: a line that still has it open may not write it again. */
  private gone = new Map<string, number>();
  private places = 0;

  constructor(store: ChatStore, limits: Partial<CacheLimits> = {}) {
    this.limits = { ...LIMITS, ...limits };
    this.disk = new Box(store, this.limits);
    this.memory = new Box(inMemory(), this.limits);
  }

  /** Whose messages are kept from now on. Those of anybody else are removed first. */
  use(whose: Whose | undefined) {
    this.rests = false;
    const next =
      whose && JSON.stringify([whose.address.trim().replace(/\/+$/, ''), whose.login.trim()].map((s) => s.toLowerCase()));
    if (next !== undefined && next === this.whose) return;
    this.round += 1;
    this.whose = undefined;
    this.disk.shelves.clear();
    this.memory = new Box(inMemory(), this.limits);
    if (next === undefined) return void this.disk.sweep('');
    // Each time one signs in, what is kept has another name in the store.
    let name = nameOf(this.disk.get(WHOSE), next);
    if (name === undefined) {
      name = aName();
      // Nothing is kept beside what is left of somebody else, nor without its owner's name.
      if (!this.disk.sweep('') || !this.disk.set(WHOSE, JSON.stringify([next, name]))) return;
    }
    this.disk.name = `${FORMAT}${name}.`;
    this.disk.sweep(this.disk.name, WHOSE);
    this.disk.tidy();
    this.whose = next;
  }

  /** For as long as nobody knows who looks. The next `use` of the same person finds all of it again. */
  rest() {
    this.rests = true;
  }

  /** The person took a chat away, or it is known to be gone. */
  forget(session: string) {
    this.gone.set(session, (this.gone.get(session) ?? 0) + 1);
    this.memory.drop(session);
    this.disk.drop(session);
  }

  /**
   * The whole list as the server has it now: what is no longer in it goes from here too. A list
   * may be short once, so a session goes when it is missing in two of them, one after the other,
   * also when the app ended between the two.
   */
  keepOnly(sessions: string[]) {
    if (this.whose === undefined || this.rests) return;
    const there = new Set(sessions);
    const missing = this.disk.order().flatMap(([session]) => (there.has(session) ? [] : [session]));
    const before = this.disk.missed();
    const gone = missing.filter((session) => before.includes(session));
    for (const session of gone) this.disk.drop(session);
    this.disk.miss(missing.filter((session) => !gone.includes(session)));
  }

  /** The place of a session, or with `watch` of an agent's slot. */
  place(session: string, watch = false): Place {
    const { round } = this;
    const gone = this.gone.get(session);
    const by = ++this.places;
    const box = watch ? this.memory : this.disk;
    const counts = () => round === this.round && gone === this.gone.get(session) && this.whose !== undefined;
    const shelf = () => (counts() && !this.rests ? box.shelf(session) : undefined);
    return {
      read: () => shelf()?.read(),
      write: (kept) => shelf()?.write(kept, by) ?? false,
      stock: () => shelf()?.stock(),
      page: (n) => shelf()?.page(n),
      push: (entries, older, at) => shelf()?.push(entries, older, at) ?? false,
      forget: () => void (shelf() && box.drop(session)),
      refuse: () => shelf()?.refuse() ?? !(counts() && this.rests),
    };
  }
}

// ---------------------------------------------------------------------------- one session

type Head = Kept & {
  /** Of its pages: begun anew, they are others. */
  name: string;
  from: number;
  /** The bytes of each page, from `from` on. */
  sizes: number[];
  /** The last entry that is in a page. */
  last?: string;
  /** When the server refused it first since it was written. */
  refusedAt?: number;
};

/** What is written of the next head: pages after those of the head, which nobody reads yet. */
type Draft = Pick<Head, 'name' | 'sizes' | 'last' | 'older' | 'of'> & {
  /** The entry it begins with, when there is no head yet. */
  first: string;
  /** Whose it is: the place that was taken last goes first, or two would begin anew for ever. */
  by: number;
};

/**
 * The truth is `head`: the last whole state, the same here and on the device. It is only ever
 * replaced by another whole one, in `save`. All that reads (`read`, `stock`, `page`) and `push`
 * see nothing else, so one may leave the chat, or the app may end, between any two writes.
 *
 * Several lines may have the same shelf, and each may be behind it. So a list is joined to it by
 * the ids in it, never by what the line believes to be there, and one that does not fit is not kept.
 */
class Shelf {
  /** Null: not looked for yet. */
  private head: Head | undefined | null = null;
  /** The end of the numbers (`from` and the pages) never moves but by a write, so this survives a push and a trim. */
  private draft: Draft | undefined;
  private cut = -Infinity;
  /** The head has lost pages that the one on the device still names: their numbers are not free yet. */
  private behind = false;
  /** The store has no room for more of what is older. */
  private full = false;

  constructor(
    private box: Box,
    private id: string,
  ) {}

  refuse(): boolean {
    const head = this.known();
    const since = head?.refusedAt === undefined ? undefined : Date.now() - head.refusedAt;
    // The clock of the device may have been set back: then it begins with this one.
    if (head && (since === undefined || since < 0)) {
      this.draft = undefined;
      this.save({ ...head, refusedAt: Date.now() });
      return false;
    }
    if (since !== undefined && since < STILL_REFUSED_MS) return false;
    this.box.drop(this.id);
    return true;
  }

  read(): Kept | undefined {
    const first = this.head === null;
    const head = this.open();
    if (!head) return undefined;
    if (first) this.box.used(this.id, this.bytes(head));
    const { entries, cursor, older, of, settings, sizes } = head;
    return {
      entries,
      cursor,
      older: sizes.length > 0 || older,
      ...(of === undefined ? {} : { of }),
      ...(settings && { settings }),
    };
  }

  stock(): Stock | undefined {
    const head = this.open();
    if (!head) return undefined;
    const { name, from, sizes, older } = head;
    const room = !this.full && sum(sizes) < this.box.limits.session * 0.8;
    return { name, from, to: from + sizes.length, older, room, cut: this.cut };
  }

  write({ entries, cursor, older, of, settings }: Kept, by: number): boolean {
    if (this.draft && this.draft.by > by) return false;
    // Only what is read from the server after a refusal counts, and that takes this away first.
    if (this.known()?.refusedAt !== undefined) return false;
    const [first] = entries;
    if (!first || (this.known() && this.known()?.of !== of)) this.box.drop(this.id);
    if (!first) return false;
    const after = (id: string | undefined) => (id === undefined ? 0 : entries.findLastIndex((entry) => entry.id === id) + 1);

    // What is written already counts only for the same conversation, from the same place.
    const was = this.known();
    let draft = this.draft;
    let start = draft ? after(draft.last) : 0;
    const goesOn = draft && start > 0 && draft.of === of && (was ? draft.name === was.name : draft.first === first.id);
    if (!draft || !goesOn) {
      draft = { name: was?.name ?? draft?.name ?? aName(), sizes: [], older, of, first: first.id, by };
      // After the last page, or where the end begins.
      start = was ? after(was.last) || entries.findIndex(({ id }) => id === was.entries[0]?.id) : 0;
      if (start < 0) return false;
    }
    draft.by = by;
    let end = entries.slice(start);
    let left = sum(end.map((entry) => written(entry).size));
    for (let n = 0; end.length > 1 && (end.length > END.entries || left > END.bytes); n++) {
      if (n === AT_ONCE) {
        this.draft = draft;
        return true;
      }
      const page = end.slice(0, pieceOf(end));
      const head = this.known();
      const at = (head ? head.from + head.sizes.length : 0) + draft.sizes.length;
      const size = this.box.put(this.pageKey(draft, at), textOf(page), this.id);
      if (size === undefined) return false;
      draft.sizes.push(size);
      draft.last = page.at(-1)?.id;
      end = end.slice(page.length);
      left -= sum(page.map((entry) => written(entry).size));
    }
    // To make room the head may have lost pages in the meantime.
    const head = this.known();
    const next: Head = {
      name: draft.name,
      of,
      settings,
      cursor,
      entries: end,
      older: head ? head.older : draft.older,
      from: head?.from ?? 0,
      sizes: [...(head?.sizes ?? []), ...draft.sizes],
      last: draft.last ?? head?.last,
    };
    this.draft = undefined;
    // The oldest goes, and a little more, so that this is not done for every page.
    if (sum(next.sizes) > this.box.limits.session)
      while (sum(next.sizes) > this.box.limits.session * 0.9) this.trim(next);
    this.save(next);
    return false;
  }

  page(n: number): KeptEntry[] | undefined {
    const head = this.open();
    if (!head || n < head.from || n >= head.from + head.sizes.length) return undefined;
    const found = readEntries(this.box.get(this.pageKey(head, n)));
    if (found) return found;
    // Broken: what is before it cannot be joined to the rest any more.
    while (head.from <= n) this.trim(head);
    this.save(head);
    return undefined;
  }

  push(entries: KeptEntry[], older: string | boolean, at: Stock): boolean {
    if (this.head && this.behind) this.save(this.head);
    const head = this.open();
    if (!head || head.name !== at.name || head.from !== at.from || head.older !== at.older) return false;
    if (sum(head.sizes) >= this.box.limits.session) return false;
    const pages: KeptEntry[][] = [];
    const sizes: number[] = [];
    for (let end = entries.length; end > 0; ) {
      const page = entries.slice(end - pieceOf(entries.slice(0, end).reverse()), end);
      // For what is older nothing newer of the same conversation goes.
      const size = this.box.put(this.pageKey(head, head.from - pages.length - 1), textOf(page), this.id, false);
      if (size === undefined) {
        this.full = true;
        return false;
      }
      pages.push(page);
      sizes.unshift(size);
      end -= page.length;
    }
    this.save({
      ...head,
      from: head.from - pages.length,
      sizes: [...sizes, ...head.sizes],
      older,
      last: head.last ?? pages[0]?.at(-1)?.id,
    });
    return this.head?.name === head.name;
  }

  /** Away, the pages too. Only the box calls it. */
  clear() {
    for (const key of this.box.keys())
      if (key === this.box.session + this.id || key.startsWith(`${this.box.pages}${this.id}/`)) this.box.remove(key);
    this.head = undefined;
    this.draft = undefined;
    this.cut = -Infinity;
    this.full = false;
    this.behind = false;
  }

  /** Makes room by its oldest page. False: it has none. */
  shrink(): boolean {
    const head = this.known();
    if (!head || head.sizes.length === 0) return false;
    this.trim(head);
    return true;
  }

  private trim(head: Head) {
    this.box.remove(this.pageKey(head, head.from));
    head.from += 1;
    head.sizes.shift();
    head.older = true;
    this.behind = true;
    this.cut = Math.max(this.cut, head.from);
    this.full = false;
    if (head.sizes.length === 0) head.last = undefined;
  }

  /** What may be shown. */
  private open(): Head | undefined {
    const head = this.known();
    return head?.refusedAt === undefined ? head : undefined;
  }

  private known(): Head | undefined {
    if (this.head !== null) return this.head;
    const text = this.box.get(this.box.session + this.id);
    this.head = text === undefined ? undefined : readHead(text);
    if (text !== undefined && !this.head) this.box.drop(this.id);
    return this.head;
  }

  private save(head: Head) {
    this.head = head;
    this.behind = false;
    const { entries, ...rest } = head;
    const text = `${JSON.stringify(rest).slice(0, -1)},"entries":${textOf(entries)}}`;
    if (this.box.put(this.box.session + this.id, text, this.id) !== undefined) this.box.used(this.id, this.bytes(head));
  }

  private bytes = ({ sizes, entries }: Head) =>
    sum(sizes) + sum(entries.map((entry) => written(entry).size));
  private pageKey = ({ name }: Pick<Head, 'name'>, n: number) => `${this.box.pages}${this.id}/${name}/${n}`;
}

// -------------------------------------------------------------------------------- a store

/** A store that never throws, and what is in it by its last use. */
class Box {
  shelves = new Map<string, Shelf>();
  /** What all its keys begin with. */
  name = FORMAT;

  constructor(
    private store: ChatStore,
    readonly limits: CacheLimits,
  ) {}

  get session() {
    return `${this.name}session.`;
  }
  get pages() {
    return `${this.name}page.`;
  }
  /** The sessions and their bytes by their last use, the newest first. */
  private get orderKey() {
    return `${this.name}order`;
  }

  /** What was not in the last whole list. */
  missed(): string[] {
    try {
      const missed: unknown = JSON.parse(this.get(`${this.name}missed`) ?? '[]');
      return Array.isArray(missed) ? missed.filter(isText) : [];
    } catch {
      return [];
    }
  }
  miss(sessions: string[]) {
    if (sessions.length > 0) this.set(`${this.name}missed`, JSON.stringify(sessions));
    else this.remove(`${this.name}missed`);
  }

  shelf(session: string): Shelf {
    let shelf = this.shelves.get(session);
    if (!shelf) this.shelves.set(session, (shelf = new Shelf(this, session)));
    return shelf;
  }

  /** Writes, and makes room for it when there is none: the bytes, or undefined and the session is dropped. `own` false: it loses nothing itself. */
  put(key: string, text: string, session: string, own = true): number | undefined {
    while (!this.set(key, text)) {
      const oldest = this.order().findLast(([other]) => other !== session)?.[0];
      if (oldest === undefined && !own) return undefined;
      const gone = oldest === undefined ? this.shelf(session).shrink() : this.drop(oldest);
      // No room, or a store that lets nothing go.
      if (!gone) {
        if (own) this.drop(session);
        return undefined;
      }
    }
    return bytesOf(text);
  }

  /** The newest now. What is too much goes, the one not used for longest first. */
  used(session: string, bytes: number) {
    const next: Used[] = [[session, bytes], ...this.order().filter(([other]) => other !== session)];
    let all = sum(next.map(([, size]) => size));
    while (next.length > 1 && (next.length > this.limits.sessions || all > this.limits.all)) {
      const [oldest, size] = next.pop() as Used;
      all -= size;
      this.shelf(oldest).clear();
      this.shelves.delete(oldest);
    }
    this.set(this.orderKey, JSON.stringify(next));
  }

  /** False: it is still there. */
  drop(session: string): boolean {
    this.shelf(session).clear();
    const order = this.order();
    if (order.some(([other]) => other === session))
      this.set(this.orderKey, JSON.stringify(order.filter(([other]) => other !== session)));
    return !this.keys().includes(this.session + session);
  }

  /** What is in the store decides; the list only says in what order it was used. */
  order(): Used[] {
    const there = new Set(
      this.keys().flatMap((key) => (key.startsWith(this.session) ? [key.slice(this.session.length)] : [])),
    );
    let used: unknown;
    try {
      used = JSON.parse(this.get(this.orderKey) ?? '[]');
    } catch {
      // Broken: all of them count as old.
    }
    const known = Array.isArray(used)
      ? used.filter((one): one is Used => Array.isArray(one) && typeof one[1] === 'number' && there.delete(one[0] as string))
      : [];
    return [...known, ...[...there].map((session): Used => [session, END.bytes])];
  }

  /** Removes what does not begin with `but`, or all when that is empty. A store may fail without a word: false when some is left. */
  sweep(but: string, and = ''): boolean {
    const over = () => this.keys().filter((key) => !but || (key !== and && !key.startsWith(but)));
    for (const key of over()) this.remove(key);
    return over().length === 0;
  }

  /** Pages whose head was never written: the app ended before. */
  tidy() {
    const there = new Set(this.order().map(([session]) => session));
    for (const key of this.keys())
      if (key.startsWith(this.pages) && !there.has(key.slice(this.pages.length).split('/').slice(0, -2).join('/'))) this.remove(key);
  }

  get(key: string): string | undefined {
    try {
      return this.store.get(key);
    } catch {
      return undefined;
    }
  }

  set(key: string, value: string): boolean {
    try {
      this.store.set(key, value);
      return true;
    } catch {
      return false;
    }
  }

  remove(key: string) {
    try {
      this.store.remove(key);
    } catch {
      // It is asked again the next time.
    }
  }

  /** Only one's own: the app may keep other things in the same store. */
  keys(): string[] {
    try {
      return this.store.keys().filter((key) => key.startsWith(ALL));
    } catch {
      return [];
    }
  }
}

type Used = [session: string, bytes: number];

function inMemory(): ChatStore {
  const map = new Map<string, string>();
  return {
    get: (key) => map.get(key),
    set: (key, value) => void map.set(key, value),
    remove: (key) => void map.delete(key),
    keys: () => [...map.keys()],
  };
}

// --------------------------------------------------------------------------------- pieces

const sum = (all: number[]) => all.reduce((one, other) => one + other, 0);

/** How many of the first make a page: at least one, however long it is. */
function pieceOf(entries: KeptEntry[]): number {
  let bytes = 0;
  let n = 0;
  for (const entry of entries.slice(0, PAGE.entries)) {
    bytes += written(entry).size + 1;
    if (n > 0 && bytes > PAGE.bytes) break;
    n += 1;
  }
  return n;
}

const textOf = (entries: KeptEntry[]) => `[${entries.map((entry) => written(entry).text).join(',')}]`;

// An entry that did not change is not written out a second time.
const texts = new WeakMap<KeptEntry, { text: string; size: number }>();
function written(entry: KeptEntry) {
  let known = texts.get(entry);
  if (!known) {
    const text = JSON.stringify(entry);
    texts.set(entry, (known = { text, size: bytesOf(text) }));
  }
  return known;
}

/** In UTF-8, as the store writes it. */
function bytesOf(text: string): number {
  let bytes = text.length;
  for (let at = 0; at < text.length; at++) {
    const code = text.charCodeAt(at);
    // Half of a pair is two of its four bytes.
    if (code > 0x7f) bytes += code > 0x7ff && (code < 0xd800 || code > 0xdfff) ? 2 : 1;
  }
  return bytes;
}

const isObject = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);
const isText = (value: unknown) => typeof value === 'string';
const maybeText = (value: unknown) => value === undefined || isText(value);

function isEntry(value: unknown): value is KeptEntry {
  if (!isObject(value)) return false;
  const { id, role, text, at, done, tool, sent, cursor, by, files } = value;
  return (
    isText(id) &&
    isText(text) &&
    typeof at === 'number' &&
    done === true &&
    (role === 'user' || role === 'assistant' || role === 'tool') &&
    (sent === undefined || sent === 'sent') &&
    maybeText(tool) &&
    maybeText(cursor) &&
    (files === undefined || (Array.isArray(files) && files.every((file) => isObject(file) && isText(file.id) && isText(file.name)))) &&
    (by === undefined || (isObject(by) && maybeText(by.name) && maybeText(by.email)))
  );
}

/** All of it, or nothing: a list with a hole would look whole. */
const areEntries = (value: unknown): value is KeptEntry[] =>
  Array.isArray(value) &&
  value.length > 0 &&
  value.every(isEntry) &&
  new Set(value.map(({ id }) => id)).size === value.length;

function readEntries(text: string | undefined): KeptEntry[] | undefined {
  try {
    const entries: unknown = JSON.parse(text ?? '');
    return areEntries(entries) ? entries : undefined;
  } catch {
    return undefined;
  }
}

/** What the store has under a name for this person, if it is theirs. */
function nameOf(text: string | undefined, whose: string): string | undefined {
  try {
    const [who, name]: unknown[] = JSON.parse(text ?? '[]');
    return who === whose && isText(name) && name ? (name as string) : undefined;
  } catch {
    return undefined;
  }
}

function areSettings(value: unknown): boolean {
  if (!isObject(value)) return false;
  const { may } = value;
  return may === undefined || (isObject(may) && Array.isArray(may.models) && may.models.every(isObject));
}

function readHead(text: string): Head | undefined {
  try {
    const head: unknown = JSON.parse(text);
    if (!isObject(head)) return undefined;
    const { entries, cursor, older, name, from, sizes, last } = head;
    if (!isText(cursor) || !cursor || !(isText(older) || typeof older === 'boolean')) return undefined;
    if (!Number.isInteger(from) || !Array.isArray(sizes) || !sizes.every(Number.isFinite)) return undefined;
    if (!isText(name) || !maybeText(last) || !areEntries(entries)) return undefined;
    if (!areSettings(head.settings)) delete head.settings;
    return head as Head;
  } catch {
    return undefined;
  }
}
