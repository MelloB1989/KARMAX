import NetInfo from '@react-native-community/netinfo';
import { useEffect, useSyncExternalStore } from 'react';
import { AppState } from 'react-native';
import type { FileShelf } from './pictures';
import type { FileTray } from './tray';
import type { DraftFile } from './types';

const NOTHING: DraftFile[] = [];
const quiet = () => () => {};

/** The files at the field of a chat, and the pictures of its messages. */
export function useFiles(tray: FileTray | undefined, shelf: FileShelf | undefined) {
  const files = useSyncExternalStore(tray?.subscribe ?? quiet, tray?.current ?? (() => NOTHING));
  const pictures = useSyncExternalStore(shelf?.subscribe ?? quiet, shelf?.current ?? (() => undefined));
  useEffect(() => {
    const wake = () => {
      tray?.wake();
      shelf?.wake();
    };
    let online: boolean | null | undefined;
    const net = NetInfo.addEventListener(({ isConnected }) => {
      if (isConnected && online === false) wake();
      online = isConnected;
    });
    const app = AppState.addEventListener('change', (state) => state === 'active' && wake());
    return () => {
      net();
      app.remove();
    };
  }, [tray, shelf]);
  return { files, pictures };
}
