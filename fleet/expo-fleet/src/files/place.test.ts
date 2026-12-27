import assert from 'node:assert/strict';
import { test } from 'node:test';
import { crc32, deflateSync } from 'node:zlib';
import { forgetPlace } from './place';

const bytes = (...parts: (string | number[] | Uint8Array)[]) => Buffer.concat(parts.map((part) => (typeof part === 'string' ? Buffer.from(part, 'latin1') : Buffer.from(part))));
const be = (value: number, size: 2 | 4) => {
  const made = Buffer.alloc(size);
  made.writeUIntBE(value, 0, size);
  return made;
};
/** A made-up place that is found again in any file. */
const LATITUDE = 'LATITUDE';
const CAMERA = 'Camera Works';
const XMP = `<x:xmpmeta exif:GPSLatitude="${LATITUDE}"/>`;

/** A TIFF as Exif has it: the camera's name, and a place far from its directory. */
function exif(little: boolean): Buffer {
  const u16 = (value: number) => (little ? Buffer.from([value & 255, value >> 8]) : be(value, 2));
  const u32 = (value: number) => (little ? Buffer.from(be(value, 4)).reverse() : be(value, 4));
  const entry = (tag: number, type: number, count: number, value: Uint8Array) => Buffer.concat([u16(tag), u16(type), u32(count), value]);
  const first = 8;
  const gps = first + 2 + 2 * 12 + 4;
  const data = gps + 2 + 2 * 12 + 4;
  return Buffer.concat([
    bytes(little ? 'II' : 'MM'), u16(42), u32(first),
    u16(2), entry(0x010f, 2, 12, u32(data + 24)), entry(0x8825, 4, 1, u32(gps)), u32(0),
    u16(2), entry(1, 2, 2, bytes('N\0\0\0')), entry(2, 5, 3, u32(data)), u32(0),
    bytes(LATITUDE.repeat(3)), bytes(CAMERA),
  ]);
}

const run = (file: Buffer, all = false) => {
  const now = Buffer.from(file);
  const is = forgetPlace(
    {
      size: now.length,
      read: (at, length) => Uint8Array.from(now.subarray(at, at + length)),
      write: (at, part) => {
        assert.ok(at >= 0 && at + part.length <= now.length, 'it stays within the file');
        now.set(part, at);
      },
    },
    all,
  );
  return { is, now };
};
const has = (file: Buffer, word: string) => file.includes(Buffer.from(word, 'latin1'));

const segment = (kind: number, body: Buffer) => bytes([0xff, kind], be(body.length + 2, 2), body);
const PICTURE = bytes([0xff, 0xda, 0, 4, 1, 2], 'the picture LATITUDE of it', [0xff, 0xd9]);
const photo = (...before: Buffer[]) =>
  bytes([0xff, 0xd8], ...before, segment(0xe1, bytes('Exif\0\0', exif(false))), segment(0xe1, bytes('http://ns.adobe.com/xap/1.0/\0', XMP)), segment(0xed, bytes('Photoshop 3.0\0', LATITUDE)), PICTURE);

test('a JPEG loses the place, keeps the camera, and its picture is the same', () => {
  const { is, now } = run(photo());
  assert.ok(is);
  assert.ok(has(now, CAMERA));
  assert.ok(now.subarray(-PICTURE.length).equals(PICTURE));
  assert.ok(!has(now.subarray(0, -PICTURE.length), LATITUDE));
  const { now: bare } = run(photo(), true);
  assert.ok(!has(bare, CAMERA));
});

test('a JPEG with a second image in it loses the place of both', () => {
  const mpf = (second: number, base: number) =>
    segment(0xe2, bytes('MPF\0', 'MM', [0, 42], be(8, 4), be(1, 2), be(0xb002, 2), be(7, 2), be(32, 4), be(26, 4), be(0, 4), be(0, 4), be(base, 4), be(0, 4), be(0, 4), be(0, 4), be(9, 4), be(second, 4), be(0, 4)));
  const one = photo(mpf(0, 0));
  // Counted from the "MM" of that list.
  const from = 2 + 4 + 4;
  const { now } = run(bytes(photo(mpf(one.length - from, one.length)), photo()));
  assert.equal(now.toString('latin1').split(CAMERA).length - 1, 2);
  assert.equal(now.toString('latin1').split(LATITUDE).length - 1, 2, 'only the two in the pictures themselves');
});

test('a PNG loses the place, and its sums are right', () => {
  const chunk = (kind: string, body: Buffer) => bytes(be(body.length, 4), kind, body, be(crc32(bytes(kind, body)), 4));
  const picture = chunk('IDAT', deflateSync(Buffer.from([0, 1, 2, 3])));
  const file = bytes('\x89PNG\r\n\x1a\n', chunk('IHDR', Buffer.alloc(13, 1)), chunk('eXIf', exif(true)), chunk('iTXt', bytes('XML:com.adobe.xmp\0\0\0\0\0', XMP)), chunk('tEXt', bytes('Title\0Lamp')), picture, chunk('IEND', Buffer.alloc(0)));
  for (const all of [false, true]) {
    const { now } = run(file, all);
    assert.ok(!has(now, LATITUDE));
    assert.equal(has(now, CAMERA), !all);
    assert.equal(has(now, 'Lamp'), !all);
    assert.ok(has(now, picture.toString('latin1')));
    for (let at = 8; at < now.length; ) {
      const length = now.readUInt32BE(at);
      assert.equal(now.readUInt32BE(at + 8 + length), crc32(now.subarray(at + 4, at + 8 + length)));
      at += 12 + length;
    }
  }
});

test('a WebP, a GIF and a TIFF lose it', () => {
  const part = (kind: string, body: Buffer) => bytes(kind, Buffer.from(be(body.length, 4)).reverse(), body, body.length % 2 ? [0] : []);
  const inside = bytes('WEBP', part('VP8 ', bytes('odd')), part('EXIF', exif(true)), part('XMP ', bytes(XMP)));
  const webp = run(bytes('RIFF', Buffer.from(be(inside.length, 4)).reverse(), inside)).now;
  assert.ok(!has(webp, LATITUDE) && has(webp, CAMERA) && has(webp, 'odd'));

  const lead = Buffer.from([1, ...Array.from({ length: 256 }, (_, n) => 255 - n), 0]);
  const image = bytes([0x2c, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2, 2, 0x44, 1, 0]);
  const gif = bytes('GIF89a', [1, 0, 1, 0, 0x80, 0, 0], Buffer.alloc(6), [0x21, 0xff, 11], 'XMP DataXMP', XMP.repeat(20), lead, image, [0x3b]);
  const now = run(gif).now;
  assert.ok(!has(now, LATITUDE));
  // Whoever passes over the blocks still comes to the image.
  let at = 19 + 14;
  while (now[at]) at += 1 + (now[at] as number);
  assert.ok(now.subarray(at + 1).equals(bytes(image, [0x3b])));

  const tiff = run(exif(true)).now;
  assert.ok(!has(tiff, LATITUDE) && has(tiff, CAMERA));
});

test('a HEIC loses the place of every note in it', () => {
  const box = (kind: string, ...body: (string | number[] | Buffer)[]) => {
    const all = bytes(...body);
    return bytes(be(all.length + 8, 4), kind, all);
  };
  const note = bytes(be(6, 4), 'Exif\0\0', exif(false));
  const words = bytes(XMP);
  const item = (id: number, type: string, more = '') => box('infe', [2, 0, 0, 0], be(id, 2), [0, 0], type, '\0', more);
  const meta = (at: number) =>
    box('meta', [0, 0, 0, 0],
      box('iinf', [0, 0, 0, 0], be(3, 2), item(1, 'hvc1'), item(2, 'Exif'), item(3, 'mime', 'application/rdf+xml\0')),
      box('iloc', [1, 0, 0, 0], [0x44, 0], be(3, 2),
        be(1, 2), be(0, 2), be(0, 2), be(1, 2), be(at, 4), be(8, 4),
        be(2, 2), be(0, 2), be(0, 2), be(1, 2), be(at + 8, 4), be(note.length, 4),
        be(3, 2), be(1, 2), be(0, 2), be(1, 2), be(0, 4), be(words.length, 4)),
      box('idat', words));
  const type = box('ftyp', 'heic', [0, 0, 0, 0]);
  const file = bytes(type, meta(type.length + meta(0).length + 8), box('mdat', LATITUDE, note));
  const { is, now } = run(file);
  assert.ok(is && has(now, CAMERA));
  assert.equal(now.toString('latin1').split(LATITUDE).length - 1, 1, 'only the one in the picture');
});

/** A film as phones write it: the place in both lists, in a track, and as XMP. */
function film(): Buffer {
  const box = (kind: string, ...body: (string | number[] | Buffer)[]) => {
    const all = bytes(...body);
    return bytes(be(all.length + 8, 4), kind, all);
  };
  const key = (name: string) => bytes(be(name.length + 8, 4), 'mdta', name);
  const note = (kind: string, value: string) => box(kind, box('data', be(1, 4), be(0, 4), value));
  const quicktime = box('meta',
    box('hdlr', Buffer.alloc(24)),
    box('keys', be(0, 4), be(2, 4), key('com.apple.quicktime.make'), key('com.apple.quicktime.location.ISO6709')),
    box('ilst', note('\0\0\0\x01', CAMERA), note('\0\0\0\x02', LATITUDE)));
  const itunes = box('meta', be(0, 4), box('hdlr', Buffer.alloc(24)), box('ilst', note('\xa9xyz', LATITUDE), note('\xa9too', 'Lamp')));
  const user = box('udta', box('\xa9xyz', [0, 8, 0, 0], LATITUDE), box('loci', LATITUDE), box('XMP_', XMP), itunes);
  return bytes(
    box('ftyp', 'qt  ', be(0, 4)),
    // Its size in 64 bits, as that of a long one.
    be(1, 4), 'mdat', be(0, 4), be(16 + 8, 4), LATITUDE,
    box('moov', box('trak', user), user, quicktime),
    box('uuid', [0xbe, 0x7a, 0xcf, 0xcb, 0x97, 0xa9, 0x42, 0xe8, 0x9c, 0x71, 0x99, 0x94, 0x91, 0xe3, 0xaf, 0xac], XMP),
  );
}

test('a film loses the place, wherever phones write it, and nothing in it moves', () => {
  const { is, now } = run(film());
  assert.ok(is && has(now, CAMERA) && has(now, 'Lamp') && has(now, 'location.ISO6709'));
  assert.equal(now.length, film().length);
  assert.equal(now.toString('latin1').split(LATITUDE).length - 1, 1, 'only the one in the film itself');
});

test('what is no picture stays as it is, and a broken one does no harm', () => {
  const words = bytes(`only words, ${LATITUDE}`);
  assert.deepEqual(run(words), { is: false, now: words });
  let seed = 7;
  const chance = (most: number) => (seed = (seed * 48271) % 2147483647) % most;
  for (const whole of [photo(), film(), exif(true), bytes('\x89PNG\r\n\x1a\n', be(9, 4), 'eXIf', exif(false))]) {
    for (let n = 0; n < 300; n++) {
      const broken = Buffer.from(whole.subarray(0, 40 + chance(whole.length - 40)));
      for (let i = 0; i < 4; i++) broken[4 + chance(broken.length - 4)] = chance(256);
      run(broken);
    }
  }
});
