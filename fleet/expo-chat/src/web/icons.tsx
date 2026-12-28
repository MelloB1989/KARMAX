const stroke = {
  fill: 'none',
  stroke: 'currentColor',
  strokeLinecap: 'round',
  strokeLinejoin: 'round',
  'aria-hidden': true,
} as const;

/** Something is broken: a sign, for whoever does not see the colour. */
export const Alert = () => (
  <svg width="14" height="14" viewBox="0 0 14 14" strokeWidth="1.75" {...stroke} style={{ color: 'var(--broken)', flex: 'none' }}>
    <circle cx="7" cy="7" r="6" strokeWidth="1.5" />
    <path d="M7 4v3.4M7 9.9v.1" />
  </svg>
);
export const Up = () => (
  <svg width="18" height="18" viewBox="0 0 18 18" strokeWidth="2" {...stroke}>
    <path d="M9 15V3.5M4 8.2 9 3.2l5 5" />
  </svg>
);
export const Down = () => (
  <svg width="16" height="16" viewBox="0 0 16 16" strokeWidth="1.75" {...stroke}>
    <path d="M8 3v10M3.8 8.8 8 13l4.2-4.2" />
  </svg>
);
export const Stop = () => (
  <svg width="14" height="14" viewBox="0 0 14 14" aria-hidden>
    <rect x="1" y="1" width="12" height="12" rx="3" fill="currentColor" />
  </svg>
);
export const Check = ({ size = 12, drawn = false }: { size?: number; drawn?: boolean }) => (
  <svg className={drawn ? 'kc-draws' : undefined} width={size} height={size} viewBox="0 0 12 12" strokeWidth="2" {...stroke}>
    <path d="m2.4 6.4 2.5 2.5 4.8-5.4" />
  </svg>
);
export const Cross = () => (
  <svg width="12" height="12" viewBox="0 0 12 12" strokeWidth="1.75" {...stroke}>
    <path d="m3 3 6 6M9 3 3 9" />
  </svg>
);
export const More = () => (
  <svg width="12" height="12" viewBox="0 0 12 12" strokeWidth="1.75" {...stroke}>
    <path d="m4.5 2.5 3.5 3.5-3.5 3.5" />
  </svg>
);
export const Plus = () => (
  <svg width="20" height="20" viewBox="0 0 20 20" strokeWidth="1.75" {...stroke}>
    <path d="M10 4v12M4 10h12" />
  </svg>
);
/** A file that is no picture. */
export const Sheet = () => (
  <svg width="22" height="22" viewBox="0 0 22 22" strokeWidth="1.6" {...stroke}>
    <path d="M12.5 2.5H6A1.5 1.5 0 0 0 4.5 4v14A1.5 1.5 0 0 0 6 19.5h10a1.5 1.5 0 0 0 1.5-1.5V7.5zM12.5 2.5v5h5" />
  </svg>
);
export const Again = () => (
  <svg width="20" height="20" viewBox="0 0 20 20" strokeWidth="1.9" {...stroke}>
    <path d="M16 10a6 6 0 1 1-1.9-4.4M16 3v3.5h-3.5" />
  </svg>
);
