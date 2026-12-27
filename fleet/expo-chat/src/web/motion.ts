import { useLayoutEffect, useRef, type RefObject } from 'react';

/** A spring (damping 0.82) that has settled when its time is over. */
export const SPRING =
  'linear(0,0.063,0.203,0.366,0.524,0.66,0.77,0.854,0.914,0.955,0.982,0.998,1.007,1.01,1.011,1.01,1.009,1.007,1.005,1.004,1.002,1.002,1.001,1,1)';

export const calm = () => matchMedia('(prefers-reduced-motion: reduce)').matches;

/** From where it was to where it is. Only the transform moves. */
export function fly(element: Element, from: DOMRect, duration: number, scale = false) {
  if (calm()) return;
  const to = element.getBoundingClientRect();
  if (!to.width || !to.height) return;
  const size = scale ? from.width / to.width : 1;
  const x = from.left - to.left + (scale ? (from.width - to.width) / 2 : 0);
  const y = from.top - to.top + (scale ? (from.height - to.height) / 2 : 0);
  element.animate(
    [{ transform: `translate(${x}px, ${y}px) scale(${size})` }, { transform: 'none' }],
    { duration, easing: SPRING, fill: 'backwards' },
  );
}

/** The most it may hang back: about a line. */
const FAR = 28;

/**
 * What stands at the end of a list that grows glides after it, instead of hopping from
 * line to line. What is left of the way halves about every 50 ms.
 */
export function useGlide(list: RefObject<HTMLElement | null>, end: RefObject<HTMLElement | null>) {
  const skip = useRef(false);
  useLayoutEffect(() => {
    const inner = list.current;
    if (!inner) return;
    let at: number | undefined;
    let rest = 0;
    let frame = 0;
    let last = 0;
    const step = (now: number) => {
      rest *= Math.exp((-14 * Math.min(50, now - last)) / 1000);
      last = now;
      if (Math.abs(rest) < 0.4) rest = 0;
      if (end.current) end.current.style.transform = rest ? `translateY(${rest.toFixed(1)}px)` : '';
      frame = rest ? requestAnimationFrame(step) : 0;
    };
    const sizes = new ResizeObserver(() => {
      const now = end.current?.offsetTop;
      const way = at === undefined || now === undefined ? 0 : at - now;
      at = now;
      // A whole page came, or it moves with a message that is sent.
      if (!way || !end.current || Math.abs(way) > 600 || skip.current || calm()) {
        skip.current = false;
        return;
      }
      // Never so far behind that it lies on the new lines.
      rest = Math.max(-FAR, Math.min(FAR, rest + way));
      end.current.style.transform = `translateY(${rest.toFixed(1)}px)`;
      if (!frame) {
        last = performance.now();
        frame = requestAnimationFrame(step);
      }
    });
    sizes.observe(inner);
    return () => {
      sizes.disconnect();
      cancelAnimationFrame(frame);
    };
  }, [end, list]);
  return skip;
}
