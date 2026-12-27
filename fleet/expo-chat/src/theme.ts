import type { Theme, ThemeColors, ThemeInput, Words } from './types';

const AURORA = ['#9A86FF', '#5C8BFF', '#45D9E0'] as const;

const dark: ThemeColors = {
  background: '#070A16',
  surface: '#0F1429',
  raised: '#171E3C',
  glass: '#171E3CB8',
  text: '#F4F6FF',
  muted: '#A3ADCE',
  line: '#252E55',
  accent: '#7C9BFF',
  onAccent: '#060A18',
  live: '#4FE3D2',
  mine: ['#2148E0', '#1F6BEA'],
  onMine: '#FFFFFF',
  waiting: '#FFB938',
  broken: '#FF7568',
  done: '#3FDB94',
  added: '#14264F',
  onAdded: '#DCE6FF',
  aurora: AURORA,
  moon: {
    night: '#11172F',
    light: '#F9FAFF',
    relief: '#56629A',
    stages: [
      { at: 0.12, shine: '#3D4480', limb: '#C8BEFF', halo: '#9A86FF' },
      { at: 0.45, shine: '#334480', limb: '#AAC2FF', halo: '#5C8BFF' },
      { at: 0.63, shine: '#2F517B', limb: '#A6EBF1', halo: '#45D9E0' },
      { at: 1, shine: '#3B557D', limb: '#D5F7F9', halo: '#8FF0EE' },
    ],
  },
};

const light: ThemeColors = {
  background: '#F4F6FF',
  surface: '#E6EBFF',
  raised: '#FFFFFF',
  glass: '#FFFFFFC2',
  text: '#0D1330',
  muted: '#505A80',
  line: '#D5DCF7',
  accent: '#2B4BEE',
  onAccent: '#FFFFFF',
  live: '#00716B',
  mine: ['#2148E0', '#1F6BEA'],
  onMine: '#FFFFFF',
  waiting: '#8F5600',
  broken: '#C0301F',
  done: '#0C7A47',
  added: '#DDE6FF',
  onAdded: '#0D1330',
  aurora: AURORA,
  moon: {
    night: '#1B2660',
    light: '#FFFFFF',
    relief: '#5A6AAC',
    stages: [
      { at: 0.12, shine: '#4550A9', limb: '#BBAFF7', halo: '#7C66F0' },
      { at: 0.45, shine: '#3B52AA', limb: '#9FB9FA', halo: '#3F73F5' },
      { at: 0.63, shine: '#365DA2', limb: '#98DEE4', halo: '#1FB8C4' },
      { at: 1, shine: '#3B5FA4', limb: '#BEEBEE', halo: '#3FC3CC' },
    ],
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
  nextAnswer: 'From the next answer',
};
