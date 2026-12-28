import type { Ask } from '../chat/types';
import { aboutFleet } from './about';
import { FileShelf } from './pictures';
import { FileTray } from './tray';
import type { FileDevice, FilesOffer, FileStore } from './types';

export type FleetFilesOptions = {
  /** Who it is, and at which fleet: nobody else gets their drafts. */
  whose: string;
  ask: Ask;
  device: FileDevice;
  store: FileStore & { keys(): string[] };
  newId: () => string;
};

const KEY = 'files ';

/**
 * All files of one person at one fleet: a tray for every chat that has a field, and what
 * came with messages. It belongs to the app and not to a screen, so uploads go on.
 */
export class FleetFiles {
  readonly shelf: FileShelf;
  private trays = new Map<string, FileTray>();

  constructor(private options: FleetFilesOptions) {
    this.shelf = new FileShelf(options.ask, options.device);
  }

  /** What the server takes; undefined where it knows no files. Throws when nobody answers. */
  async offer(): Promise<FilesOffer | undefined> {
    return (await aboutFleet(this.options.ask)).files;
  }

  /** `key` is the chat as the app names it, the same one before and after it has begun. */
  tray(key: string): FileTray {
    const { whose, ask, device, store, newId } = this.options;
    let tray = this.trays.get(key);
    if (!tray) this.trays.set(key, (tray = new FileTray({ key: `${KEY}${whose} ${key}`, ask, device, store, newId })));
    return tray;
  }

  /** Somebody else is there now: nothing goes on, and what there is waits for who it belongs to. */
  close() {
    for (const tray of this.trays.values()) tray.end();
    this.trays.clear();
  }

  /** One may not read any more: what came with messages goes. One's own files stay, and go on. */
  clearShelf() {
    this.shelf.clear();
  }

  /** What was chosen here and has not arrived goes, and its uploads end. */
  clearDrafts() {
    this.close();
    const { store, device } = this.options;
    for (const key of store.keys()) if (key.startsWith(KEY)) store.remove(key);
    device.clearDrafts?.();
  }

  /** Signed out: nothing of it stays on the device, of nobody. */
  clear() {
    this.clearDrafts();
    this.clearShelf();
  }
}
