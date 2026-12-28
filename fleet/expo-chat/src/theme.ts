import { themes } from './themes';
import type { Theme, ThemeColors, ThemeInput, Words } from './types';

const { light, dark } = themes.rose.theme;

export const defaultTheme: Theme = {
  scheme: 'system',
  light,
  dark,
  moon: {},
  font: {},
  size: { display: 34, title: 24, heading: 19, body: 16, fact: 13, mono: 14 },
  leading: { tight: 1.15, body: 1.5 },
  radius: { bubble: 22, card: 24, field: 26, code: 16 },
  space: { gutter: 20, item: 24, block: 14 },
};

export function mergeTheme(input: ThemeInput = {}): Theme {
  const colors = (base: ThemeColors, over: ThemeInput['light'] = {}): ThemeColors => ({
    ...base,
    ...over,
    moon: { ...base.moon, ...over.moon },
  });
  return {
    scheme: input.scheme ?? defaultTheme.scheme,
    light: colors(light, input.light),
    dark: colors(dark, input.dark),
    moon: { ...input.moon },
    font: { ...input.font },
    size: { ...defaultTheme.size, ...input.size },
    leading: { ...defaultTheme.leading, ...input.leading },
    radius: { ...defaultTheme.radius, ...input.radius },
    space: { ...defaultTheme.space, ...input.space },
  };
}

export const defaultWords: Words = {
  send: 'Send',
  stop: 'Stop',
  attach: 'Add a file or picture',
  copy: 'Copy',
  copied: 'Copied',
  share: 'Share',
  quote: 'Quote',
  retry: 'Try again',
  newBelow: 'New below',
  sending: 'Sending',
  waiting: 'Waits its turn',
  failed: 'Not sent',
  worked: 'Worked {time}, {n} steps',
  workedOne: 'Worked {time}, 1 step',
  seconds: '{n} s',
  minutes: '{n} min',
  hours: '{n} h',
  ownWords: 'In your own words',
  answer: 'Answer',
  closed: 'No longer open',
  you: 'You',
  them: 'Answer',
  showSteps: 'Show the steps',
  hideSteps: 'Hide the steps',
  showAll: 'Show all',
  showLess: 'Show less',
  shortened: 'Shortened, double tap to show all',
  filesWait: 'Goes out as soon as the files are uploaded',
  filesFailed: 'A file was not uploaded. Try it again or take it away.',
  openFile: 'Open {name}',
  removeFile: 'Remove {name}',
  close: 'Close',
  retryFile: 'Try {name} again',
  uploading: '{n} percent uploaded',
  uploaded: 'Uploaded',
  bytes: '{n} bytes',
  kilobytes: '{n} KB',
  megabytes: '{n} MB',
  nextAnswer: 'From the next answer',
  before: 'Before',
  after: 'After',
};
