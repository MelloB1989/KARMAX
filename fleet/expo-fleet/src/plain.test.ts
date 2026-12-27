import assert from 'node:assert/strict';
import { test } from 'node:test';
import { plainWords } from './plain';

test('marks go, words and names stay', () => {
  const cases: [string, string][] = [
    ['It waits for **one approval**.', 'It waits for one approval.'],
    ['# Done\n\n- the _list_\n- `max_open_files` is 5 * 3 * 2', 'Done the list max_open_files is 5 * 3 * 2'],
    ['See [the page](https://example.com/a_b).', 'See the page.'],
    ['```ts\nconst a = 1;\n```', 'const a = 1;'],
    [
      'Nobody said no.\n\n| Part | State |\n|:---|---:|\n| **api** | done |\n| web |  |',
      'Nobody said no. Part, State api, done web',
    ],
    [
      'Nobody said no. | Part | State | |:---|---:| | **api** | a \\| b | | web | | Soon.',
      'Nobody said no. Part, State, api, a | b, web, Soon.',
    ],
    ['| Part | State | |:--…', 'Part, State'],
    ['Run `a | b` or c | d', 'Run a | b or c | d'],
    ['a_b_c and *this*', 'a_b_c and this'],
  ];
  for (const [from, to] of cases) assert.equal(plainWords(from), to);
});
