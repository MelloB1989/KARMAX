import type { ChatFile, Words } from './types';

export const isPicture = ({ type }: Pick<ChatFile, 'type'>) => type?.startsWith('image/') ?? false;

/** "1.4 MB", in thousands as the phones count. */
export function sizeText(bytes: number | undefined, words: Pick<Words, 'bytes' | 'kilobytes' | 'megabytes'>): string {
  if (bytes === undefined) return '';
  const say = (word: string, n: number) => word.replace('{n}', String(n));
  if (bytes < 1000) return say(words.bytes, bytes);
  if (bytes < 999_500) return say(words.kilobytes, Math.round(bytes / 1000));
  const mega = bytes / 1_000_000;
  return say(words.megabytes, mega < 9.95 ? Math.round(mega * 10) / 10 : Math.round(mega));
}

export const GAP = 6;
export const WIDEST = 240;
/** Where there is this much room, as on a tablet, the pictures are larger. */
export const MUCH = 500;
export const LARGER = 360;
export const CARD = 56;

/**
 * How the files stand in a bubble that has `room` for them: a single picture is wider than
 * high, several are squares, two in a row; the cards come after them. Nothing here needs the
 * picture itself, so the height is right before it is there.
 */
export function filesBox(files: Pick<ChatFile, 'type'>[], room: number, card = CARD) {
  const width = Math.min(room < MUCH ? WIDEST : LARGER, room);
  const pictures = files.filter(isPicture).length;
  const half = (width - GAP) / 2;
  const frames: { x: number; y: number; width: number; height: number }[] = [];
  let y = 0;
  for (let n = 0; n < pictures; n++) {
    const last = n === pictures - 1;
    // One that is left over has the whole row.
    const wide = last && n % 2 === 0;
    const height = wide ? Math.round(width * 0.72) : half;
    frames.push({ x: n % 2 ? half + GAP : 0, y, width: wide ? width : half, height });
    if (last || n % 2) y += height + GAP;
  }
  for (let left = files.length - pictures; left > 0; left--) {
    frames.push({ x: 0, y, width, height: card });
    y += card + GAP;
  }
  return { width, height: Math.max(y - GAP, 0), frames };
}

/** Pictures first, in the order they came; `filesBox` counts on it. */
export const inOrder = <T extends Pick<ChatFile, 'type'>>(files: T[]): T[] => [
  ...files.filter(isPicture),
  ...files.filter((file) => !isPicture(file)),
];

/** What send does with the files at the field. */
export function sendingOf(files: { state: string }[] | undefined): 'ready' | 'waits' | 'failed' {
  if (files?.some(({ state }) => state === 'failed')) return 'failed';
  return files?.some(({ state }) => state !== 'ready') ? 'waits' : 'ready';
}
