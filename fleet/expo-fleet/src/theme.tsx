import { createContext, use, type ReactNode } from 'react';

/** What the parts look like. The app gives it; the parts know no colour and no font. */
export type FleetTheme = {
  text: string;
  secondary: string;
  /** The page itself: a heading that stays in view covers what scrolls under it. */
  canvas: string;
  surface: string;
  /** The filter that is on, and the letters on it. */
  chosen: string;
  onChosen: string;
  pressed: string;
  waits: string;
  broken: string;
  /** At work right now. */
  live: string;
  radius: number;
  gutter: number;
  /** Families, not weights: Android shows a bundled family in one weight only. */
  regular?: string;
  medium?: string;
};

const FleetThemeContext = createContext<FleetTheme | undefined>(undefined);

export function FleetThemeProvider({ theme, children }: { theme: FleetTheme; children: ReactNode }) {
  return <FleetThemeContext value={theme}>{children}</FleetThemeContext>;
}

export function useFleetTheme(): FleetTheme {
  const theme = use(FleetThemeContext);
  if (!theme) throw new Error('A part of the fleet needs a <FleetThemeProvider> above it.');
  return theme;
}
