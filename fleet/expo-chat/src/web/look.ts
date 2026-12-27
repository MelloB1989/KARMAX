import { createContext, useContext } from 'react';
import type { Theme, ThemeColors, Words } from '../types';

export type Look = {
  color: ThemeColors;
  theme: Theme;
  words: Words;
  onLink: (url: string) => void;
};

export const LookContext = createContext<Look | null>(null);

export function useLook(): Look {
  const look = useContext(LookContext);
  if (!look) throw new Error('outside of AgentChat');
  return look;
}

export function timeText(seconds: number, words: Words): string {
  const s = Math.max(0, Math.round(seconds));
  if (s < 60) return words.seconds.replace('{n}', String(s));
  if (s < 3600) return words.minutes.replace('{n}', String(Math.round(s / 60)));
  return words.hours.replace('{n}', String(Math.round(s / 3600)));
}
