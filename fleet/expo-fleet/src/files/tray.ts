import type { Ask, FleetFile } from '../chat/types';
import { arrivedAt } from './arrived';
import type { DraftFile, FileDevice, FilesOffer, FileStore, FileTrouble, Picked } from './types';

type Link = { url: string; headers?: Record<string, string>; expires?: string | number };

/** As it is kept. */
type Kept = {
  id: string;
  name: string;
  type: string;
  size?: number;
  own?: string;
  sha256?: string;
  /** The server's id, and the chat it was asked for. */
  server?: string;
  at?: string;
  link?: Link;
  ready?: boolean;
  trouble?: FileTrouble;
};

/** `when`: it was sent then. `failed`: the person was told that it did not go. */
type Going = { id: string; text: string; files: Kept[]; when?: number; failed?: true };

/** What `settle` found of messages that are not known to have arrived. */
export type Unsettled = {
  /**
   * Say these again, each with its own `id` and `text` and what `again(id)` gives: the server
   * may be at it still, and drops the second of the same id. One that had `failed` waits for
   * the person's own press.
   */
  again: { id: string; text: string; files: FleetFile[]; failed: boolean }[];
  /** Words for an agent that is at another task now. Their files are at the field again. */
  back?: string;
};
type Shelf = { files: Kept[]; going: Going[] };

export type TrayOptions = {
  key: string;
  ask: Ask;
  device: FileDevice;
  store: FileStore;
  newId: () => string;
  /** How long it waits before it tries again by itself. After the last one it says that it failed. */
  pauses?: number[];
};

const AT_ONCE = 2;
const PAUSES = [2_000, 8_000, 30_000];
/** Links that are refused, or uploads the store does not know: so many, then it failed. */
const ROUNDS = 4;

class Trouble extends Error {
  constructor(readonly kind: FileTrouble) {
    super(kind);
  }
}
/** The chat is another one now, or the file was taken away. */
class Over extends Error {}

/**
 * The files that go with the next message of one chat, and their uploads. All of it is
 * kept, so it is there again after the app was ended; it lives as long as the app and not
 * as long as the screen, so an upload goes on while one looks elsewhere.
 */
export class FileTray {
  private files: Kept[] = [];
  /** Messages that were sent and of which nobody has said yet that they arrived. */
  private going: Going[] = [];
  /** Those of an earlier run of the app, and those that failed: `settle` looks after them. */
  private left = new Set<string>();
  private runs = new Map<string, { stop: AbortController; part?: number }>();
  private tries = new Map<string, number>();
  private timers = new Map<string, ReturnType<typeof setTimeout>>();
  private listeners = new Set<() => void>();
  private view: DraftFile[] = [];
  private offer?: FilesOffer;
  private chat?: string;
  private task?: string;
  private over = new AbortController();

  constructor(private options: TrayOptions) {
    const { files, going } = this.read();
    const there = ({ own }: Kept) => own !== undefined && options.device.has(own);
    // One that was not copied yet is gone with the picker's file.
    // The server says again that it has them: it may have thrown away what nobody sent.
    this.files = files.filter(there).map(({ ready: _, ...file }) => file);
    this.going = going;
    this.left = new Set(going.map(({ id }) => id));
    this.look();
  }

  /** For `useSyncExternalStore`: the same array until something changes. */
  readonly subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  };
  readonly current = () => this.view;

  /**
   * Which chat the files are for, "" while there is none yet, and for a watched agent the
   * task it is at. The server ties a file to that; for another one it is uploaded again.
   */
  serve(chat: string, offer: FilesOffer | undefined, task?: string) {
    const moved = this.chat !== undefined && (this.chat !== chat || (this.task !== undefined && task !== undefined && this.task !== task));
    this.chat = chat;
    this.task = task ?? (moved ? undefined : this.task);
    this.offer = offer;
    const at = this.at();
    for (const file of this.files) if (file.server && file.at !== at && (moved || !this.runs.has(file.id))) this.forget(file);
    if (moved) for (const { stop } of this.runs.values()) stop.abort();
    this.changed();
    this.next();
  }

  /** What did not fit is not in it. */
  add(picked: Picked[]): { left: number } {
    const most = this.offer?.max_per_message ?? Infinity;
    const fit = picked.slice(0, Math.max(0, most - this.files.length));
    for (const one of fit) {
      const file: Kept = { id: this.options.newId(), name: one.name, type: one.type ?? 'application/octet-stream', size: one.size };
      this.files.push(file);
      void this.copy(file, one);
    }
    this.changed();
    return { left: picked.length - fit.length };
  }

  remove(id: string) {
    const file = this.files.find((one) => one.id === id);
    if (!file) return;
    this.files = this.files.filter((one) => one !== file);
    this.stop(id);
    if (file.own) this.options.device.drop(file.own);
    this.changed();
    this.next();
  }

  retry(id: string) {
    const file = this.files.find((one) => one.id === id);
    if (!file?.trouble || !file.own) return;
    this.unfail(file);
    this.changed();
    this.next();
  }

  /** The network is back, or the app is in front again: what only waited for that goes on. */
  wake() {
    for (const file of this.files)
      if (this.timers.has(file.id) || file.trouble === 'offline' || file.trouble === 'store') this.unfail(file);
    this.changed();
    this.next();
  }

  /**
   * The message `id` goes out with these. They leave the field, and stay with this tray
   * until `sent` says how it went. Undefined when one of them is not ready.
   */
  take(id: string, text: string, ids: string[]): FleetFile[] | undefined {
    const files = this.files.filter((one) => ids.includes(one.id));
    if (files.length !== ids.length || files.some(({ ready, server }) => !ready || !server)) return undefined;
    this.files = this.files.filter((one) => !files.includes(one));
    this.going.push({ id, text, files, when: Date.now() });
    this.changed();
    // In the order in which they were at the field.
    for (const file of files) this.shelve(file);
    return files.map(named);
  }

  /**
   * `back`: it did not go, and its files are at the field again. `failed`: it stands in the
   * chat as not sent, and may be sent `again` from there.
   */
  sent(id: string, how: 'arrived' | 'back' | 'failed') {
    const going = this.going.find((one) => one.id === id);
    if (!going) return;
    if (how === 'failed') {
      this.left.add(id);
      going.failed = true;
      return this.changed();
    }
    this.going = this.going.filter((one) => one !== going);
    this.left.delete(id);
    if (how === 'arrived') for (const { own } of going.files) own && this.options.device.drop(own);
    else {
      this.files = [...going.files.filter(({ own }) => own && this.options.device.has(own)), ...this.files];
      const at = this.at();
      for (const file of going.files) {
        // The server says again that it has them: that may be why it did not go.
        delete file.ready;
        if (file.at !== at) this.forget(file);
      }
    }
    this.changed();
    this.next();
  }

  /**
   * The files of the message `id`, for one that failed and is sent again from its bubble.
   * The server may have thrown them away meanwhile, then they are uploaded once more.
   * Undefined when that does not work now, or while it is `onItsWay`; they stay with the message.
   */
  async again(id: string): Promise<FleetFile[] | undefined> {
    const going = this.going.find((one) => one.id === id);
    // Only one that failed: a second press comes before the bubble says that it is sent.
    if (!going || !this.left.delete(id)) return undefined;
    delete going.failed;
    try {
      for (const file of going.files) {
        if (file.at !== this.at()) this.forget(file);
        await this.upload(file, this.over.signal);
        this.shelve(file);
      }
    } catch {
      this.left.add(id);
      going.failed = true;
      return undefined;
    } finally {
      this.changed();
    }
    return going.files.map(named);
  }

  /** Whether the message is being sent, for the first time or `again`. */
  onItsWay(id: string): boolean {
    return !this.left.has(id) && this.going.some((one) => one.id === id);
  }

  /** Only so that the bubble need not fetch it: a phone that is full sends all the same. */
  private shelve(file: Kept) {
    try {
      if (file.own) this.options.device.shelve(file.own, named(file));
    } catch {
      // It is fetched when it is seen.
    }
  }

  /** Nobody asks for it any more. What is written down stays. */
  end() {
    this.over.abort();
    for (const { id } of this.files) this.stop(id);
    this.files = [];
    this.going = [];
    this.offer = undefined;
    this.listeners.clear();
    this.view = [];
  }

  /** The messages that `settle` looks after. */
  get unsettled(): string[] {
    return [...this.left];
  }

  /**
   * When a chat is opened: what was on its way when the app was ended, and what failed.
   * `seen` are the ids of the files in the chat, as far as it is loaded. For what is not
   * there the server is asked, for the chat may have gone on by more than that. What has
   * arrived is over. When nobody can say it, the message is not in the answer: ask later.
   * `only`: these messages. `signal`: the screen is gone, so nothing is said to it.
   */
  async settle(seen: Iterable<string>, { only, signal }: { only?: string[]; signal?: AbortSignal } = {}): Promise<Unsettled> {
    const there = new Set(seen);
    const open: Going[] = [];
    for (const one of this.going.filter(({ id }) => this.left.has(id) && (only?.includes(id) ?? true))) {
      const { chat = '', task } = this;
      const arrived =
        one.files.some(({ server }) => server && there.has(server)) ||
        (await arrivedAt(this.options.ask, { chat, watch: task !== undefined, when: one.when, files: one.files }));
      if (signal?.aborted || this.over.signal.aborted) return { again: [] };
      // Meanwhile it may have been sent again from its bubble.
      if (!this.left.has(one.id)) continue;
      if (arrived) this.sent(one.id, 'arrived');
      else if (arrived === false) open.push(one);
    }
    // All at once: nothing is between the files and their words.
    const still = open.filter(({ id }) => this.left.has(id));
    const moved = still.filter(({ files }) => this.task !== undefined && files.some(({ at }) => at !== this.at()));
    for (const { id } of moved) this.sent(id, 'back');
    const back = moved.flatMap(({ text }) => text || []).join('\n\n');
    return {
      again: still
        .filter((one) => !moved.includes(one))
        .map(({ id, text, files, failed }) => ({ id, text, files: files.filter(({ server }) => server).map(named), failed: failed === true })),
      ...(back ? { back } : {}),
    };
  }

  // ------------------------------------------------------------------------------ the uploads

  private async copy(file: Kept, picked: Picked) {
    try {
      const { own, name, type, size } = await this.options.device.keep(picked, file.id);
      if (!this.files.includes(file)) return this.options.device.drop(own);
      Object.assign(file, { own, name, type, size });
      const { max_bytes = Infinity, types } = this.offer ?? {};
      if (size === 0) file.trouble = 'empty';
      else if (size > max_bytes) file.trouble = 'too-large';
      else if (!takes(types, type, name)) file.trouble = 'type';
    } catch {
      file.trouble = 'unreadable';
    }
    this.changed();
    this.next();
  }

  private next() {
    if (this.chat === undefined || !this.offer) return;
    for (const file of this.files) {
      if (this.runs.size >= AT_ONCE) return;
      if (file.ready || file.trouble || !file.own || this.runs.has(file.id) || this.timers.has(file.id)) continue;
      void this.run(file);
    }
  }

  private async run(file: Kept) {
    const stop = new AbortController();
    this.runs.set(file.id, { stop });
    this.changed(false);
    try {
      await this.upload(file, stop.signal);
      file.ready = true;
      delete file.link;
      this.tries.delete(file.id);
    } catch (error) {
      if (!stop.signal.aborted && !(error instanceof Over)) {
        const kind = error instanceof Trouble ? error.kind : 'offline';
        const tries = this.tries.get(file.id) ?? 0;
        const pause = (this.options.pauses ?? PAUSES)[tries];
        if ((kind === 'offline' || kind === 'store') && pause !== undefined) {
          this.tries.set(file.id, tries + 1);
          this.timers.set(file.id, setTimeout(() => {
            this.timers.delete(file.id);
            this.next();
          }, pause));
        } else file.trouble = kind;
      }
    }
    // Only its own: a file that was stopped may have begun again.
    if (this.runs.get(file.id)?.stop === stop) this.runs.delete(file.id);
    this.changed();
    this.next();
  }

  private async upload(file: Kept, signal: AbortSignal) {
    const { device } = this.options;
    const own = file.own as string;
    const go = <T>(value: T): T => {
      if (signal.aborted) throw new Over();
      return value;
    };
    // The phone may have finished it while the app was away or ended.
    if (file.server && (await this.done(file, signal))) return;
    try {
      file.sha256 ??= go(await device.sha256(own));
    } catch (error) {
      if (error instanceof Over) throw error;
      throw new Trouble('unreadable');
    }
    let last: FileTrouble = 'server';
    for (let round = 0; round < ROUNDS; round++) {
      if (!file.server || !file.link || expired(file.link)) await this.register(file, signal);
      const { url, headers = {} } = file.link as Link;
      const status = go(
        await device.put(own, url, headers, (part) => {
          const run = this.runs.get(file.id);
          // Steps one can see, not every packet.
          if (!run || signal.aborted || (run.part !== undefined && part < 1 && part - run.part < 0.03)) return;
          run.part = part;
          this.changed(false);
        }, signal),
      );
      if (status >= 500) throw new Trouble('store');
      if (status >= 200 && status < 300) {
        if (await this.done(file, signal)) return;
        last = 'store';
      } else last = 'server';
      // The link is too old, or what arrived is not the file: from the beginning, with a new one.
      this.forget(file);
    }
    throw new Trouble(last);
  }

  private async register(file: Kept, signal: AbortSignal) {
    const { name, size, type, sha256 } = file;
    const at = this.at();
    const response = await this.options.ask('/v1/files', { method: 'POST', body: { name, size, type, sha256, chat: this.chat }, signal });
    if (response.status !== 201 && response.status !== 200) throw new Trouble(troubleOf(response.status));
    const { id, put } = (await response.json()) as { id?: string; put?: Link };
    if (signal.aborted) throw new Over();
    if (!id || !put?.url) throw new Trouble('server');
    Object.assign(file, { server: id, link: put, at });
    this.save();
  }

  /** False: the server does not have it whole. */
  private async done(file: Kept, signal: AbortSignal): Promise<boolean> {
    const { status } = await this.options.ask(`/v1/files/${encodeURIComponent(file.server as string)}/done`, { method: 'POST', body: {}, signal });
    if (signal.aborted) throw new Over();
    if (status >= 200 && status < 300) return true;
    if (status === 409) return false;
    if (status === 404 || status === 403) {
      this.forget(file);
      return false;
    }
    throw new Trouble(troubleOf(status));
  }

  private forget(file: Kept) {
    delete file.server;
    delete file.link;
    delete file.at;
    delete file.ready;
  }

  private unfail(file: Kept) {
    delete file.trouble;
    this.tries.delete(file.id);
    clearTimeout(this.timers.get(file.id));
    this.timers.delete(file.id);
  }

  private stop(id: string) {
    this.runs.get(id)?.stop.abort();
    this.runs.delete(id);
    this.tries.delete(id);
    clearTimeout(this.timers.get(id));
    this.timers.delete(id);
  }

  private at() {
    return this.task ? `${this.chat}\n${this.task}` : (this.chat ?? '');
  }

  // --------------------------------------------------------------------------- what is kept

  private read(): Shelf {
    try {
      const { files, going } = JSON.parse(this.options.store.get(this.options.key) ?? '{}') as Partial<Shelf>;
      return { files: Array.isArray(files) ? files : [], going: Array.isArray(going) ? going : [] };
    } catch {
      return { files: [], going: [] };
    }
  }

  private save() {
    if (this.over.signal.aborted) return;
    const { store, key } = this.options;
    if (this.files.length + this.going.length === 0) return store.remove(key);
    store.set(key, JSON.stringify({ files: this.files, going: this.going } satisfies Shelf));
  }

  private look() {
    this.view = this.files.map((file): DraftFile => {
      const run = this.runs.get(file.id);
      const { id, name, type, size, own, trouble } = file;
      const state = trouble ? 'failed' : file.ready ? 'ready' : run?.part !== undefined ? 'uploading' : 'waiting';
      return {
        id, name, type, state,
        ...(size === undefined ? {} : { size }),
        ...(own ? { uri: this.options.device.uri(own) } : {}),
        ...(state === 'uploading' ? { progress: run?.part } : {}),
        ...(trouble ? { trouble } : {}),
      };
    });
  }

  private changed(save = true) {
    if (save) this.save();
    this.look();
    for (const listener of this.listeners) listener();
  }
}

const named = ({ server, name, size, type }: Kept): FleetFile => ({ id: server as string, name, type, ...(size === undefined ? {} : { size }) });

const troubleOf = (status: number): FileTrouble =>
  status === 400 ? 'unreadable'
  : status === 413 ? 'too-large'
  : status === 429 ? 'too-many'
  : status === 415 ? 'type'
  : status === 503 ? 'store'
  : status === 401 || status === 403 ? 'denied'
  : 'server';

/** Half a minute early: the bytes have to begin before it ends. */
function expired({ expires }: Link): boolean {
  if (expires === undefined) return false;
  // Seconds or milliseconds since 1970, or a date.
  const at = typeof expires === 'number' ? (expires < 1e11 ? expires * 1000 : expires) : Date.parse(expires);
  return at - 30_000 < Date.now();
}

/** "image/png", "image/*" and ".csv"; without a list everything. */
function takes(types: string[] | undefined, type: string, name: string): boolean {
  if (!types?.length) return true;
  const [mine, file] = [type.toLowerCase().split(';')[0]?.trim() ?? '', name.toLowerCase()];
  return types.some((one) => {
    const wanted = one.toLowerCase();
    if (wanted.startsWith('.')) return file.endsWith(wanted);
    if (wanted === '*' || wanted === '*/*') return true;
    return wanted.endsWith('/*') ? mine.startsWith(wanted.slice(0, -1)) : wanted === mine;
  });
}
