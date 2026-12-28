import { memo, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import type { AgentChatProps, Answer, CardItem, MineItem, QuestionItem, WorkItem } from '../types';
import { foldsFrom, headOf } from '../fold';
import { Files } from './files';
import { Alert, Check, Cross, More } from './icons';
import { timeText, useLook } from './look';
import { calm, fly, SPRING } from './motion';
import { Roll } from './roll';

export type Calls = Pick<AgentChatProps, 'onAnswer' | 'onAction' | 'onRetry' | 'onLink'> & {
  /** A message grows or shrinks from now on, or has done so. */
  onFold: (on: boolean) => void;
};

export function Mine({ item, calls }: { item: MineItem; calls: Calls }) {
  const { words } = useLook();
  const [slow, setSlow] = useState(false);
  const { state } = item;
  // Most go at once; a word about it would only flicker.
  useEffect(() => {
    if (state !== 'sending') return setSlow(false);
    const timer = setTimeout(() => setSlow(true), 1200);
    return () => clearTimeout(timer);
  }, [state]);
  const below = state === 'waiting' ? words.waiting : state === 'failed' ? words.failed : slow ? words.sending : '';
  return (
    <div className="kc-mine" data-theirs={item.theirs || undefined}>
      {item.author ? <div className="kc-fact" style={{ padding: '0 .375rem .25rem' }}>{item.author}</div> : null}
      <Bubble id={item.id} text={item.text} files={item.files} onFold={calls.onFold} />
      {below ? (
        <div className="kc-below kc-fact kc-in">
          {state === 'failed' ? <Alert /> : null}
          <span>{below}</span>
          {state === 'failed' && calls.onRetry ? (
            <button type="button" className="kc-medium" onClick={() => calls.onRetry?.({ id: item.id })}>{words.retry}</button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

/**
 * The person's words, cut after some lines when there are many more. Whether they are is
 * measured before the first paint and written to the page at once (`data-cut`), so that
 * what has just been sent is never seen whole first.
 */
const pageOf = (bubble: HTMLElement | null) => bubble?.querySelector<HTMLElement>(':scope>.kc-prompt') ?? undefined;

function Bubble({ id, text, files, onFold }: { id: string; text: string; files?: MineItem['files']; onFold: Calls['onFold'] }) {
  const { words, promptLines: lines } = useLook();
  const [open, setOpen] = useState(false);
  /** All of the text is on the page: while it is open, and until it has shrunk. */
  const [whole, setWhole] = useState(false);
  const bubble = useRef<HTMLDivElement>(null);
  /** How high the page of words was before the tap, until it has moved from there. */
  const from = useRef<number>(undefined);
  const stop = useRef<() => void>(undefined);
  const head = useMemo(() => headOf(text, lines), [text, lines]);
  const may = head !== text || text.length > lines;

  useLayoutEffect(() => {
    const box = bubble.current;
    const page = pageOf(box);
    if (!box || !page) return;
    const look = () => {
      const all = page.firstElementChild as HTMLElement;
      const line = parseFloat(getComputedStyle(all).lineHeight);
      box.toggleAttribute('data-cut', head !== text || Math.round(all.offsetHeight / line) >= foldsFrom(lines));
    };
    look();
    if (!may || head !== text) return;
    const sizes = new ResizeObserver(look);
    sizes.observe(box.parentElement!);
    return () => sizes.disconnect();
  }, [text, head, lines, may]);

  useLayoutEffect(() => {
    const box = bubble.current;
    const page = pageOf(box);
    const scroll = box?.closest<HTMLElement>('.kc-scroll');
    const was = from.current;
    from.current = undefined;
    if (!box || !page || !scroll || was === undefined) return;
    const now = page.offsetHeight;
    const room = scroll.clientHeight;
    const above = scroll.getBoundingClientRect().top + parseFloat(getComputedStyle(page.closest('.kc-list')!).paddingTop) - box.getBoundingClientRect().top;
    // Folded from far down: its upper edge comes into view.
    const back = open ? 0 : Math.max(0, above);
    const start = scroll.scrollTop;
    const goal = Math.max(0, start - back);
    const done = () => {
      stop.current = undefined;
      if (!open) setWhole(false);
      onFold(false);
    };
    if (calm() || back > room) {
      scroll.scrollTop = goal;
      return done();
    }
    // Further than a screen nobody sees it move.
    const end = Math.min(now, was + room * 1.5);
    const move = page.animate([{ height: `${was}px` }, { height: `${end}px` }], { duration: 460, easing: SPRING });
    let frame = 0;
    const follow = () => {
      const part = move.effect?.getComputedTiming().progress ?? 1;
      scroll.scrollTop = start + (goal - start) * part;
      if (part < 1) frame = requestAnimationFrame(follow);
    };
    if (back) follow();
    const over = () => {
      if (back) scroll.scrollTop = goal;
      done();
    };
    move.onfinish = over;
    stop.current = () => {
      cancelAnimationFrame(frame);
      move.onfinish = null;
      move.cancel();
    };
  }, [open, onFold]);
  useEffect(() => () => stop.current?.(), []);

  const turn = () => {
    const height = pageOf(bubble.current)?.offsetHeight;
    stop.current?.();
    from.current = height;
    onFold(true);
    setOpen(!open);
    setWhole(true);
  };
  return (
    <div ref={bubble} className="kc-bubble" data-bubble={id} data-open={open || undefined} style={{ '--lines': lines } as CSSProperties}>
      {files?.length ? <Files item={id} files={files} /> : null}
      {text || !files?.length ? <div className="kc-prompt"><span>{whole ? text : head}</span></div> : null}
      {may ? (
        <button type="button" className="kc-all kc-medium" aria-expanded={open} onClick={turn}>
          {open ? words.showLess : words.showAll}
          <More />
        </button>
      ) : null}
    </div>
  );
}

/** What is being done now, beside the figure: one line that changes. */
export function Now({ item, label, thinks }: { item?: WorkItem; label?: string; thinks: boolean }) {
  const runs = item?.steps.findLast(({ state }) => state === 'running');
  // Between two tools, or after the last one, it says that it thinks and not what is over.
  const between = Boolean(item && !runs && thinks && label);
  const text = runs?.label ?? (between ? label : (item?.steps.at(-1)?.label ?? label));
  return (
    <div className="kc-now">
      <Roll id={item ? `${item.id} ${item.steps.length}${between ? ' thinks' : ''}` : (label ?? '')}>{text}</Roll>
      {item ? <Since key={item.id} since={item.since} /> : null}
    </div>
  );
}

function Since({ since }: { since: number }) {
  const { words } = useLook();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  const seconds = (now - since) / 1000;
  return seconds >= 2 ? <span className="kc-fact kc-since" aria-hidden>{timeText(seconds, words)}</span> : null;
}

export function Worked({ item, fresh }: { item: WorkItem; fresh: boolean }) {
  const { words } = useLook();
  const [open, setOpen] = useState(false);
  const id = useId();
  const n = item.steps.length;
  const line = (n === 1 ? words.workedOne : words.worked)
    .replace('{time}', timeText(Math.max(1, item.seconds ?? 0), words))
    .replace('{n}', String(n));
  return (
    <div className={fresh ? 'kc-folds' : undefined}>
      <button type="button" className="kc-worked kc-fact" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>
        {line}
        <More />
      </button>
      <div id={id} className="kc-fold" data-on={open || undefined}>
        <div>
          <ul className="kc-steps">
            {item.steps.map((step, at) => (
              <li key={step.id ?? at}>
                <span style={{ color: step.state === 'failed' ? 'var(--broken)' : 'var(--muted)', display: 'grid', placeItems: 'center' }}>
                  {step.state === 'failed' ? <Cross /> : <Check />}
                </span>
                <span>{step.label}</span>
                {step.detail ? <code>{step.detail}</code> : null}
              </li>
            ))}
          </ul>
        </div>
      </div>
    </div>
  );
}

const said = (answer: Answer | undefined) =>
  [...(answer?.choices ?? []), answer?.text].filter(Boolean).join(', ');

export const QuestionView = memo(function QuestionView({ item, calls, fresh }: { item: QuestionItem; calls: Calls; fresh: boolean }) {
  const { words } = useLook();
  const { questions, answered, state } = item;
  const [picked, setPicked] = useState<Answer[]>(() => questions.map(() => ({ choices: [] })));
  const root = useRef<HTMLDivElement>(null);
  /** The card and the words that were chosen in it, where they stood. */
  const left = useRef<{ card: DOMRect; words: DOMRect[] }>(undefined);
  // The card folds into one line, and the chosen words go there.
  useLayoutEffect(() => {
    const was = left.current;
    const box = root.current;
    if (!answered || !was || !box || calm()) return;
    left.current = undefined;
    const ghost = box.querySelector<HTMLElement>('.kc-ghost');
    if (ghost) {
      ghost.style.height = `${was.card.height}px`;
      ghost.animate(
        [{ opacity: 1, transform: 'none' }, { opacity: 0, transform: `scaleY(${box.offsetHeight / was.card.height})` }],
        { duration: 380, easing: SPRING, fill: 'backwards' },
      );
    }
    box.querySelectorAll('[data-said]').forEach((words_, at) => {
      const from = was.words[at];
      if (from) fly(words_, new DOMRect(from.left, from.top, 0, 0), 420);
    });
  }, [answered]);
  if (answered || state === 'closed')
    return (
      <div ref={root} className={left.current ? 'kc-answered' : 'kc-answered kc-in'}>
        <div className="kc-ghost" />
        {questions.map((question, at) => (
          <div key={at} className="kc-chosen">
            {answered ? <Check size={14} drawn /> : null}
            <div style={{ minWidth: 0 }}>
              <div className="kc-fact">{question.text}</div>
              <div className={answered ? 'kc-medium' : 'kc-fact'} data-said={answered ? '' : undefined}>{answered ? said(answered[at]) : words.closed}</div>
            </div>
          </div>
        ))}
      </div>
    );
  const change = (at: number, next: Answer) => setPicked(picked.map((old, i) => (i === at ? next : old)));
  const ready = picked.every(({ choices, text }) => choices.length > 0 || text?.trim());
  return (
    <div ref={root} className="kc-card kc-rises" data-fresh={fresh || undefined}>
      {questions.map((question, at) => {
        const { choices, text } = picked[at] ?? { choices: [] };
        const multi = question.multi ?? false;
        return (
          <div key={at} role={multi ? 'group' : 'radiogroup'} aria-label={question.text}>
            {question.header ? <div className="kc-fact" style={{ paddingBottom: '.25rem' }}>{question.header}</div> : null}
            <h4 style={{ paddingBottom: '.75rem' }}>{question.text}</h4>
            <div className="kc-options">
              {question.options.map(({ label, about }, nth) => {
                const on = choices.includes(label);
                const next = multi ? (on ? choices.filter((c) => c !== label) : [...choices, label]) : [label];
                return (
                  <button key={label} type="button" className="kc-option" role={multi ? 'checkbox' : 'radio'} aria-checked={on}
                    style={{ '--nth': nth } as CSSProperties}
                    onPointerDown={(event) => {
                      // It fills from where it is touched.
                      const { left: x, top: y } = event.currentTarget.getBoundingClientRect();
                      event.currentTarget.style.setProperty('--x', `${event.clientX - x}px`);
                      event.currentTarget.style.setProperty('--y', `${event.clientY - y}px`);
                    }}
                    onClick={() => change(at, { choices: next, ...(multi && text ? { text } : {}) })}>
                    <span className="kc-mark" data-multi={multi || undefined}><Check /></span>
                    <span className="kc-medium">{label}</span>
                    {about ? <small>{about}</small> : null}
                  </button>
                );
              })}
              {question.own ? (
                <textarea className="kc-own" rows={1} placeholder={words.ownWords} aria-label={words.ownWords} value={text ?? ''}
                  onChange={({ target }) => change(at, { choices: multi ? choices : [], text: target.value })} />
              ) : null}
            </div>
          </div>
        );
      })}
      {ready ? (
        <div className="kc-actions kc-in">
          <button type="button" className="kc-action" data-main data-busy={state === 'busy' || undefined} disabled={state === 'busy'}
            onClick={() => {
              const box = root.current;
              if (box)
                left.current = {
                  card: box.getBoundingClientRect(),
                  words: [...box.querySelectorAll('.kc-options')].flatMap((group) => {
                    const chosen = group.querySelector('[aria-checked=true]>.kc-medium') ?? group.querySelector('.kc-own');
                    return chosen ? [chosen.getBoundingClientRect()] : [];
                  }),
                };
              calls.onAnswer?.({
                question: item.id,
                answers: picked.map(({ choices, text }) => ({ choices, ...(text?.trim() ? { text: text.trim() } : {}) })),
              });
            }}>
            {words.answer}
          </button>
        </div>
      ) : null}
    </div>
  );
});

export const CardView = memo(function CardView({ item, calls, fresh }: { item: CardItem; calls: Calls; fresh: boolean }) {
  const { words } = useLook();
  const { state, note } = item;
  // Whoever sees it done from the start sees no more than that it is.
  const [open] = useState(state !== 'done');
  return (
    <div className="kc-card" data-fresh={fresh || undefined}>
      <div>
        <h4>{item.title}</h4>
        {item.detail ? <div className="kc-fact" style={{ paddingTop: '.125rem' }}>{item.detail}</div> : null}
      </div>
      {item.parts.map((part, at) => {
        switch (part.as) {
          case 'text':
            return <div key={at}>{part.text}</div>;
          case 'before':
          case 'after': {
            const Tag = part.as === 'before' ? 'del' : 'ins';
            return (
              <div key={at} className={part.as === 'before' ? 'kc-before' : 'kc-after'}>
                {part.label ? <div className="kc-fact" style={{ color: 'inherit', opacity: 0.8 }}>{part.label}</div> : null}
                {part.label ? null : <span className="kc-said">{words[part.as]}: </span>}
                <Tag>{part.text}</Tag>
              </div>
            );
          }
          case 'facts':
            return (
              <dl key={at} className="kc-facts">
                {part.facts.map(({ label, value }) => [<dt key={label}>{label}</dt>, <dd key={`${label}=`}>{value}</dd>])}
              </dl>
            );
          case 'link':
            return (
              <button key={at} type="button" style={{ minHeight: '2.75rem' }} onClick={() => calls.onLink?.({ url: part.href })}>
                <div className="kc-medium">{part.title}</div>
                {part.detail ? <div className="kc-fact">{part.detail}</div> : null}
              </button>
            );
        }
      })}
      {note ? (
        <div className={state !== 'done' ? 'kc-notice kc-in' : open ? 'kc-sent kc-sends' : 'kc-sent'} role="status">
          {state === 'done' ? <i><b><Check size={14} drawn={open} /></b></i> : state === 'failed' ? <Alert /> : null}
          <span>{note}</span>
        </div>
      ) : null}
      {state === 'done' || item.actions.length === 0 ? null : (
        <div className="kc-actions">
          {item.actions.map(({ id, label, main }) => (
            <button key={id} type="button" className="kc-action" data-main={main || undefined} disabled={state === 'busy'}
              data-busy={state === 'busy' || undefined} onClick={() => calls.onAction?.({ item: item.id, action: id })}>
              {label}
            </button>
          ))}
        </div>
      )}
    </div>
  );
});
