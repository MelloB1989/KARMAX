import assert from 'node:assert/strict';
import { test } from 'node:test';
import { filesBox, inOrder, sendingOf, sizeText } from './files';
import { defaultWords } from './theme';

const photo = { type: 'image/jpeg' };
const pdf = { type: 'application/pdf' };

test('a size reads as the phone says it', () => {
  const say = (n?: number) => sizeText(n, defaultWords);
  assert.deepEqual(
    [undefined, 0, 999, 1000, 999_499, 999_500, 1_440_000, 9_960_000, 50_000_000].map(say),
    ['', '0 bytes', '999 bytes', '1 KB', '999 KB', '1 MB', '1.4 MB', '10 MB', '50 MB'],
  );
});

test('files stand in rows that do not touch, and never wider than there is room', () => {
  for (const room of [120, 240, 400, 590])
    for (let pictures = 0; pictures < 6; pictures++)
      for (let cards = 0; cards < 3; cards++) {
        const { width, height, frames } = filesBox([...Array(pictures).fill(photo), ...Array(cards).fill(pdf)], room);
        assert.equal(frames.length, pictures + cards);
        for (const [n, a] of frames.entries()) {
          assert.ok(a.x >= 0 && a.x + a.width <= width + 0.01 && a.y + a.height <= height + 0.01);
          for (const b of frames.slice(n + 1))
            assert.ok(a.x + a.width < b.x || a.y + a.height < b.y, 'one is on another');
        }
      }
  assert.equal(filesBox([], 240).height, 0);
});

test('pictures come first, and one that is not ready holds the message', () => {
  assert.deepEqual(inOrder([pdf, photo]), [photo, pdf]);
  assert.equal(sendingOf(undefined), 'ready');
  assert.equal(sendingOf([{ state: 'ready' }, { state: 'uploading' }]), 'waits');
  assert.equal(sendingOf([{ state: 'failed' }, { state: 'uploading' }]), 'failed');
});
