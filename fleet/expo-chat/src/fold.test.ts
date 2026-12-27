import assert from 'node:assert/strict';
import { test } from 'node:test';
import { foldsFrom, headOf } from './fold';

const rows = (n: number) => Array.from({ length: n }, (_, row) => `row ${row}`).join('\n');

test('a message is cut only when at least four lines would be hidden', () => {
  assert.equal(foldsFrom(10), 14);
  assert.equal(foldsFrom(0), Infinity);
});

test('of a long message only the beginning is looked at', () => {
  assert.equal(headOf(rows(15), 10), rows(15));
  assert.equal(headOf(rows(5000), 10), rows(15));
  assert.equal(headOf('x'.repeat(200_000), 10).length, 4000);
  assert.equal(headOf('', 10), '');
  assert.equal(headOf(rows(5000), 0), rows(5000));
});

test('no letter is cut in two', () => {
  assert.equal(headOf(`${'x'.repeat(3999)}😀${'x'.repeat(9)}`, 10), 'x'.repeat(3999));
  assert.equal(headOf(`${'x'.repeat(3998)}😀${'x'.repeat(9)}`, 10), `${'x'.repeat(3998)}😀`);
});
