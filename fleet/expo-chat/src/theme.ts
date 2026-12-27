import type { Theme, ThemeColors, ThemeInput, Words } from './types';

const dark: ThemeColors = {
  background: '#0B0E15',
  surface: '#12161F',
  raised: '#191E29',
  glass: '#191E29B8',
  text: '#F3F5F9',
  muted: '#9CA5B6',
  line: '#232936',
  accent: '#CAD8F3',
  onAccent: '#0B0E15',
  mine: '#1F305B',
  onMine: '#EFF4FD',
  waiting: '#EDA935',
  broken: '#F2796A',
  done: '#6CCB95',
  added: '#1B2B4E',
  onAdded: '#E0E9FA',
  moon: {
    night: '#151A26',
    shine: '#2C3650',
    light: '#F7F9FE',
    limb: '#BFCAE2',
    relief: '#56648A',
    halo: '#A9BEEF',
  },
};

const light: ThemeColors = {
  background: '#F3F5F9',
  surface: '#E8ECF3',
  raised: '#FFFFFF',
  glass: '#FFFFFFC2',
  text: '#12161F',
  muted: '#545C6E',
  line: '#DADFE9',
  accent: '#1F305B',
  onAccent: '#FFFFFF',
  mine: '#1F305B',
  onMine: '#EFF4FD',
  waiting: '#8A5A00',
  broken: '#B3331F',
  done: '#1C7345',
  added: '#DCE7FB',
  onAdded: '#1A294E',
  moon: {
    night: '#22305A',
    shine: '#3F528A',
    light: '#FFFFFF',
    limb: '#B3C1DF',
    relief: '#5A6C9C',
    halo: '#7F98D2',
  },
};

export const defaultTheme: Theme = {
  scheme: 'system',
  light,
  dark,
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
};
