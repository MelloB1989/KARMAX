import type { FleetFile } from '../chat/types';

/** What the server says it takes, in `GET /v1/about`. */
export type FilesOffer = { max_bytes: number; max_per_message: number; types?: string[] };

/** What a picker or the clipboard gave. `asIs`: chosen as a file, so a photo stays as it is, but for the place. */
export type Picked = { uri: string; name: string; type?: string; size?: number; asIs?: boolean };

export type FileTrouble =
  /** No network, or the fleet or the store did not answer. It is tried again by itself. */
  | 'offline'
  /** 503: the store cannot be reached now. Nothing is lost. */
  | 'store'
  | 'too-large'
  | 'type'
  /** 429: too many that were uploaded and never sent. */
  | 'too-many'
  | 'empty'
  /** 401, 403: not in this chat. */
  | 'denied'
  /** The device could not read it. */
  | 'unreadable'
  | 'server';

/** A file at the field. `id` is the client's own; the server's comes with the upload. */
export type DraftFile = {
  id: string;
  name: string;
  type: string;
  size?: number;
  state: 'waiting' | 'uploading' | 'ready' | 'failed';
  progress?: number;
  trouble?: FileTrouble;
  /** Where the copy of it is, for a preview. */
  uri?: string;
};

/**
 * What the device does. Paths are kept as names, not as addresses: the folder of an app
 * has another address after an update.
 */
export type FileDevice = {
  /**
   * A copy of the app's own, so that it is there when the picker's is gone. Unless `asIs`,
   * a photo is made smaller and turned into a JPEG on the way. The place where a picture
   * was taken is never in the copy.
   */
  keep(picked: Picked, id: string): Promise<{ own: string; name: string; type: string; size: number }>;
  uri(own: string): string;
  has(own: string): boolean;
  /** SHA-256 in hex, without all of the file in memory. */
  sha256(own: string): Promise<string>;
  /** PUT of the bytes. The status of the answer; throws when there is none. */
  put(own: string, url: string, headers: Record<string, string>, onPart: (part: number) => void, signal: AbortSignal): Promise<number>;
  drop(own: string): void;
  /** The files of messages, by the server's id. `shelve` takes the copy of a file that was sent. */
  shelve(own: string, file: FleetFile): void;
  shelved(file: FleetFile): { uri: string; picture?: string } | undefined;
  /** Throws when it could not be had. */
  fetch(url: string, file: FleetFile): Promise<{ uri: string; picture?: string }>;
  /** Of everybody: what came with messages. What one is fetching meanwhile does not stay. */
  clearShelf?(): void;
  /** Of everybody: what was chosen here and waits to be sent. */
  clearDrafts?(): void;
};

/** Text by key, at once: MMKV does it. */
export type FileStore = {
  get(key: string): string | undefined;
  set(key: string, value: string): void;
  remove(key: string): void;
};
