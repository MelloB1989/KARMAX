import { requireOptionalNativeModule } from 'expo';
import type { Directory, File } from 'expo-file-system';
import type { FleetFile } from '../chat/types';
import { forgetPlace } from './place';
import type { FileDevice } from './types';

type Native = {
  sha256(uri: string): Promise<string>;
  /** False: nothing was written, the picture stays as it is. */
  shrink(from: string, to: string, side: number, quality: number): Promise<boolean>;
};
type Disk = typeof import('expo-file-system');

/** The longer side of a photo that was not chosen as a file, and how much of it is kept. */
const SIDE = 2400;
const QUALITY = 0.85;

/**
 * Whether this app was built with what files need. An update over the air reaches older
 * builds too: without it there is no attach button.
 */
export const canCarryFiles = (): boolean =>
  requireOptionalNativeModule('KarmaxFleet') !== null && requireOptionalNativeModule('FileSystem') !== null;

/**
 * The files of one person on this device: `whose` is a name for a folder. What waits to be
 * sent is with the app's documents, what came with messages is in the cache, where the
 * system may take it away; it is fetched again then.
 */
export function phoneFiles(whose: string): Required<FileDevice> {
  // Read with the first file, not with the module: an older build has neither.
  const files = () => require('expo-file-system') as Disk;
  let cleared = 0;
  let parts: { native: Native; disk: Disk; drafts: Directory; shelf: Directory } | undefined;
  const at = () => {
    if (parts) return parts;
    const disk = files();
    const { Directory, Paths } = disk;
    const folder = (root: Directory) => {
      const made = new Directory(root, 'karmax-files', safe(whose));
      made.create({ intermediates: true, idempotent: true });
      return made;
    };
    parts = {
      native: requireOptionalNativeModule<Native>('KarmaxFleet') as Native,
      disk,
      drafts: folder(Paths.document),
      shelf: folder(Paths.cache),
    };
    return parts;
  };
  const draft = (own: string) => new (at().disk.File)(at().drafts, own);
  const place = ({ id, name }: FleetFile) => {
    const { disk, shelf } = at();
    const folder = new disk.Directory(shelf, safe(id));
    // Under its own name: the viewer shows it, and it is shared with it.
    return { folder, file: new disk.File(folder, safe(name) || 'file') };
  };
  const drop = (file: File) => {
    if (file.exists) file.delete();
  };

  const wipe = (root: Directory, name: string) => {
    const all = new (files().Directory)(root, name);
    // The folders are made again with the next file.
    parts = undefined;
    if (all.exists) all.delete();
  };

  /** What a picker left behind; ours is the copy. */
  const done = (from: File) => {
    try {
      if (from.uri.startsWith(at().disk.Paths.cache.uri)) drop(from);
    } catch {
      // The system clears that folder.
    }
  };

  /** Where a picture was taken stays here, whatever way it was chosen. Not one byte more moves. */
  const withoutPlace = (file: File, all: boolean) => {
    const open = file.open(at().disk.FileMode.ReadWrite);
    try {
      forgetPlace(
        {
          size: open.size ?? 0,
          read(from, length) {
            open.offset = from;
            return open.readBytes(length);
          },
          write(from, bytes) {
            open.offset = from;
            open.writeBytes(bytes);
          },
        },
        all,
      );
    } finally {
      open.close();
    }
  };

  return {
    async keep({ uri, name, type, asIs }, id) {
      const { native, disk } = at();
      const from = new disk.File(uri);
      if (!asIs && (type ?? from.type)?.startsWith('image/')) {
        const own = `${id}.jpg`;
        if (await native.shrink(uri, draft(own).uri, SIDE, QUALITY)) {
          done(from);
          return { own, name: `${name.replace(/\.[^.]*$/, '') || 'Photo'}.jpg`, type: 'image/jpeg', size: draft(own).size };
        }
      }
      const own = `${id}${/\.\w{1,8}$/.exec(name)?.[0] ?? ''}`;
      const to = draft(own);
      drop(to);
      await from.copy(to);
      try {
        withoutPlace(to, !asIs);
      } catch (error) {
        // Rather not at all than with the place in it.
        drop(to);
        throw error;
      }
      done(from);
      return { own, name, type: type || to.type || 'application/octet-stream', size: to.size };
    },
    uri: (own) => draft(own).uri,
    has: (own) => draft(own).exists,
    sha256: (own) => at().native.sha256(draft(own).uri),
    async put(own, url, headers, onPart, signal) {
      // On iOS the phone goes on with it while the app is away.
      const task = draft(own).createUploadTask(url, {
        httpMethod: 'PUT',
        headers,
        onProgress: ({ bytesSent, totalBytes }) => onPart(totalBytes > 0 ? bytesSent / totalBytes : 0),
      });
      const stop = () => task.cancel();
      if (signal.aborted) throw new Error('stopped');
      signal.addEventListener('abort', stop);
      try {
        return (await task.uploadAsync()).status;
      } finally {
        signal.removeEventListener('abort', stop);
      }
    },
    drop: (own) => drop(draft(own)),
    shelve(own, file) {
      const { folder, file: to } = place(file);
      folder.create({ intermediates: true, idempotent: true });
      if (!to.exists) draft(own).copySync(to);
    },
    shelved(file) {
      // Alone in its folder: the server may call it a little differently than the phone did.
      const { folder } = place(file);
      if (!folder.exists) return undefined;
      const there = folder.list().find(({ name }) => !name.endsWith('.part'));
      return there && { uri: there.uri };
    },
    async fetch(url, file) {
      const { folder, file: to } = place(file);
      const before = cleared;
      folder.create({ intermediates: true, idempotent: true });
      // Under another name until all of it is there.
      const part = new (at().disk.File)(folder, `${Date.now()}.part`);
      try {
        // Not `downloadFileAsync`: on iOS that one uses the cache the whole app shares.
        await at().disk.File.createDownloadTask(url, part, { sessionType: 'foreground' }).downloadAsync();
        if (cleared !== before) throw new Error('cleared');
        drop(to);
        await part.move(to);
      } catch (error) {
        drop(new (at().disk.File)(part.uri));
        throw error;
      }
      return { uri: place(file).file.uri };
    },
    clearShelf() {
      cleared += 1;
      wipe(files().Paths.cache, 'karmax-files');
    },
    clearDrafts() {
      const { Paths } = files();
      wipe(Paths.document, 'karmax-files');
      // What was pasted into the chat's field, before it was ours.
      wipe(Paths.cache, 'karmax-chat');
    },
  };
}

/** A name that is one, on every disk. The end stays: it says what kind of file it is. */
const safe = (name: string) => name.replace(/[/\\:*?"<>|%#\u0000-\u001f]/g, '-').replace(/^\.+/, '').slice(-120);
