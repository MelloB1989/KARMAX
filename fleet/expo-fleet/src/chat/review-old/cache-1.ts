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

/** `cursor`: where the server goes on after this one, as far as it said so. */
export type KeptEntry = Entry & { cursor?: string };

/** The end of a conversation, whole messages only, and where to go on from. */
export type Kept = {
  entries: KeptEntry[];
  /** What comes after the last entry. */
  cursor: string;
  /** What is before the first: a cursor to ask for it with, or whether there is anything. */
  older: string | boolean;
  /** Of a watched agent: which session it was in. */
  of?: string;
};

/** Whose messages they are. Both have to be the same for any of them to be shown again. */
export type Whose = { address: string; login: string };

export type CacheLimits = { messages: number; bytes: number; sessions: number };
const LIMITS: CacheLimits = { messages: 200, bytes: 256 << 10, sessions: 40 };

const ALL = 'fleet-chat.';
/** The number is the format's: what an app of another version wrote is thrown away. */
const FORMAT = `${ALL}1.`;
const SESSION = `${FORMAT}session.`;
const WHOSE = `${FORMAT}whose`;
/** The sessions by their last use, the newest first. */
const ORDER = `${FORMAT}order`;
/** So many messages more may go, for the list to begin where the server can go on from. */
const SLACK = 20;

/** One conversation's place in the cache. Once the cache is somebody else's it is dead. */
export type Place = {
  read: () => Kept | undefined;
  write: (kept: Kept) => void;
  forget: () => void;
};

/**
 * The last messages of the sessions one has opened, on the device. An app has one, for as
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
  private watched = new Map<string, Kept>();
  /** The one that was read or written last: a screen asks twice when it opens. */
  private last: { session: string; kept: Kept } | undefined;
  private limits: CacheLimits;

  constructor(
    private store: ChatStore,
    limits: Partial<CacheLimits> = {},
  ) {
    this.limits = { ...LIMITS, ...limits };
  }

  /** Whose messages are kept from now on. Those of anybody else are removed first. */
  use(whose: Whose | undefined) {
    const next =
      whose && JSON.stringify([whose.address.trim().replace(/\/+$/, ''), whose.login.trim()].map((s) => s.toLowerCase()));
    if (next !== undefined && next === this.whose) return;
    this.round += 1;
    this.whose = undefined;
    this.last = undefined;
    this.watched.clear();
    if (next === undefined) return this.sweep('');
    if (this.get(WHOSE) !== next) {
      this.sweep('');
      // Without its owner's name nothing may be kept: nobody could tell whose it was.
      if (!this.set(WHOSE, next)) return;
    } else this.sweep(FORMAT);
    this.whose = next;
  }

  /** The person took a chat away, or it is known to be gone. */
  forget(session: string) {
    this.watched.delete(session);
    this.drop(session);
  }

  /** The whole list as the server has it now: what is no longer in it goes from here too. */
  keepOnly(sessions: string[]) {
    if (this.whose === undefined) return;
    const there = new Set(sessions);
    for (const session of this.order()) if (!there.has(session)) this.drop(session);
  }

  /** The place of a session, or with `watch` of an agent's slot. */
  place(session: string, watch = false): Place {
    const { round } = this;
    const good = () => round === this.round && this.whose !== undefined;
    if (watch)
      return {
        read: () => (good() ? this.watched.get(session) : undefined),
        write: (kept) => {
          if (!good()) return;
          this.watched.delete(session);
          this.watched.set(session, this.cut(kept).kept);
          const [oldest] = this.watched.keys();
          if (this.watched.size > this.limits.sessions && oldest !== undefined) this.watched.delete(oldest);
        },
        forget: () => void (good() && this.watched.delete(session)),
      };
    return {
      read: () => (good() ? this.read(session) : undefined),
      write: (kept) => {
        if (good()) this.write(session, kept);
      },
      forget: () => {
        if (good()) this.drop(session);
      },
    };
  }

  // -------------------------------------------------------------------------- the store

  /** Removes what does not begin with `but`; all of it when that is empty. */
  private sweep(but: string) {
    for (const key of this.keys()) if (!but || !key.startsWith(but)) this.remove(key);
  }

  private read(session: string): Kept | undefined {
    if (this.last?.session === session) return this.last.kept;
    const text = this.get(SESSION + session);
    if (text === undefined) return undefined;
    const kept = readKept(text);
    if (!kept) {
      this.drop(session);
      return undefined;
    }
    this.last = { session, kept };
    this.touch(session);
    return kept;
  }

  private write(session: string, all: Kept) {
    const { kept, text } = this.cut(all);
    if (kept.entries.length === 0) return this.drop(session);
    // A full store makes room, the oldest first, until only this one is left.
    while (!this.set(SESSION + session, text)) {
      const oldest = this.order().findLast((other) => other !== session);
      if (oldest === undefined) return this.drop(session);
      this.drop(oldest);
    }
    this.last = { session, kept };
    this.touch(session);
  }

  private drop(session: string) {
    if (this.last?.session === session) this.last = undefined;
    this.remove(SESSION + session);
    const order = this.order();
    if (order.includes(session)) this.set(ORDER, JSON.stringify(order.filter((other) => other !== session)));
  }

  private touch(session: string) {
    const order = this.order();
    if (order[0] === session && order.length <= this.limits.sessions) return;
    const next = [session, ...order.filter((other) => other !== session)];
    for (const old of next.splice(this.limits.sessions)) this.remove(SESSION + old);
    this.set(ORDER, JSON.stringify(next));
  }

  /** What is in the store decides; the list only says in what order it was used. */
  private order(): string[] {
    const there = new Set(
      this.keys().flatMap((key) => (key.startsWith(SESSION) ? [key.slice(SESSION.length)] : [])),
    );
    let used: unknown;
    try {
      used = JSON.parse(this.get(ORDER) ?? '[]');
    } catch {
      // Broken: all of them count as old.
    }
    const known = Array.isArray(used) ? used.filter((one): one is string => there.delete(one)) : [];
    return [...known, ...there];
  }

  /** The end of it that fits. */
  private cut(all: Kept): { kept: Kept; text: string } {
    const { entries } = all;
    const texts: string[] = [];
    let bytes = 512;
    let from = entries.length;
    while (from > 0 && entries.length - from < this.limits.messages) {
      const { text, size } = written(entries[from - 1] as KeptEntry);
      bytes += size + 1;
      if (bytes > this.limits.bytes) break;
      texts.unshift(text);
      from -= 1;
    }
    let { older } = all;
    if (from > 0) {
      const last = Math.min(entries.length - 1, from + SLACK);
      let begin = from;
      while (begin < last && !entries[begin - 1]?.cursor) begin += 1;
      const cursor = entries[begin - 1]?.cursor;
      older = cursor ?? true;
      if (cursor) {
        texts.splice(0, begin - from);
        from = begin;
      }
    }
    const { cursor, of } = all;
    const head = JSON.stringify({ cursor, older, of }).slice(0, -1);
    return {
      kept: { cursor, older, ...(of === undefined ? {} : { of }), entries: from ? entries.slice(from) : entries },
      text: `${head},"entries":[${texts.join()}]}`,
    };
  }

  // A store that throws, because it is full or broken, is one that has nothing.

  private get(key: string): string | undefined {
    try {
      return this.store.get(key) ?? undefined;
    } catch {
      return undefined;
    }
  }

  private set(key: string, value: string): boolean {
    try {
      this.store.set(key, value);
      return true;
    } catch {
      return false;
    }
  }

  private remove(key: string) {
    try {
      this.store.remove(key);
    } catch {
      // It is asked again the next time.
    }
  }

  private keys(): string[] {
    try {
      return this.store.keys().filter((key) => key.startsWith(ALL));
    } catch {
      return [];
    }
  }
}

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
function readKept(text: string): Kept | undefined {
  try {
    const kept: unknown = JSON.parse(text);
    if (!isObject(kept)) return undefined;
    const { entries, cursor, older } = kept;
    if (!isText(cursor) || !cursor || !(isText(older) || typeof older === 'boolean')) return undefined;
    if (!Array.isArray(entries) || entries.length === 0 || !entries.every(isEntry)) return undefined;
    if (new Set(entries.map(({ id }) => id)).size !== entries.length) return undefined;
    return kept as Kept;
  } catch {
    return undefined;
  }
}
