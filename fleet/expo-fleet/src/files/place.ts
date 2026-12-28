/**
 * Takes the place out of a picture without touching the picture: what says where it was
 * taken is overwritten where it lies, and nothing in the file moves. JPEG with further
 * images in it, PNG, WebP, GIF, TIFF and most raw files, HEIC and AVIF, and films (MOV, MP4).
 * Not: a track beside the film that says where the camera was at every moment.
 */

/** A file that is open to read and to write. `read` gives less at its end. */
export type Bytes = { size: number; read(at: number, length: number): Uint8Array; write(at: number, bytes: Uint8Array): void };

/** The largest piece of metadata that is read at once. */
const LARGEST = 32 << 20;
/** A file that points in circles ends some time. */
const MOST = 2000;

const TIFF = { subs: 0x014a, xmp: 0x02bc, iptc: 0x83bb, photoshop: 0x8649, exif: 0x8769, gps: 0x8825 };
const SIZES = [0, 1, 1, 2, 4, 8, 1, 1, 2, 4, 8, 4, 8, 4];

const text = (bytes: Uint8Array) => {
  let all = '';
  for (const one of bytes) all += String.fromCharCode(one);
  return all;
};

/** False: it is none of these. `all`: everything a camera or a program noted goes, where the format allows it. */
export function forgetPlace(disk: Bytes, all = false): boolean {
  const { size } = disk;
  const file: Bytes = {
    size,
    read: (at, length) => disk.read(at, length),
    // A broken file may name places after its end. It does not grow.
    write: (at, bytes) => void (at >= 0 && at + bytes.length <= size && disk.write(at, bytes)),
  };
  const head = file.read(0, 32);
  const name = text(head);
  if (name.startsWith('\xff\xd8\xff')) jpeg(file, 0, all);
  else if (name.startsWith('\x89PNG\r\n\x1a\n')) png(file, all);
  else if (name.startsWith('RIFF') && name.slice(8, 12) === 'WEBP') webp(file, all);
  else if (name.startsWith('GIF8')) gif(file, head);
  else if (/^(II[*U]\0|MM\0\*|IIR[OS])/.test(name)) tiff(file, 0, file.size);
  else if (name.slice(4, 8) === 'ftyp') boxed(file);
  else return false;
  return true;
}

const numbers = (bytes: Uint8Array) => new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);

function fill(file: Bytes, from: number, to: number, value = 0) {
  const end = Math.min(to, file.size);
  for (let at = from; at < end; at += 1 << 16) file.write(at, new Uint8Array(Math.min(1 << 16, end - at)).fill(value));
}

/** One small number after another, without a request to the disk for each. */
class Reader {
  private from = 0;
  private bytes: Uint8Array = new Uint8Array(0);
  constructor(private file: Bytes) {}
  /** Undefined where the file has ended. */
  view(at: number, length: number): DataView | undefined {
    if (at < 0 || at + length > this.file.size) return undefined;
    if (at < this.from || at + length > this.from + this.bytes.length) {
      this.from = at;
      this.bytes = this.file.read(at, Math.max(length, 4096));
      if (this.bytes.length < length) return undefined;
    }
    return numbers(this.bytes.subarray(at - this.from, at - this.from + length));
  }
  name(at: number, length: number): string {
    const view = this.view(at, length);
    return view ? text(new Uint8Array(view.buffer, view.byteOffset, length)) : '';
  }
}

/** The same words of XML with nothing in them: XMP has the place too. */
const blank = (file: Bytes, from: number, to: number) => fill(file, from, to, 0x20);

/** Exif is a TIFF without a picture. Offsets in it count from its own beginning. */
function tiff(file: Bytes, from: number, to: number) {
  const reader = new Reader(file);
  const order = reader.name(from, 2);
  if (order !== 'II' && order !== 'MM') return;
  const little = order === 'II';
  const u16 = (at: number) => (from + at + 2 <= to ? reader.view(from + at, 2)?.getUint16(0, little) : undefined);
  const u32 = (at: number) => (from + at + 4 <= to ? reader.view(from + at, 4)?.getUint32(0, little) : undefined);
  // What is wiped, only at the end: the pages are read from a copy.
  const wipe: [from: number, to: number, value: number][] = [];
  const seen = new Set<number>();
  const next = [u32(4) ?? 0];
  const places: number[] = [];
  /** Where the values of an entry lie, and how many bytes they are. */
  const values = (at: number) => {
    const size = (SIZES[u16(at + 2) ?? 0] ?? 1) * (u32(at + 4) ?? 0);
    return { at: size <= 4 ? at + 8 : (u32(at + 8) ?? 0), size };
  };
  while (next.length > 0 && seen.size < MOST) {
    const at = next.pop() as number;
    if (at === 0 || seen.has(at)) continue;
    seen.add(at);
    const count = u16(at) ?? 0;
    for (let n = 0; n < count; n++) {
      const entry = at + 2 + n * 12;
      const tag = u16(entry);
      if (tag === undefined) break;
      const is = values(entry);
      if (tag === TIFF.gps) places.push(u32(entry + 8) ?? 0);
      else if (tag === TIFF.exif) next.push(u32(entry + 8) ?? 0);
      else if (tag === TIFF.subs) for (let i = 0; i < Math.min(is.size / 4, 64); i++) next.push(u32(is.at + i * 4) ?? 0);
      else if (tag === TIFF.xmp) wipe.push([is.at, is.at + is.size, 0x20]);
      else if (tag === TIFF.iptc || tag === TIFF.photoshop) wipe.push([is.at, is.at + is.size, 0]);
    }
    next.push(u32(at + 2 + count * 12) ?? 0);
  }
  const versions: number[] = [];
  for (const at of places) {
    const count = u16(at) ?? 0;
    if (at < 8 || seen.has(at) || count === 0 || count > 200) continue;
    for (let n = 0; n < count; n++) {
      const is = values(at + 2 + n * 12);
      wipe.push([is.at, is.at + is.size, 0]);
    }
    wipe.push([at + 2, at + 2 + count * 12, 0]);
    versions.push(at);
  }
  for (const [begin, end, value] of wipe) if (begin >= 8) fill(file, from + begin, Math.min(from + end, to), value);
  for (const at of versions) {
    // It must have one entry: which version of the rules for a place it follows.
    const entry = new Uint8Array(14);
    const view = numbers(entry);
    view.setUint16(0, 1, little);
    view.setUint16(4, 1, little);
    view.setUint32(6, 4, little);
    entry.set([2, 3, 0, 0], 10);
    file.write(from + at, entry);
  }
}

function jpeg(file: Bytes, start: number, all: boolean, more = true) {
  const reader = new Reader(file);
  const images: number[] = [];
  let at = start + 2;
  for (let n = 0; n < MOST; n++) {
    const head = reader.view(at, 4);
    if (!head || head.getUint8(0) !== 0xff) break;
    const kind = head.getUint8(1);
    if (kind === 0xff) {
      at += 1;
      continue;
    }
    // The picture itself begins, or it is over.
    if (kind === 0xda || kind === 0xd9) break;
    const [from, to] = [at + 4, at + 2 + head.getUint16(2)];
    const name = reader.name(from, Math.min(36, Math.max(0, to - from)));
    if (kind === 0xe1) {
      if (all) fill(file, from, to);
      else if (name.startsWith('Exif\0')) tiff(file, from + 6, to);
      else if (name.startsWith('http://ns.adobe.com/xap/1.0/\0')) blank(file, from + 29, to);
      // The rest of a long one, after its name, its sum and two numbers.
      else if (name.startsWith('http://ns.adobe.com/xmp/extension/\0')) blank(file, from + 75, to);
    } else if (kind === 0xed) fill(file, from, to);
    else if (kind === 0xe2 && name.startsWith('MPF\0') && more) images.push(...further(reader, from + 4));
    at = to;
  }
  // Every image of it has its own notes.
  for (const image of images) if (reader.name(image, 2) === '\xff\xd8') jpeg(file, image, all, false);
}

/** Where the other images of a JPEG with several are. */
function further(reader: Reader, from: number): number[] {
  const little = reader.name(from, 2) === 'II';
  const u32 = (at: number) => reader.view(from + at, 4)?.getUint32(0, little) ?? 0;
  const directory = u32(4);
  const count = reader.view(from + directory, 2)?.getUint16(0, little) ?? 0;
  for (let n = 0; n < Math.min(count, 100); n++) {
    const entry = directory + 2 + n * 12;
    if (reader.view(from + entry, 2)?.getUint16(0, little) !== 0xb002) continue;
    const [size, at] = [u32(entry + 4), u32(entry + 8)];
    const found: number[] = [];
    for (let i = 0; i < Math.min(size / 16, 100); i++) {
      const offset = u32(at + i * 16 + 8);
      if (offset > 0) found.push(from + offset);
    }
    return found;
  }
  return [];
}

function png(file: Bytes, all: boolean) {
  const reader = new Reader(file);
  let at = 8;
  while (at < file.size) {
    const head = reader.view(at, 8);
    if (!head) return;
    const length = head.getUint32(0);
    const kind = reader.name(at + 4, 4);
    if (/^(eXIf|[tzi]TXt|tEXt)$/.test(kind)) {
      // It is cut off there: no program shows a picture after it.
      if (at + 12 + length > file.size) return fill(file, at + 8, file.size);
      const key = reader.name(at + 8, Math.min(length, 80)).split('\0')[0] ?? '';
      if (kind === 'eXIf' && !all) {
        if (length > LARGEST) throw new Error('too much in it');
        tiff(file, at + 8, at + 8 + length);
        const sum = new Uint8Array(4);
        numbers(sum).setUint32(0, crc(file.read(at + 4, length + 4)));
        file.write(at + 8 + length, sum);
      } else if (all || /^XML:com\.adobe\.xmp$|^Raw profile type|gps|location|latitude|longitude/i.test(key)) {
        // A kind nobody knows, and that everybody may pass over.
        fill(file, at + 8, at + 8 + length);
        const kindOf = new Uint8Array([0x76, 0x6f, 0x49, 0x64]);
        file.write(at + 4, kindOf);
        const sum = new Uint8Array(4);
        numbers(sum).setUint32(0, crc(kindOf, length));
        file.write(at + 8 + length, sum);
      }
    }
    if (kind === 'IEND') return;
    at += 12 + length;
  }
}

/** The sum of a PNG over these, and over so many zeros after them. */
function crc(bytes: Uint8Array, zeros = 0): number {
  let sum = 0xffffffff;
  const one = (byte: number) => {
    sum ^= byte;
    for (let bit = 0; bit < 8; bit++) sum = sum & 1 ? (sum >>> 1) ^ 0xedb88320 : sum >>> 1;
  };
  for (const byte of bytes) one(byte);
  for (let n = 0; n < zeros; n++) one(0);
  return (sum ^ 0xffffffff) >>> 0;
}

function webp(file: Bytes, all: boolean) {
  const reader = new Reader(file);
  let at = 12;
  while (at < file.size) {
    const kind = reader.name(at, 4);
    const length = reader.view(at + 4, 4)?.getUint32(0, true);
    if (length === undefined) return;
    const [from, to] = [at + 8, at + 8 + length];
    if (kind === 'XMP ') blank(file, from, to);
    else if (kind === 'EXIF') {
      if (all) fill(file, from, to);
      // Some write the name that it has in a JPEG before it.
      else tiff(file, reader.name(from, 5) === 'Exif\0' ? from + 6 : from, to);
    }
    at = to + (length % 2);
  }
}

function gif(file: Bytes, head: Uint8Array) {
  const reader = new Reader(file);
  const table = (flags: number) => (flags & 0x80 ? 3 * 2 ** ((flags & 7) + 1) : 0);
  /** After the blocks that begin there. */
  const past = (from: number) => {
    let at = from;
    for (;;) {
      const length = reader.view(at, 1)?.getUint8(0);
      if (length === undefined) return file.size;
      at += 1 + length;
      if (length === 0) return at;
    }
  };
  let at = 13 + table(head[10] ?? 0);
  while (at < file.size) {
    const kind = reader.view(at, 1)?.getUint8(0);
    if (kind === 0x21) {
      const label = reader.view(at + 1, 1)?.getUint8(0);
      const end = past(at + 2);
      if (label === 0xff && reader.name(at + 3, 11) === 'XMP DataXMP') {
        // Its words are read as blocks as well; the 258 bytes at its end lead out of them from anywhere.
        blank(file, at + 14, end - 258);
      }
      at = end;
    } else if (kind === 0x2c) at = past(at + 11 + table(reader.view(at + 9, 1)?.getUint8(0) ?? 0));
    else return;
  }
}

/** The names of notes about the place, in the lists of a film. */
const PLACE = /location|gps|xyz/i;
/** What Adobe calls XMP, where a box has a number for a name. */
const XMP_BOX = '\xbe\x7a\xcf\xcb\x97\xa9\x42\xe8\x9c\x71\x99\x94\x91\xe3\xaf\xac';
const CANON_BOX = '\x85\xc0\xb6\x87\x82\x0f\x11\xe0\x81\x11\xf4\xce\x46\x2b\x6a\x48';

/** HEIC, AVIF and films: boxes. In `meta` a picture has a list of what is in the file and where. */
function boxed(file: Bytes) {
  const reader = new Reader(file);
  type Box = { kind: string; from: number; to: number };
  const boxes = (from: number, to: number): Box[] => {
    const found: Box[] = [];
    for (let at = from; at + 8 <= to && found.length < MOST; ) {
      const head = reader.view(at, 16) ?? reader.view(at, 8);
      if (!head) break;
      let [size, begin] = [head.getUint32(0), at + 8];
      if (size === 1 && head.byteLength === 16) [size, begin] = [head.getUint32(8) * 2 ** 32 + head.getUint32(12), at + 16];
      else if (size === 0) size = to - at;
      if (size < 8) break;
      found.push({ kind: reader.name(at + 4, 4), from: begin, to: Math.min(at + size, to) });
      at += size;
    }
    return found;
  };
  const u8 = (at: number) => reader.view(at, 1)?.getUint8(0) ?? 0;
  const u16 = (at: number) => reader.view(at, 2)?.getUint16(0) ?? 0;
  const u32 = (at: number) => reader.view(at, 4)?.getUint32(0) ?? 0;

  /** A list of notes: by name, or by a number that counts the names in `keys`. */
  const notes = (from: number, to: number) => {
    const inside = boxes(from, to);
    const keys: string[] = [];
    const names = inside.find(({ kind }) => kind === 'keys');
    if (names) {
      for (let at = names.from + 8; at + 8 <= names.to && keys.length < MOST; ) {
        const size = u32(at);
        if (size < 8) break;
        keys.push(reader.name(at + 8, Math.min(size - 8, 200, names.to - at - 8)));
        at += size;
      }
    }
    for (const list of inside.filter(({ kind }) => kind === 'ilst')) {
      for (const note of boxes(list.from, list.to)) {
        const name = keys[u32(note.from - 4) - 1] ?? note.kind;
        if (!PLACE.test(name)) continue;
        // After what kind of value it is, and for which country.
        for (const value of boxes(note.from, note.to)) if (value.kind === 'data') blank(file, value.from + 8, value.to);
      }
    }
  };
  const film = (from: number, to: number, depth = 0) => {
    for (const box of boxes(from, to)) {
      if (['moov', 'trak', 'udta'].includes(box.kind) && depth < 4) film(box.from, box.to, depth + 1);
      else if (box.kind === 'meta' && depth > 0) notes(reader.name(box.from + 4, 4) === 'hdlr' ? box.from : box.from + 4, box.to);
      else if (box.kind === '\xa9xyz' || box.kind === 'loci') fill(file, box.from, box.to);
      else if (box.kind === 'XMP_') blank(file, box.from, box.to);
      else if (box.kind === 'uuid') {
        const name = reader.name(box.from, 16);
        if (name === XMP_BOX) blank(file, box.from + 16, box.to);
        // Canon's raw files: the fourth of these is the place, and nothing else.
        else if (name === CANON_BOX) for (const one of boxes(box.from + 16, box.to)) if (one.kind === 'CMT4') fill(file, one.from, one.to);
      }
    }
  };
  film(0, file.size);

  for (const meta of boxes(0, file.size).filter(({ kind }) => kind === 'meta')) {
    const inside = boxes(meta.from + 4, meta.to);
    const [iinf, iloc, idat] = ['iinf', 'iloc', 'idat'].map((kind) => inside.find((box) => box.kind === kind));
    if (!iinf || !iloc) continue;
    const kinds = new Map<number, string>();
    for (const { kind, from, to } of boxes(iinf.from + (u8(iinf.from) === 0 ? 6 : 8), iinf.to)) {
      if (kind !== 'infe' || u8(from) < 2) continue;
      const wide = u8(from) === 3 ? 4 : 2;
      const type = reader.name(from + 4 + wide + 2, 4);
      const rest = from + 4 + wide + 6;
      const words = type === 'mime' ? reader.name(rest, Math.min(to - rest, 200)) : '';
      if (type === 'Exif' || words.includes('rdf+xml')) kinds.set(wide === 4 ? u32(from + 4) : u16(from + 4), type);
    }

    const version = u8(iloc.from);
    const sizes = u16(iloc.from + 4);
    const [offsets, lengths, base] = [sizes >> 12, (sizes >> 8) & 15, (sizes >> 4) & 15];
    const index = version > 0 ? sizes & 15 : 0;
    let at = iloc.from + 6;
    const take = (size: number) => {
      const value = size === 8 ? u32(at) * 2 ** 32 + u32(at + 4) : size === 4 ? u32(at) : size === 2 ? u16(at) : 0;
      at += size;
      return value;
    };
    const wide = version < 2 ? 2 : 4;
    const count = take(wide);
    for (let n = 0; n < count && at < iloc.to; n++) {
      const id = take(wide);
      const way = version > 0 ? take(2) & 15 : 0;
      at += 2;
      const begin = take(base);
      const parts = take(2);
      for (let i = 0; i < parts && at < iloc.to; i++) {
        at += index;
        const from = begin + take(offsets) + (way === 1 ? (idat?.from ?? NaN) : 0);
        const to = Math.min(from + take(lengths), file.size);
        const kind = kinds.get(id);
        if (!kind || way > 1 || !(from < to)) continue;
        if (kind === 'mime') blank(file, from, to);
        // How far its beginning is, then perhaps the name it has in a JPEG.
        else if (parts === 1) tiff(file, from + 4 + u32(from), to);
        else fill(file, from, to);
      }
    }
  }
}
