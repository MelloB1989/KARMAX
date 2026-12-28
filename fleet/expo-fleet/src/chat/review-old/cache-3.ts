import type { Entry } from '../types';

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
const FORMAT = `${ALL}3.`;
const WHOSE = `${FORMAT}whose`;
/** In the store no two are alike, so that a piece that could not be removed is never read as another's. */
const aName = () => `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 12)}`;

/** What is kept of what is before the end: the pages `from` to `to`, that one not. */
export type Stock = {
  from: number;
  to: number;
  /** What is before the first page. */
  older: string | boolean;
  /** Whether more of it may be fetched only to be kept. */
  room: boolean;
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
  /** What was said just before all that is kept. False: there is no place for it. */
  push: (entries: KeptEntry[], older: string | boolean) => boolean;
  forget: () => void;
};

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
  /** Goes up when all that was is void: a line that still runs may not write any more. */
  private round = 0;
  private disk: Box;
  private memory: Box;
  private limits: CacheLimits;

  constructor(store: ChatStore, limits: Partial<CacheLimits> = {}) {
    this.limits = { ...LIMITS, ...limits };
    this.disk = new Box(store, this.limits);
    this.memory = new Box(inMemory(), this.limits);
  }

  /** Whose messages are kept from now on. Those of anybody else are removed first. */
  use(whose: Whose | undefined) {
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
    this.whose = next;
  }

  /** The person took a chat away, or it is known to be gone. */
  forget(session: string) {
    this.memory.drop(session);
    this.disk.drop(session);
  }

  /** The whole list as the server has it now: what is no longer in it goes from here too. */
  keepOnly(sessions: string[]) {
    if (this.whose === undefined) return;
    const there = new Set(sessions);
    for (const [session] of this.disk.order()) if (!there.has(session)) this.disk.drop(session);
  }

  /** The place of a session, or with `watch` of an agent's slot. */
  place(session: string, watch = false): Place {
    const { round } = this;
    const box = watch ? this.memory : this.disk;
    const shelf = () => (round === this.round && this.whose !== undefined ? box.shelf(session) : undefined);
    return {
      read: () => shelf()?.read(),
      write: (kept) => shelf()?.write(kept) ?? false,
      stock: () => shelf()?.stock(),
      page: (n) => shelf()?.page(n),
      push: (entries, older) => shelf()?.push(entries, older) ?? false,
      forget: () => void (shelf() && box.drop(session)),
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
};

class Shelf {
  /** As it is in memory; null: not looked for yet. */
  private head: Head | undefined | null = null;

  constructor(
    private box: Box,
    private id: string,
  ) {}

  read(): Kept | undefined {
    const first = this.head === null;
    const head = this.known();
    if (!head) return undefined;
    if (first) this.box.used(this.id, this.bytes(head));
    const { entries, cursor, older, of, sizes } = head;
    return { entries, cursor, older: sizes.length > 0 || older, ...(of === undefined ? {} : { of }) };
  }

  stock(): Stock | undefined {
    const head = this.known();
    if (!head) return undefined;
    const { from, sizes, older } = head;
    return { from, to: from + sizes.length, older, room: sum(sizes) < this.box.limits.session * 0.8 };
  }

  write({ entries, cursor, older, of }: Kept): boolean {
    let head = this.known();
    if (entries.length === 0) {
      this.box.drop(this.id);
      return false;
    }
    if (!head || head.of !== of) {
      if (head) this.box.drop(this.id);
      head = { entries: [], cursor, older, name: aName(), from: 0, sizes: [], of };
    }
    const { last } = head;
    let end = last === undefined ? entries : entries.slice(entries.findLastIndex(({ id }) => id === last) + 1);
    let left = sum(end.map((entry) => written(entry).size));
    for (let n = 0; end.length > 1 && (end.length > END.entries || left > END.bytes); n++) {
      if (n === AT_ONCE) {
        this.head = head;
        return true;
      }
      const page = end.slice(0, pieceOf(end));
      const size = this.box.put(this.pageKey(head, head.from + head.sizes.length), textOf(page), this.id);
      if (size === undefined) return false;
      head.sizes.push(size);
      head.last = page.at(-1)?.id;
      end = end.slice(page.length);
      left -= sum(page.map((entry) => written(entry).size));
    }
    head.entries = end;
    head.cursor = cursor;
    // The oldest goes, and a little more, so that this is not done for every page.
    if (sum(head.sizes) > this.box.limits.session)
      while (sum(head.sizes) > this.box.limits.session * 0.9) this.trim(head);
    this.save(head);
    return false;
  }

  page(n: number): KeptEntry[] | undefined {
    const head = this.known();
    if (!head || n < head.from || n >= head.from + head.sizes.length) return undefined;
    const found = readEntries(this.box.get(this.pageKey(head, n)));
    if (found) return found;
    // Broken: what is before it cannot be joined to the rest any more.
    while (head.from <= n) this.trim(head);
    this.save(head);
    return undefined;
  }

  push(entries: KeptEntry[], older: string | boolean): boolean {
    const head = this.known();
    if (!head || sum(head.sizes) >= this.box.limits.session) return false;
    const pages: KeptEntry[][] = [];
    for (let end = entries.length; end > 0; ) {
      const page = entries.slice(end - pieceOf(entries.slice(0, end).reverse()), end);
      pages.push(page);
      end -= page.length;
    }
    for (const page of pages) {
      const size = this.box.put(this.pageKey(head, head.from - 1), textOf(page), this.id);
      // Dropped, or without what is before it.
      if (size === undefined || this.head !== head) return false;
      head.from -= 1;
      head.sizes.unshift(size);
      head.older = true;
      head.last ??= page.at(-1)?.id;
    }
    head.older = older;
    this.save(head);
    return this.head === head;
  }

  /** Away, the pages too. Only the box calls it. */
  clear() {
    for (const key of this.box.keys())
      if (key === this.box.session + this.id || key.startsWith(`${this.box.pages}${this.id}/`)) this.box.remove(key);
    this.head = undefined;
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
    if (head.sizes.length === 0) head.last = undefined;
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
    const { entries, ...rest } = head;
    const text = `${JSON.stringify(rest).slice(0, -1)},"entries":${textOf(entries)}}`;
    if (this.box.put(this.box.session + this.id, text, this.id) !== undefined) this.box.used(this.id, this.bytes(head));
  }

  private bytes = ({ sizes, entries }: Head) =>
    sum(sizes) + sum(entries.map((entry) => written(entry).size));
  private pageKey = ({ name }: Head, n: number) => `${this.box.pages}${this.id}/${name}/${n}`;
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

  shelf(session: string): Shelf {
    let shelf = this.shelves.get(session);
    if (!shelf) this.shelves.set(session, (shelf = new Shelf(this, session)));
    return shelf;
  }

  /** Writes, and makes room for it when there is none: the bytes, or undefined and the session is dropped. */
  put(key: string, text: string, session: string): number | undefined {
    while (!this.set(key, text)) {
      const oldest = this.order().findLast(([other]) => other !== session)?.[0];
      const gone = oldest === undefined ? this.shelf(session).shrink() : this.drop(oldest);
      // No room, or a store that lets nothing go.
      if (!gone) {
        this.drop(session);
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
  const { id, role, text, at, done, tool, sent, cursor, by } = value;
  return (
    isText(id) &&
    isText(text) &&
    typeof at === 'number' &&
    done === true &&
    (role === 'user' || role === 'assistant' || role === 'tool') &&
    (sent === undefined || sent === 'sent') &&
    maybeText(tool) &&
    maybeText(cursor) &&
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

function readHead(text: string): Head | undefined {
  try {
    const head: unknown = JSON.parse(text);
    if (!isObject(head)) return undefined;
    const { entries, cursor, older, name, from, sizes, last } = head;
    if (!isText(cursor) || !cursor || !(isText(older) || typeof older === 'boolean')) return undefined;
    if (!Number.isInteger(from) || !Array.isArray(sizes) || !sizes.every(Number.isFinite)) return undefined;
    if (!isText(name) || !maybeText(last) || !areEntries(entries)) return undefined;
    return head as Head;
  } catch {
    return undefined;
  }
}
