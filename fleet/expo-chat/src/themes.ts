/*
 * The colour sets. Data and nothing else: an app may read it in plain Node, too
 * (`@karmax/expo-chat/build/themes`). In each of them text reaches 4.5 : 1 on every
 * ground, and what waits or is broken stays apart from the accent; a sign goes with
 * the colour of what is broken all the same.
 */
import type { ThemeColors } from './types';

export type ThemeSet = {
  /** As a person reads it in a list. */
  name: string;
  /** Three colours that show what it is like: the bubble, the accent, the glow. */
  swatches: readonly [string, string, string];
  /** Goes into the `theme` property as it is. */
  theme: { light: ThemeColors; dark: ThemeColors };
};

/** A berry night, and dark pink. */
const rose: ThemeSet = {
  name: 'Rose',
  swatches: ['#9C1256', '#F0569B', '#FF9CC4'],
  theme: {
    light: {
      background: '#FBF3F8',
      surface: '#F5E4EE',
      raised: '#FFFFFF',
      glass: '#FFFFFFC2',
      text: '#2A0F20',
      muted: '#7A5069',
      line: '#EBCFDF',
      accent: '#B0165F',
      onAccent: '#FFFFFF',
      live: '#8D4A86',
      mine: ['#9C1256', '#C2185B'],
      onMine: '#FFFFFF',
      waiting: '#855700',
      broken: '#BD3412',
      done: '#0E7548',
      added: '#FBD9E8',
      onAdded: '#2A0F20',
      aurora: ['#B45CD0', '#F0569B', '#A06BFF'],
      moon: {
        night: '#4A1C48',
        light: '#FFFFFF',
        relief: '#A0668E',
        stages: [
          { at: 0.12, shine: '#82438D', limb: '#C2A7F6', halo: '#8A55EE' },
          { at: 0.45, shine: '#8F407C', limb: '#ED9FC3', halo: '#DB3F86' },
          { at: 0.63, shine: '#924881', limb: '#F7BFD6', halo: '#EE74A6' },
          { at: 1, shine: '#924E85', limb: '#FADBE8', halo: '#F096BC' },
        ],
      },
    },
    dark: {
      background: '#140B14',
      surface: '#1E1220',
      raised: '#2A1A2E',
      glass: '#2A1A2EB8',
      text: '#FCF3F8',
      muted: '#C4A6BB',
      line: '#43294A',
      accent: '#F0569B',
      onAccent: '#1A0711',
      live: '#FF9CC4',
      mine: ['#9C1256', '#C2185B'],
      onMine: '#FFFFFF',
      waiting: '#FFC24B',
      broken: '#FF6B4A',
      done: '#4FD69C',
      added: '#3D1730',
      onAdded: '#FFE3EF',
      aurora: ['#8E3FA8', '#F0569B', '#A06BFF'],
      moon: {
        night: '#25122A',
        light: '#FFFAFC',
        relief: '#8A5F80',
        stages: [
          { at: 0.12, shine: '#59316C', limb: '#CEB0FE', halo: '#A06BFF' },
          { at: 0.45, shine: '#662E5C', limb: '#F8A8CC', halo: '#F0569B' },
          { at: 0.63, shine: '#693963', limb: '#FFCFE2', halo: '#FF9CC4' },
          { at: 1, shine: '#693F66', limb: '#FFE8F1', halo: '#FFC4DB' },
        ],
      },
    },
  },
};

/** The sky after sunset: pink, with orange below it. */
const dusk: ThemeSet = {
  name: 'Dusk',
  swatches: ['#A8125C', '#FF6A9A', '#FF9A5C'],
  theme: {
    light: {
      background: '#FDF5F7',
      surface: '#F9E6EA',
      raised: '#FFFFFF',
      glass: '#FFFFFFC2',
      text: '#2B1022',
      muted: '#7B5167',
      line: '#EFD2DA',
      accent: '#B31A5C',
      onAccent: '#FFFFFF',
      live: '#8F4A2C',
      mine: ['#A8125C', '#C74C0C'],
      onMine: '#FFFFFF',
      waiting: '#6E6600',
      broken: '#B83200',
      done: '#0E7548',
      added: '#FFDCE6',
      onAdded: '#2B1022',
      aurora: ['#A06BFF', '#FF6A9A', '#FF9A5C'],
      moon: {
        night: '#4B1F52',
        light: '#FFFFFF',
        relief: '#A06A92',
        stages: [
          { at: 0.12, shine: '#82439A', limb: '#C2A7F6', halo: '#8A55EE' },
          { at: 0.45, shine: '#924289', limb: '#F7A7C3', halo: '#EE4F86' },
          { at: 0.63, shine: '#924A7E', limb: '#F8C5A5', halo: '#F0803C' },
          { at: 1, shine: '#924E88', limb: '#FADDD4', halo: '#F09A80' },
        ],
      },
    },
    dark: {
      background: '#130B18',
      surface: '#1D1226',
      raised: '#291A36',
      glass: '#291A36B8',
      text: '#FDF4F8',
      muted: '#C3A8C6',
      line: '#42294F',
      accent: '#FF6A9A',
      onAccent: '#1C0710',
      live: '#FFB27A',
      mine: ['#A8125C', '#C74C0C'],
      onMine: '#FFFFFF',
      waiting: '#FFD84D',
      broken: '#FF5630',
      done: '#55D39A',
      added: '#3A1838',
      onAdded: '#FFE6F0',
      aurora: ['#A06BFF', '#FF6A9A', '#FF9A5C'],
      moon: {
        night: '#23142F',
        light: '#FFFAF7',
        relief: '#8A6488',
        stages: [
          { at: 0.12, shine: '#583476', limb: '#CEB0FB', halo: '#A06BFF' },
          { at: 0.45, shine: '#673466', limb: '#FFB2C9', halo: '#FF6A9A' },
          { at: 0.63, shine: '#673C5C', limb: '#FFCEB0', halo: '#FF9A5C' },
          { at: 1, shine: '#674269', limb: '#FFE7DE', halo: '#FFC3AE' },
        ],
      },
    },
  },
};

/** Embers: brown-black and orange. */
const ember: ThemeSet = {
  name: 'Ember',
  swatches: ['#A83808', '#FF8A3D', '#FFB35C'],
  theme: {
    light: {
      background: '#FFF7F0',
      surface: '#FBE8D8',
      raised: '#FFFFFF',
      glass: '#FFFFFFC2',
      text: '#2A1608',
      muted: '#7A5A43',
      line: '#F0D3BC',
      accent: '#B5430A',
      onAccent: '#FFFFFF',
      live: '#7D563A',
      mine: ['#A83808', '#C74C0C'],
      onMine: '#FFFFFF',
      waiting: '#676500',
      broken: '#B0124F',
      done: '#0E7548',
      added: '#FFE6D4',
      onAdded: '#2A1608',
      aurora: ['#F07A45', '#FF9A55', '#FFC56B'],
      moon: {
        night: '#55280F',
        light: '#FFFFFF',
        relief: '#A87C58',
        stages: [
          { at: 0.12, shine: '#994E25', limb: '#ECA385', halo: '#DB4E14' },
          { at: 0.45, shine: '#9C5528', limb: '#F8BD94', halo: '#F07A28' },
          { at: 0.63, shine: '#9B5B29', limb: '#F4D3A0', halo: '#E8A030' },
          { at: 1, shine: '#9B5F30', limb: '#F7E7C6', halo: '#E8B858' },
        ],
      },
    },
    dark: {
      background: '#120C08',
      surface: '#1D140E',
      raised: '#2A1D14',
      glass: '#2A1D14B8',
      text: '#FFF6EE',
      muted: '#C9AE98',
      line: '#47321F',
      accent: '#FF8A3D',
      onAccent: '#1C0C02',
      live: '#FFC9A3',
      mine: ['#A83808', '#C74C0C'],
      onMine: '#FFFFFF',
      waiting: '#F3E94A',
      broken: '#FF5A78',
      done: '#5AD08F',
      added: '#3E220F',
      onAdded: '#FFE9D8',
      aurora: ['#E0561B', '#FF8A3D', '#FFC56B'],
      moon: {
        night: '#26170E',
        light: '#FFFBF3',
        relief: '#8F6C4E',
        stages: [
          { at: 0.12, shine: '#6B391F', limb: '#EFA583', halo: '#E0561B' },
          { at: 0.45, shine: '#704225', limb: '#FFC398', halo: '#FF8A3D' },
          { at: 0.63, shine: '#70482A', limb: '#FFDAAE', halo: '#FFB35C' },
          { at: 1, shine: '#704E34', limb: '#FFEFD7', halo: '#FFD9A0' },
        ],
      },
    },
  },
};

/** Indigo, with a cold light. */
const aurora: ThemeSet = {
  name: 'Aurora',
  swatches: ['#2148E0', '#7C9BFF', '#45D9E0'],
  theme: {
    light: {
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
      aurora: ['#9A86FF', '#5C8BFF', '#45D9E0'],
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
    },
    dark: {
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
      aurora: ['#9A86FF', '#5C8BFF', '#45D9E0'],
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
    },
  },
};

export const themes = { rose, dusk, ember, aurora };
export type ThemeName = keyof typeof themes;
