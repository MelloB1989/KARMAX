import type { CSSProperties } from 'react';
import type { Theme, ThemeColors } from '../types';

const SYSTEM = 'system-ui,-apple-system,"Segoe UI",Roboto,sans-serif';

/** The theme as variables. Sizes are in rem, so that the reader's text size counts. */
export function varsOf(theme: Theme, color: ThemeColors): CSSProperties {
  const { font, size, leading, radius, space } = theme;
  const rem = (points: number) => `${points / 16}rem`;
  // A named font is one weight; only the system's is asked for a weight.
  const face = (name: string, family: string | undefined, weight: number, system = SYSTEM) => ({
    [`--f-${name}`]: family ? `"${family}",${system}` : system,
    [`--w-${name}`]: family ? 400 : weight,
  });
  const { moon: _, aurora, mine, ...flat } = color;
  return {
    ...Object.fromEntries(Object.entries(flat).map(([name, value]) => [`--${name}`, value])),
    '--mine': `linear-gradient(135deg,${mine.join()})`,
    ...Object.fromEntries(aurora.map((value, at) => [`--aurora${at + 1}`, value])),
    ...face('regular', font.regular, 400),
    ...face('medium', font.medium, 500),
    ...face('semibold', font.semibold, 600),
    ...face('display', font.display ?? font.medium, 500),
    ...face('mono', font.mono, 400, 'ui-monospace,Menlo,monospace'),
    '--f-italic': font.italic ? `"${font.italic}",${SYSTEM}` : 'inherit',
    '--display': rem(size.display),
    '--title': rem(size.title),
    '--heading': rem(size.heading),
    '--body': rem(size.body),
    '--fact': rem(size.fact),
    '--mono': rem(size.mono),
    '--lead': leading.body,
    '--tight': leading.tight,
    '--r-bubble': `${radius.bubble}px`,
    '--r-card': `${radius.card}px`,
    '--r-field': `${radius.field}px`,
    '--r-code': `${radius.code}px`,
    '--gutter': `${space.gutter}px`,
    '--item': rem(space.item),
    '--block': rem(space.block),
  } as CSSProperties;
}
