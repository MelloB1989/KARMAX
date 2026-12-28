import type { Ask, FleetFile } from '../chat/types';
import type { FileDevice } from './types';

/**
 * The files of messages, on the device: fetched once and kept there. `pictures` is what a
 * chat shows, by the id of the file; an empty string is one that could not be had.
 */
export class FileShelf {
  private pictures: Record<string, string> = {};
  private asked = new Map<string, Promise<{ uri: string; picture?: string }>>();
  /** For those the network was away. */
  private late = new Map<string, FleetFile>();
  private listeners = new Set<() => void>();
  private cleared = 0;
  private soon?: ReturnType<typeof setTimeout>;

  constructor(private ask: Ask, private device: FileDevice) {}

  readonly subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  };
  readonly current = () => this.pictures;

  want(files: FleetFile[]) {
    const before = this.cleared;
    for (const file of files) {
      if (this.pictures[file.id]) continue;
      void this.get(file).then(
        ({ uri, picture }) => this.cleared === before && this.show(file.id, picture ?? uri),
        (error) => {
          if (this.cleared !== before) return;
          if (error instanceof Gone) this.show(file.id, '');
          else this.late.set(file.id, file);
        },
      );
    }
  }

  /** The network is back, or the app is in front again. */
  wake() {
    const files = [...this.late.values()];
    this.late.clear();
    this.want(files);
  }

  /** All of it goes from the device, also what is being fetched now. */
  clear() {
    this.cleared += 1;
    this.asked.clear();
    this.late.clear();
    this.pictures = {};
    this.device.clearShelf?.();
    this.tell();
  }

  /** The file itself. Throws `Gone` when there is none, anything else when nobody answered. */
  get(file: FleetFile): Promise<{ uri: string; picture?: string }> {
    const there = this.device.shelved(file);
    if (there) return Promise.resolve(there);
    const going = this.asked.get(file.id);
    if (going) return going;
    const now = this.fetch(file).finally(() => {
      if (this.asked.get(file.id) === now) this.asked.delete(file.id);
    });
    this.asked.set(file.id, now);
    return now;
  }

  private async fetch(file: FleetFile) {
    const before = this.cleared;
    const response = await this.ask(`/v1/files/${encodeURIComponent(file.id)}`);
    if ([401, 403, 404, 410].includes(response.status)) throw new Gone();
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const { get } = (await response.json()) as { get?: { url?: string } };
    if (!get?.url) throw new Gone();
    // Cleared while the server was asked: nothing is put there again.
    if (this.cleared !== before) throw new Error('cleared');
    return this.device.fetch(get.url, file);
  }

  /** Several come at once; the chat hears of them together. */
  private show(id: string, uri: string) {
    this.pictures = { ...this.pictures, [id]: uri };
    this.tell();
  }

  private tell() {
    this.soon ??= setTimeout(() => {
      this.soon = undefined;
      for (const listener of this.listeners) listener();
    }, 30);
  }
}

export class Gone extends Error {
  constructor() {
    super('This file is not there');
  }
}

/** What a chat has: `GET /v1/files?chat=`, newest first. */
export async function filesOf(ask: Ask, chat: string): Promise<FleetFile[]> {
  const response = await ask(`/v1/files?chat=${encodeURIComponent(chat)}`);
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  const body = (await response.json()) as { files?: FleetFile[] } | FleetFile[];
  return Array.isArray(body) ? body : (body.files ?? []);
}
