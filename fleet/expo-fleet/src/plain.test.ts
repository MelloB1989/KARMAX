import assert from 'node:assert/strict';
import { test } from 'node:test';
import { plainWords } from './plain';

test('marks go, words and names stay', () => {
  const cases: [string, string][] = [
    ['It waits for **one approval**.', 'It waits for one approval.'],
    ['# Done\n\n- the _list_\n- `max_open_files` is 5 * 3 * 2', 'Done the list max_open_files is 5 * 3 * 2'],
    ['See [the page](https://example.com/a_b).', 'See the page.'],
    ['```ts\nconst a = 1;\n```', 'const a = 1;'],
    ['a_b_c and *this*', 'a_b_c and this'],
  ];
  for (const [from, to] of cases) assert.equal(plainWords(from), to);
});
