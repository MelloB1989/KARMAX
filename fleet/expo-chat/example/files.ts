import type { ChatFile, ComposerFile, Item } from '@karmax/expo-chat';

const ABC = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/';
function base64(bytes: number[]): string {
  let out = '';
  for (let i = 0; i < bytes.length; i += 3) {
    const [a = 0, b = 0, c = 0] = bytes.slice(i, i + 3);
    out += ABC[a >> 2]! + ABC[((a & 3) << 4) | (b >> 4)]! + (i + 1 < bytes.length ? ABC[((b & 15) << 2) | (c >> 6)]! : '=') + (i + 2 < bytes.length ? ABC[c & 63]! : '=');
  }
  return out;
}

/** A made-up landscape as a BMP: no photo has to be in the app. */
function scene(width: number, height: number, hue: number): string {
  const four = (n: number) => [n & 255, (n >> 8) & 255, (n >> 16) & 255, (n >> 24) & 255];
  const row = (width * 3 + 3) & ~3;
  const bytes = [0x42, 0x4d, ...four(54 + row * height), ...four(0), ...four(54), ...four(40), ...four(width), ...four(height), 1, 0, 24, 0, ...four(0), ...four(row * height), ...four(0), ...four(0), ...four(0), ...four(0)];
  for (let y = 0; y < height; y++) {
    for (let x = 0; x < width; x++) {
      const up = y / height;
      const hill = 0.3 + 0.12 * Math.sin((x / width) * 5 + hue) + 0.05 * Math.sin((x / width) * 17);
      const sun = Math.hypot((x - width * 0.7) / height, up - 0.75) < 0.1;
      const [r, g, b] = sun ? [255, 236, 200] : up < hill ? [38 + hue * 12, 62 + up * 120, 72] : [120 + 110 * up, 120 + hue * 14, 190 - 60 * up];
      bytes.push(b, g, r);
    }
    while ((bytes.length - 54) % row) bytes.push(0);
  }
  return `data:image/bmp;base64,${base64(bytes)}`;
}

const photo = (id: string, n: number, wide = true): ChatFile & { made: string } => ({
  id, name: `Photo ${n}.jpg`, size: 1_240_000 + n * 91_000, type: 'image/jpeg', made: scene(wide ? 96 : 60, wide ? 64 : 88, n),
});
const PHOTOS = [photo('p1', 1), photo('p2', 2, false), photo('p3', 3), photo('p4', 4)];
const bare = ({ made: _, ...file }: ChatFile & { made: string }): ChatFile => file;
const PAPER: ChatFile = { id: 'd1', name: 'Rows of the last import, all of them.pdf', size: 4_300_000, type: 'application/pdf' };

/** What `onPictures` is answered with; `p4` could not be had. */
export const pictureOf = (id: string) => (id === 'p4' ? '' : (PHOTOS.find((one) => one.id === id)?.made ?? ''));

const LONG = Array.from({ length: 24 }, (_, i) => `Row ${i + 1}: the date is read, the amount is not.`).join('\n');
export const withFiles: Item[] = [
  { kind: 'mine', id: 'f1', text: 'This is what it shows.', files: [bare(PHOTOS[0]!)], state: 'sent' },
  { kind: 'answer', id: 'fa1', text: 'The date is **in the wrong place**.', done: true },
  { kind: 'mine', id: 'f2', text: '', files: PHOTOS.slice(0, 3).map(bare), state: 'sent' },
  { kind: 'mine', id: 'f3', text: LONG, files: [bare(PHOTOS[3]!), PAPER], state: 'sent' },
  { kind: 'mine', id: 'f4', text: '', files: [PAPER], state: 'failed' },
  { kind: 'answer', id: 'fa2', text: 'I have read all of them.', done: true },
];

/** At the field: one is there, one is on its way, one failed. */
export const atField: ComposerFile[] = [
  { ...bare(PHOTOS[0]!), id: 'c1', uri: PHOTOS[0]!.made, state: 'ready' },
  { ...bare(PHOTOS[1]!), id: 'c2', uri: PHOTOS[1]!.made, state: 'uploading', progress: 0.35 },
  { ...PAPER, id: 'c3', state: 'failed', note: 'No network' },
];
