/* Made-up sessions. No person, company, host or project in here is real. */

const REPORT = `The import stops because **two files use another date format**. The rest is ready.

| File | Rows | State |
|:--|--:|:--|
| spring.csv | 1,204 | read |
| autumn.csv | 1,377 | stops at row 41 |

I would read both formats, and ask only where a date could be either.`;

/**
 * An answer after a long thought, as a real chat gave it: many tools, four seconds of
 * nothing, then nearly all of the text as one piece, and the whole message right after it.
 */
export const BURST = `I have read all eight files. The import does not stop because of its size: **two of the files write their dates another way**, and the reader takes the first number for the month.

## What I found

| File | Rows | State |
|:--|--:|:--|
| spring.csv | 1,204 | read |
| summer.csv | 988 | read |
| autumn.csv | 1,377 | stops at row 41 |
| winter.csv | 1,112 | stops at row 13 |

In \`autumn.csv\` the day comes first. Up to row 40 every day is twelve or less, so nothing looks wrong, and forty rows are read with day and month changed over. That is worse than the stop itself, because nobody is told.

\`\`\`ts
const date = parse(row.date, 'dd/MM/yyyy');
if (!date.valid) throw new RowError(row.line);
\`\`\`

There are three ways on:

1. Read both formats, and ask only where a date could be either
2. Refuse the whole file and say which rows are wrong
3. Let whoever sends the file say its format once, and keep that

I would take the first and add the third later. The reader looks at the whole column before it reads a single row: one day above twelve settles the format for all of them. Only a file without such a day needs a question, and of the eight files here that is not one.

The forty rows that were read wrongly have to be read again. They can be found by their run, so nothing else is touched, and the page that shows them needs no change.

## What it takes

- The reader learns the second format, with a test for each file
- The last run is taken back and started again
- The list of runs says which format was used

Shall I now begin with the reader? The rows that are wrong today stay marked until the next run is through.`;

export const turns = [
  {
    match: /burst/i,
    tools: ['spring', 'summer', 'autumn', 'winter', 'plan', 'runs', 'reader', 'rows'].map((name) => ({ tool: 'Read', input: { file_path: `data/${name}.csv` }, ms: 420 })),
    silence: 4000,
    text: BURST,
    burst: 1521,
  },
  {
    match: /which|format|choose/i,
    tools: [{ tool: 'Read', input: { file_path: 'data/autumn.csv' } }],
    question: [
      {
        header: 'Dates',
        text: 'Which format should win when a date could be both?',
        multi: false,
        options: [
          { label: 'Day first', about: 'As in autumn.csv' },
          { label: 'Month first', about: 'As in the older files' },
        ],
      },
    ],
    then: (answers) => ({ text: `Good, then it is **${[...(answers[0]?.choices ?? []), answers[0]?.text].filter(Boolean).join(', ')}**. I change the reader and run the import again.` }),
  },
  { match: /cut/i, text: REPORT, cut: true },
  {
    tools: [
      { tool: 'Read', input: { file_path: 'docs/import.md' } },
      { tool: 'Bash', input: { command: 'pnpm import --dry-run', description: 'Run the import again' }, ms: 2400 },
      { tool: 'Grep', input: { pattern: '13/09', path: 'data' } },
    ],
    text: REPORT,
  },
  { text: 'It waits for one thing only: somebody has to say which date format is right.\n\n- The reader is done and tested\n- Nothing else depends on it' },
];

const talk = [
  { role: 'user', text: 'Where are we with the import?' },
  { role: 'tool', tool: 'Read', text: '{"file_path":"docs/import.md"}' },
  { role: 'assistant', text: 'Two of three files are read. The third stops at row 41.' },
];

export const sessions = [
  { id: 'agent-helper-01', kind: 'agent', profile: 'helper', subject: 'plan:import', title: 'The import', messages: talk.filter(({ role }) => role !== 'tool'), can: ['send', 'end'] },
  { id: 'lead-weather', kind: 'lead', project: 'weather', title: 'weather', status: 'idle', messages: talk },
  { id: 'lead-garden', kind: 'lead', project: 'garden', title: 'garden', messages: [{ role: 'assistant', text: 'The beds are planned. I wait for the order of the seeds.' }] },
  { id: 'chat-old-server', kind: 'chat', title: 'A server without a stream', old: true, messages: talk },
  { id: 'chat-ended', kind: 'chat', title: 'Ended yesterday', status: 'ended', messages: talk },
  { id: 'chat-limit', kind: 'agent', profile: 'helper', subject: 'plan:limit', title: 'No answers left today', refuse: { status: 429, error: 'No more answers today. The next is possible in 3 hours.' }, messages: [] },
];
