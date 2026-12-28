import type { Item } from '@karmax/expo-chat';

/* A made-up conversation. No person, company or project in it is real. */

const MINUTE = 60_000;
export const START = Date.UTC(2030, 4, 12, 9, 0);

export const ANSWER = `The import stops because **two files use another date format**. The rest is ready.

## What I found

| File | Rows | State |
|:--|--:|:--|
| spring.csv | 1,204 | read |
| summer.csv | 988 | read |
| autumn.csv | 1,377 | stops at row 41 |

In \`autumn.csv\` the day comes first, so \`13/09\` is taken for month 13:

\`\`\`ts
const date = parse(row.date, 'dd/MM/yyyy');
if (!date.valid) throw new RowError(row.line);
\`\`\`

There are two ways on:

1. Read both formats, and ask only where a date could be either
2. Refuse the file and say which rows are wrong

I would take the first. It touches [Import a year of readings](example://plan/import) and nothing else.`;

export const BEFORE = `It waits for one thing only: somebody has to say which date format is right.

- The reader itself is **done and tested**
- The page that shows the rows is in review
- Nothing else depends on it`;

/** All of it comes at once, after a long thought. */
export const BURST = `${ANSWER}

## What it takes

${BEFORE}

The rows that were read with day and month changed over have to be read again. They can be found by their run, so nothing else is touched, and the page that shows them needs no change.

A reader that looks at the whole column first needs to ask only when no day in it is above twelve. In the files we have that is never so, and whoever sends the next one is asked once, not for every row.

Shall I begin with the reader? What is wrong today stays marked until the next run is through.`;

/** What the chat shows when it opens. */
export const opening: Item[] = [
  { kind: 'day', id: 'd1', text: 'Today' },
  { kind: 'mine', id: 'm1', text: 'Why does the import wait?', at: START, state: 'sent' },
  { kind: 'work', id: 'w1', since: START, seconds: 74, steps: [
    { label: 'Read the plan', state: 'done' },
    { label: 'Looked at the last run', detail: 'runs/214.log', state: 'done' },
    { label: 'Compared the three files', detail: 'data/*.csv', state: 'done' },
  ] },
  { kind: 'answer', id: 'a1', text: BEFORE, done: true, at: START + MINUTE },
];

export const asked = 'Can you find out which files are wrong, and what we could do?';

export const steps = [
  { label: 'Reading the three files', detail: 'data/*.csv' },
  { label: 'Running the import again', detail: 'pnpm import --dry-run' },
  { label: 'Looking at row 41', detail: 'data/autumn.csv' },
];

export const question: Item = {
  kind: 'question',
  id: 'q1',
  questions: [
    {
      header: 'Dates',
      text: 'Which format should win when a date could be both?',
      options: [
        { label: 'Day first', about: 'As in autumn.csv, 13/09' },
        { label: 'Month first', about: 'As in the two older files' },
        { label: 'Ask each time', about: 'Slower, but never wrong' },
      ],
      own: true,
    },
  ],
};

export const card: Item = {
  kind: 'card',
  id: 'c1',
  tone: 'change',
  title: 'Import a year of readings',
  detail: 'It is done when, point 2',
  parts: [
    { as: 'before', text: 'A file with a wrong date is refused.' },
    { as: 'after', text: 'A date that could be read in two ways is asked about once, and the answer counts for the whole file.' },
    { as: 'text', text: 'Because two of three files would be refused today.' },
  ],
  actions: [
    { id: 'send', label: 'Send the change', main: true },
    { id: 'more', label: 'Change it further' },
  ],
};

/** 500 items, for scrolling. */
export const long: Item[] = Array.from({ length: 250 }, (_, i): Item[] => [
  { kind: 'mine', id: `lm${i}`, text: i % 7 === 3 ? asked : `Question ${i + 1}: is it ready?`, state: 'sent' },
  { kind: 'answer', id: `la${i}`, text: i % 9 === 4 ? ANSWER : BEFORE, done: true },
]).flat();

/** What somebody pastes: `kb` kilobytes of a made-up log. */
const log = (kb: number, nth: number) => {
  const lines = [`Run ${nth} stopped again. This is all it wrote, what do you make of it?`, ''];
  for (let row = 1, size = 0; size < kb * 1000; row++) {
    const line = row % 41 === 0
      ? `ERROR reader: row ${row} of data/autumn.csv has the date 13/09, which is no month; the row is left out and the run goes on`
      : `${String(9 + (row % 9)).padStart(2, '0')}:${String(row % 60).padStart(2, '0')} read row ${row} of data/autumn.csv`;
    lines.push(line);
    size += line.length + 1;
  }
  return lines.join('\n');
};

const ROWS = Array.from({ length: 13 }, (_, row) => `${row + 1}. row ${row * 7 + 41} has no month`).join('\n');

/** Prompts of every length: ten of 200 kB, one just short enough to stand whole, and one that is cut. */
export const pasted: Item[] = [
  ...Array.from({ length: 10 }, (_, nth): Item[] => [
    { kind: 'mine', id: `pm${nth}`, text: log(200, nth + 1), state: 'sent' },
    { kind: 'answer', id: `pa${nth}`, text: BEFORE, done: true },
  ]).flat(),
  { kind: 'mine', id: 'pshort', text: ROWS, state: 'sent' },
  { kind: 'answer', id: 'pa10', text: BEFORE, done: true },
  { kind: 'mine', id: 'plong', text: `${ROWS}\n\nThese are the rows of the last run. Can you say which of them the older reader took, and whether it read day and month the right way round? If it did not, they have to be read again, and I would like to know how many there are before we begin.`, state: 'sent' },
  { kind: 'answer', id: 'pa11', text: 'The older reader took **the first six**.', done: true },
];

/** What is sent in the scene `pasted`. */
export const paste = log(4, 11);
