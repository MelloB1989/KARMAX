import { useEffect, useMemo, useState } from 'react';
import type { NativeAnswer } from '../types';
import { BlockView } from './blocks';
import type { Live } from './live';
import { calm } from './motion';
import { cut, Pace, sizeOf } from './pace';

/** An answer: whole, or let out word by word as it arrives. */
export function AnswerView({ item, live, fresh }: { item: NativeAnswer; live: Live; fresh: boolean }) {
  // Once it has streamed here it stays drawn as it was: nothing is laid out again.
  // One that came whole while somebody looks is written too, not put there.
  const [streamed] = useState(!item.done || fresh);
  if (!streamed)
    return (
      <div className="kc-page">
        {item.blocks.map((block, at) => <BlockView key={at} block={block} fresh={false} />)}
      </div>
    );
  return <Streamed item={item} live={live} fresh={fresh} />;
}

function Streamed({ item, live, fresh }: { item: NativeAnswer; live: Live; fresh: boolean }) {
  const { id } = item;
  useMemo(() => live.begin(id, item.blocks), [id, item.blocks, live]);
  // What was there before anybody looked is not written again. Text can be faster than its
  // item: what a new answer brings with it was not seen by anybody either.
  const [shown, setShown] = useState(() => (fresh ? 0 : item.blocks.reduce((sum, b) => sum + sizeOf(b), 0)));

  useEffect(() => {
    let frame = 0;
    let last = 0;
    let exact = shown;
    const pace = new Pace();
    const tick = (now: number) => {
      const all = (live.get(id)?.blocks ?? []).reduce((sum, block) => sum + sizeOf(block), 0);
      const before = Math.floor(exact);
      // Somebody does not want to wait or to see it move, or the text became shorter.
      if (live.hurries(id) || exact > all || calm()) exact = all;
      exact += pace.due(all - exact, Math.min(0.05, (now - last) / 1000));
      last = now;
      if (Math.floor(exact) !== before) live.beat.current += 1;
      setShown(Math.floor(exact));
      frame = exact < all ? requestAnimationFrame(tick) : 0;
      if (!frame) live.writes(id, false);
    };
    const go = () => {
      if (frame) return;
      last = performance.now();
      live.writes(id, true);
      frame = requestAnimationFrame(tick);
    };
    const stop = live.listen(id, go);
    go();
    return () => {
      stop();
      cancelAnimationFrame(frame);
      live.writes(id, false);
    };
    // `shown` is only where it begins.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [id, live]);

  const blocks = live.get(id)?.blocks ?? item.blocks;
  let left = shown;
  return (
    <div className="kc-page" aria-hidden={item.done ? undefined : true}>
      {blocks.map((block, at) => {
        if (left <= 0) return null;
        const part = cut(block, left);
        left -= sizeOf(block);
        return <BlockView key={at} block={part} fresh />;
      })}
    </div>
  );
}
