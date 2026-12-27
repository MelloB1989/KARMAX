/* Made-up sessions. No person, company, host or project in here is real. */

const REPORT = `The import stops because **two files use another date format**. The rest is ready.

| File | Rows | State |
|:--|--:|:--|
| spring.csv | 1,204 | read |
| autumn.csv | 1,377 | stops at row 41 |

I would read both formats, and ask only where a date could be either.`;

export const turns = [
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
