import assert from 'node:assert/strict';
import { test } from 'node:test';
import { BURST } from '../demo/script.mjs';
import { parse } from './markdown';
import { Rows } from './rows';
import type { Block, NativeAnswer } from './types';
import { Pace, sizeOf } from './web/pace';

const size = (blocks: Block[]) => blocks.reduce((sum, block) => sum + sizeOf(block), 0);

/** Lets out what `arrives` ([second, beats that are here by then]) and tells how much is shown each frame. */
function run(arrives: [number, number][]) {
  const pace = new Pace();
  const shown: number[] = [];
  let out = 0;
  for (let frame = 0; frame < 1200; frame++) {
    const here = arrives.findLast(([at]) => at <= frame / 60)?.[1] ?? 0;
    out += pace.due(here - out, 1 / 60);
    shown.push(out);
    if (out >= (arrives[arrives.length - 1]?.[1] ?? 0) - 0.001) break;
  }
  return { shown, seconds: shown.length / 60 };
}

test('an answer that comes in one piece flows in evenly', () => {
  const whole = size(parse(BURST));
  const first = size(parse(BURST.slice(0, 1521)));
  const { shown, seconds } = run([[0, first], [0.1, whole]]);
  assert.ok(seconds > 1.5 && seconds < 2.5, `${seconds} s`);
  assert.ok((shown[1] ?? 0) >= 1, 'the first words are there at once');
  // Not a flood that dries up: each quarter of the time brings about a quarter of the text.
  for (const part of [0.25, 0.5, 0.75]) {
    const there = (shown[Math.floor(shown.length * part)] ?? 0) / whole;
    assert.ok(Math.abs(there - part) < 0.08, `${there} of it after ${part} of the time`);
  }
});

test('more text is written faster, and never for longer than four seconds', () => {
  let before = 0;
  for (const words of [60, 150, 300, 600, 1200, 5000, 20000]) {
    const { seconds } = run([[0, words]]);
    assert.ok(seconds <= 4, `${words} words: ${seconds} s`);
    assert.ok(words / seconds > before, `${words} words are not faster`);
    before = words / seconds;
  }
});

test('small pieces are followed closely, also after a burst', () => {
  const stream = Array.from({ length: 200 }, (_, n): [number, number] => [n * 0.1, (n + 1) * 4]);
  const { shown } = run(stream);
  for (let n = 20; n < 180; n++) assert.ok((n + 1) * 4 - (shown[n * 6 + 5] ?? 0) < 40 * 0.45 + 5);
  const after = stream.map(([at, words]): [number, number] => [at, words + 300]);
  const late = run(after).shown;
  assert.ok(150 * 4 + 300 - (late[149 * 6 + 5] ?? 0) < 40 * 0.45 + 5, 'the burst is caught up with');
});

test('text that is faster than its item goes with it, and the rest by a patch', () => {
  const patches: [number, Block[], boolean][] = [];
  const rows = new Rows((_, from, blocks, done) => void patches.push([from, blocks, done]));
  rows.append('a', BURST.slice(0, 1521), true);
  const [first] = rows.of([{ kind: 'answer', id: 'a', text: '', done: false }]) as [NativeAnswer];
  assert.equal(first.done, false);
  assert.ok(size(first.blocks) > 200);
  const [last] = rows.of([{ kind: 'answer', id: 'a', text: BURST, done: true }]) as [NativeAnswer];
  assert.deepEqual(last.blocks, parse(BURST));
  const [from, blocks, done] = patches[0] ?? assert.fail('no patch');
  assert.ok(done);
  assert.deepEqual([...first.blocks.slice(0, from), ...blocks], last.blocks);
});
