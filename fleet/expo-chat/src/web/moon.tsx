import { memo, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { fly } from './motion';
import type { MoonStage, Presence, ThemeColors, Tone } from '../types';

/* The moon of README.md, "The figure". The numbers are the same on all three. */

const FALLOFF = 0.2;
const SOFT_FROM = 28;
const RELIEF_FROM = 56;
const TURN = 2 * Math.PI;
const MONTH_MS = 3000;
const GLOW = { idle: 0.42, thinking: 0.6, writing: 0.62, asking: 0.5, away: 0 } as const;
const RELIEF = [
  [-0.34, -0.3, 0.52, 0.44],
  [0.28, -0.12, 0.42, 0.5],
  [-0.1, 0.46, 0.5, 0.26],
] as const;

const smooth = (x: number) => x * x * (3 - 2 * x);
const lightIn = (steps: number) =>
  Array.from({ length: steps }, (_, step) => ({
    shift: FALLOFF / 2 - (FALLOFF * step) / (steps - 1),
    opacity: 1 - (1 - smooth((step + 1) / steps)) / (1 - smooth(step / steps) || 1),
  }));
const FEW = lightIn(8);
const MANY = lightIn(20);
/** A large one shows every step, so it has more of them. */
const lightFor = (px: number) => (px >= RELIEF_FROM ? MANY : FEW);


const angleOf = (phase: number) => Math.acos(1 - 2 * Math.min(1, Math.max(0, phase)));

function litPath(phase: number, r: number): string {
  const lit = Math.min(1, Math.max(0, phase));
  const bulge = (Math.abs(1 - 2 * lit) * r).toFixed(2);
  return `M${r} 0A${r} ${r} 0 0 1 ${r} ${2 * r}A${bulge} ${r} 0 0 ${lit < 0.5 ? 0 : 1} ${r} 0Z`;
}

const pathAt = (phase: number, shift: number, r: number) =>
  litPath(phase + (shift * Math.min(1, (Math.min(phase, 1 - phase) * 4) / FALLOFF)) / 2, r);

type Colors = ThemeColors;

const mix = (a: string, b: string, share: number) =>
  `color-mix(in srgb, ${b} ${(share * 100).toFixed(1)}%, ${a})`;

/** The colours of the stage it is at, or between two of them. */
function stageOf({ moon: { stages } }: Colors, progress: number): MoonStage {
  const after = stages.findIndex(({ at }) => at >= progress);
  const to = stages[after] ?? stages[stages.length - 1];
  const from = stages[after - 1];
  if (!to) throw new Error('a moon has at least one stage');
  if (!from) return to;
  const share = (progress - from.at) / (to.at - from.at);
  return {
    at: progress,
    shine: mix(from.shine, to.shine, share),
    limb: mix(from.limb, to.limb, share),
    halo: mix(from.halo, to.halo, share),
  };
}

/** What is broken has a broken ring: two gaps of 50°, at the upper right and the lower left. */
const cracks = (r: number) => {
  const degree = (2 * Math.PI * r) / 360;
  return { strokeDasharray: `${130 * degree} ${50 * degree}`, strokeDashoffset: -160 * degree };
};

const rimOf = (color: Colors, tone: Tone) =>
  tone === 'plain' ? undefined : tone === 'broken' ? color.broken : color.waiting;

/** Stands still: in a chip, in a row. */
export const Moon = memo(function Moon({
  px,
  phase,
  color,
  tone = 'plain',
  far = phase,
  paths,
}: {
  px: number;
  phase: number;
  /** What its colour is taken from, where that is not the phase. */
  far?: number;
  color: Colors;
  tone?: Tone;
  paths?: (at: number, path: SVGPathElement | null) => void;
}) {
  const id = useId().replace(/[^a-zA-Z0-9]/g, '');
  const { night, light, relief } = color.moon;
  const { limb, shine } = stageOf(color, far);
  const rim = rimOf(color, tone);
  const r = px / 2;
  const soft = px >= SOFT_FROM || paths !== undefined;
  const disc = { gradientUnits: 'userSpaceOnUse' as const, cx: r, cy: r, r };
  return (
    <svg width={px} height={px} viewBox={`0 0 ${px} ${px}`} aria-hidden style={{ display: 'block' }}>
      <defs>
        <radialGradient id={`n${id}`} {...disc} cx={r * 0.7} cy={r * 0.85} r={r * 1.35}>
          <stop offset="0" stopColor={shine} />
          <stop offset="1" stopColor={night} />
        </radialGradient>
        <radialGradient id={`f${id}`} {...disc}>
          <stop offset="0.35" stopColor={light} />
          <stop offset="0.8" stopColor={`color-mix(in srgb, ${limb} 35%, ${light})`} />
          <stop
            offset={rim ? 0.88 : 1}
            stopColor={rim ? `color-mix(in srgb, ${limb} 55%, ${light})` : limb}
          />
          {rim ? <stop offset="1" stopColor={rim} /> : null}
        </radialGradient>
        <radialGradient id={`r${id}`}>
          <stop offset="0" stopColor={relief} stopOpacity="0.09" />
          <stop offset="0.55" stopColor={relief} stopOpacity="0.055" />
          <stop offset="1" stopColor={relief} stopOpacity="0" />
        </radialGradient>
      </defs>
      <circle cx={r} cy={r} r={r} fill={soft ? `url(#n${id})` : shine} />
      <g data-lit="">
        {soft ? (
          lightFor(px).map(({ shift, opacity }, at) => (
            <path
              key={shift}
              ref={paths && ((path) => paths(at, path))}
              d={pathAt(phase, shift, r)}
              fill={`url(#f${id})`}
              fillOpacity={phase < 0.004 ? 0 : opacity}
            />
          ))
        ) : phase > 0 ? (
          <path d={litPath(phase, r)} fill={light} />
        ) : null}
      </g>
      {px >= RELIEF_FROM
        ? RELIEF.map(([x, y, rx, ry]) => (
            <ellipse
              key={x}
              cx={r + x * r}
              cy={r + y * r}
              rx={rx * r}
              ry={ry * r}
              fill={`url(#r${id})`}
            />
          ))
        : null}
      {rim && (!soft || tone === 'broken') ? (
        <circle cx={r} cy={r} r={r - 0.75} fill="none" stroke={rim} strokeWidth={1.5} {...(tone === 'broken' ? cracks(r - 0.75) : {})} />
      ) : null}
    </svg>
  );
});

/** The figure of the one who answers. It moves on its own; `beat` counts what arrives. */
export function LivingMoon({
  px,
  presence,
  color,
  beat,
  step,
  from,
}: {
  px: number;
  presence: Presence;
  color: Colors;
  beat: { current: number };
  /** Another one at each new step: a thin light runs around it once. */
  step?: string;
  /** Where the large one of the empty chat stood: it comes from there. */
  from?: DOMRect;
}) {
  const { state, progress, figure } = presence;
  const root = useRef<HTMLDivElement>(null);
  const halo = useRef<HTMLDivElement>(null);
  const wave = useRef<HTMLDivElement>(null);
  const paths = useRef<(SVGPathElement | null)[]>([]);
  const body = useRef({ angle: angleOf(progress), speed: 0, glow: GLOW[state] as number });
  const before = useRef(state);
  const orb = figure === 'orb';
  const [came] = useState(from);

  useLayoutEffect(() => {
    if (came && root.current) fly(root.current, came, 480, true);
  }, [came]);

  useEffect(() => {
    const was = before.current;
    before.current = state;
    const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;
    const r = px / 2;
    const home = angleOf(state === 'away' ? 0 : orb ? 1 : progress);
    const at = body.current;
    let shown = -1;
    let seen = beat.current;
    let flash = 0;

    const draw = () => {
      const turned = ((at.angle % TURN) + TURN) % TURN;
      const phase = (1 - Math.cos(turned)) / 2;
      if (Math.abs(phase - shown) > 0.0004) {
        shown = phase;
        lightFor(px).forEach(({ shift, opacity }, step) => {
          const path = paths.current[step];
          path?.setAttribute('d', pathAt(phase, shift, r));
          path?.setAttribute('fill-opacity', String(phase < 0.004 ? 0 : opacity));
        });
      }
      const lit = root.current?.querySelector<SVGGElement>('[data-lit]');
      lit?.setAttribute('transform', turned > Math.PI ? `translate(${px} 0) scale(-1 1)` : '');
      if (halo.current) {
        halo.current.style.opacity = at.glow.toFixed(3);
        halo.current.style.transform = `scale(${(0.92 + 0.12 * at.glow).toFixed(4)})`;
      }
    };

    if (calm) {
      at.angle = state === 'thinking' ? angleOf(0.5) : state === 'writing' ? angleOf(0.8) : home;
      at.glow = GLOW[state];
      return draw();
    }
    if (state === 'idle' && (was === 'writing' || was === 'thinking')) {
      flash = 1;
      wave.current?.animate(
        [
          { opacity: 0.5, transform: 'scale(1)' },
          { opacity: 0, transform: 'scale(1.7)' },
        ],
        { duration: 900, easing: 'cubic-bezier(0.22, 1, 0.36, 1)' },
      );
    }
    // It only ever goes on, never back.
    const rest = (to: number) => to + TURN * Math.ceil((at.angle - to - 0.2) / TURN);
    const goal = state === 'writing' ? rest(angleOf(0.72)) : rest(home);
    const began = performance.now();
    let last = began;
    let frame = 0;
    const tick = (now: number) => {
      const dt = Math.min(0.05, (now - last) / 1000);
      last = now;
      if (state === 'thinking') {
        const full = TURN / (MONTH_MS / 1000);
        at.speed += (full - at.speed) * Math.min(1, dt * 5);
        at.angle += at.speed * dt;
      } else {
        const t = (now - began) / 1000;
        const drift = state === 'idle' ? 0.04 + 0.09 * Math.sin((t / 5.2) * Math.PI) : 0;
        const force = (goal + drift - at.angle) * 22 - at.speed * 9.4;
        at.speed += force * dt;
        at.angle += at.speed * dt;
      }
      if (beat.current !== seen) {
        seen = beat.current;
        if (state === 'writing') flash = Math.min(1, flash + 0.5);
      }
      flash *= Math.exp(-dt * 3.2);
      const glow = GLOW[state] + (1 - GLOW[state]) * (state === 'away' ? 0 : flash);
      at.glow += (glow - at.glow) * Math.min(1, dt * 9);
      draw();
      frame = requestAnimationFrame(tick);
    };
    frame = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(frame);
  }, [beat, orb, progress, px, state]);

  const tone = state === 'asking' ? 'waiting' : 'plain';
  const glow = rimOf(color, tone) ?? stageOf(color, orb ? 1 : progress).halo;
  const veil = (alpha: number) => `color-mix(in srgb, ${glow} ${alpha}%, transparent)`;
  return (
    <div ref={root} aria-hidden style={{ position: 'relative', width: px, height: px, flex: 'none' }}>
      <div
        ref={halo}
        style={{
          position: 'absolute',
          inset: -px / 2,
          borderRadius: '50%',
          background: `radial-gradient(closest-side, ${veil(26)} 50%, ${veil(10)} 60%, ${veil(2.5)} 80%, ${veil(0)} 100%)`,
        }}
      />
      <div
        ref={wave}
        style={{
          position: 'absolute',
          inset: 0,
          borderRadius: '50%',
          opacity: 0,
          boxShadow: `0 0 0 1px ${glow}`,
        }}
      />
      {step ? <div key={step} className="kc-orbit" /> : null}
      <div style={{ position: 'relative' }}>
        <Moon
          px={px}
          phase={orb ? 1 : progress}
          color={color}
          tone={tone}
          paths={(step, path) => {
            paths.current[step] = path;
          }}
        />
      </div>
    </div>
  );
}
