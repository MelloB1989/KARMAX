import assert from 'node:assert/strict';
import { test } from 'node:test';
import { MarkdownStream, parse, plainText } from './markdown';
import type { Block } from './types';

const LONG = `## What is missing

The export works, but **two rows** are wrong, see \`report.ts\`:

1. Amounts are text, *not* numbers
2. The header is there twice
   and it says "Total"
   - only on page 2
   - and in [the preview](https://example.com/p_(1))

| Row | Amount |
|:--|--:|
| Fees | 1,200 |
| Fines \`a|b\` | 30 |

\`\`\`ts
const a = 1;

const b = "**no**";
\`\`\`

> It is ~~done~~ when
> - all pass

- [x] read
- [ ] repair

---
Then https://example.com/a. Done.
`;

const types = (blocks: Block[]) => blocks.map((block) => block.type).join(' ');

test('reads everything an agent writes', () => {
  const blocks = parse(LONG);
  assert.equal(types(blocks), 'heading text list table code quote list rule text');
  const [, text, list, table, code, , tasks, , last] = blocks as any[];
  assert.deepEqual(text.spans[1], { text: 'two rows', bold: true });
  assert.deepEqual(
    list.items.map((i: any) => [i.depth, i.marker]),
    [[0, '1.'], [0, '2.'], [1, '•'], [1, '•']],
  );
  assert.equal(list.items[3].spans[1].href, 'https://example.com/p_(1)');
  assert.deepEqual(table.align, ['left', 'right']);
  assert.equal(table.rows[1][0][1].text, 'a|b');
  assert.equal(code.text, 'const a = 1;\n\nconst b = "**no**";');
  assert.deepEqual(tasks.items.map((i: any) => i.checked), [true, false]);
  assert.equal(last.spans[1].href, 'https://example.com/a');
});

test('a stream ends as the same blocks, whatever the pieces', () => {
  for (const size of [1, 2, 3, 7, 40]) {
    const stream = new MarkdownStream();
    const shown: Block[] = [];
    for (let i = 0; i < LONG.length; i += size) {
      const { from, blocks } = stream.append(LONG.slice(i, i + size));
      assert.ok(from >= shown.length - 1, 'only the last block may change');
      shown.splice(from, shown.length, ...blocks);
    }
    const { from, blocks } = stream.finish();
    shown.splice(from, shown.length, ...blocks);
    assert.deepEqual(shown, parse(LONG), `pieces of ${size}`);
  }
});

test('nobody sees a raw sign while the text arrives', () => {
  const text = LONG.replace(/```[\s\S]*```/, '');
  const stream = new MarkdownStream();
  for (const c of text) {
    stream.append(c);
    const plain = plainText(stream.blocks);
    assert.doesNotMatch(plain, /\*|~~|^#|^\||\]\(|`(?!a)/m, JSON.stringify(plain.slice(-60)));
  }
});

test('underscores in names stay, and what is not markdown stays as it is', () => {
  assert.equal(plainText(parse('a snake_case_name and 2 * 3 * 4')), 'a snake_case_name and 2 * 3 * 4');
  assert.equal(plainText(parse('2024 was good\n2. not a list')), '2024 was good 2. not a list');
});

test('links: chips where the host knows them, and nothing dangerous', () => {
  const [block] = parse('See [Fees](app://intent/fees) and [x](javascript:alert)', {
    resolveLink: (href) => (href.startsWith('app:') ? { title: 'Fees', progress: 0.5 } : undefined),
  }) as any[];
  assert.deepEqual(block.spans[1], { chip: { title: 'Fees', progress: 0.5 }, href: 'app://intent/fees' });
  assert.deepEqual(block.spans[2], { text: ' and x' });
});

test('a long answer stays cheap', () => {
  const stream = new MarkdownStream();
  const start = performance.now();
  for (let i = 0; i < 4000; i++) stream.append(i % 60 === 59 ? 'word.\n\n' : 'word ');
  assert.ok(performance.now() - start < 1500);
  assert.equal(stream.blocks.length, 67);
});
