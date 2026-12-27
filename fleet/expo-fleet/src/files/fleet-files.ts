import type { Ask } from '../chat/types';
import { aboutFleet } from './about';
import { FileShelf } from './pictures';
import { FileTray } from './tray';
import type { FileDevice, FilesOffer, FileStore } from './types';

export type FleetFilesOptions = {
  ask: Ask;
  device: FileDevice & { clear?: () => void };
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
    const { ask, device, store, newId } = this.options;
    let tray = this.trays.get(key);
    if (!tray) this.trays.set(key, (tray = new FileTray({ key: KEY + key, ask, device, store, newId })));
    return tray;
  }

  /** Signed out: nothing of it stays on the device. */
  clear() {
    for (const tray of this.trays.values()) tray.end();
    this.trays.clear();
    const { store, device } = this.options;
    for (const key of store.keys()) if (key.startsWith(KEY)) store.remove(key);
    device.clear?.();
  }
}
