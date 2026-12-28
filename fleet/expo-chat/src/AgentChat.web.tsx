import { memo, useCallback, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type Ref } from 'react';
import { useColorScheme, View } from 'react-native';
import { Rows } from './rows';
import { defaultWords, mergeTheme } from './theme';
import type { AgentChatProps, AgentChatRef, NativeItem } from './types';
import { PROMPT_LINES } from './fold';
import { AnswerView } from './web/answer';
import { Composer, type ComposerRef } from './web/composer';
import { css } from './web/css';
import { Down } from './web/icons';
import { CardView, Mine, Now, QuestionView, Worked, type Calls } from './web/items';
import { Live } from './web/live';
import { filesCss, PicturesContext, Viewer, type Shown } from './web/files';
import { copyText, LookContext, type Look } from './web/look';
import { LivingMoon } from './web/moon';
import { calm, SPRING, useGlide } from './web/motion';
import { varsOf } from './web/vars';

/** As near to the end as this counts as being there. */
const NEAR = 48;
/** So many at the end are always laid out; the ones before only when they are seen. */
const NEW = 12;
/** How far the ground reaches up behind the field, to fade the text out (.kc-foot). */
const FADE = 40;
/** So long the figure stays after the last word. */
const RESTS_MS = 7000;
const SEND_MS = 420;

export function AgentChat({ ref, ...props }: AgentChatProps & { ref?: Ref<AgentChatRef> }) {
  const { items, presence, composer, resolveLink, starters = [], greeting } = props;
  const system = useColorScheme();
  const theme = useMemo(() => mergeTheme(props.theme), [props.theme]);
  const color = theme[theme.scheme === 'system' ? (system === 'light' ? 'light' : 'dark') : theme.scheme];
  const words = useMemo(() => ({ ...defaultWords, ...props.words }), [props.words]);
  const vars = useMemo(() => varsOf(theme, color), [theme, color]);
  const top = props.insets?.top ?? 0;
  const bottom = props.insets?.bottom ?? 0;

  const [live] = useState(() => new Live());
  const [rows] = useState(() => new Rows(live.patch, resolveLink));
  const drawn = useMemo(() => {
    rows.setResolver(resolveLink);
    return rows.of(items);
  }, [items, resolveLink, rows]);

  // What comes one by one while somebody looks may move; a page that is loaded stands.
  // Only what comes after the last one that was there is new: older ones may be put before it.
  const known = useRef({ drawn, from: drawn.length });
  if (known.current.drawn !== drawn) {
    const had = new Set(known.current.drawn.map(({ id }) => id));
    const from = drawn.findLastIndex(({ id }) => had.has(id)) + 1;
    // The first that is there is what the chat was opened with, however short it is.
    known.current = { drawn, from: had.size && drawn.length - from <= 2 ? from : drawn.length };
  }
  const freshFrom = known.current.from;

  // The callbacks may be new with every render of the host; what is drawn is not.
  const latest = useRef(props);
  latest.current = props;
  const calls = useMemo<Calls>(
    () => ({
      onAnswer: (event) => latest.current.onAnswer?.(event),
      onAction: (event) => latest.current.onAction?.(event),
      onRetry: (event) => latest.current.onRetry?.(event),
      onLink: (event) => latest.current.onLink?.(event),
      onFold: (on) => {
        folding.current = on;
        const box = scroll.current;
        if (!box) return;
        // What grows is not the end: the page does not go after it.
        if (on) pinned.current = false;
        else pin(box.scrollHeight - box.clientHeight - box.scrollTop <= NEAR);
      },
    }),
    [],
  );
  const promptLines = Math.max(0, Math.round(props.promptLines ?? PROMPT_LINES));
  const look = useMemo<Look>(
    () => ({ color, theme, words, promptLines, onLink: (url) => latest.current.onLink?.({ url }) }),
    [color, theme, words, promptLines],
  );

  // What comes into sight in one frame is asked for together, and once.
  const wanted = useRef({ asked: new Set<string>(), next: [] as string[] });
  const want = useCallback((file: string) => {
    const { asked, next } = wanted.current;
    if (asked.has(file)) return;
    asked.add(file);
    if (next.push(file) > 1) return;
    requestAnimationFrame(() => latest.current.onPictures?.({ files: next.splice(0) }));
  }, []);
  const pictures = props.pictures ?? NO_PICTURES;
  const shelf = useMemo(
    () => ({ pictures, want, onFile: (event: { file: string; item?: string }) => latest.current.onFile?.(event) }),
    [pictures, want],
  );
  const [shown, setShown] = useState<Shown>();

  const scroll = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const foot = useRef<HTMLDivElement>(null);
  const field = useRef<ComposerRef>(null);
  const end = useRef<HTMLDivElement>(null);
  const large = useRef<HTMLDivElement>(null);
  const largeAt = useRef<DOMRect>(undefined);
  const still = useGlide(list, end);
  const [writing, setWriting] = useState(false);
  live.onWriting = setWriting;
  const pinned = useRef(true);
  /** A person's message grows or shrinks: that is neither something new nor reading back. */
  const folding = useRef(false);
  const [away, setAway] = useState(false);
  const [below, setBelow] = useState(false);
  const [footHeight, setFootHeight] = useState(96);
  const [menu, setMenu] = useState<{ x: number; y: number; text: string }>();
  /** The bubble that is on its way, and what it leaves behind. */
  const flight = useRef<{ id: string; from: DOMRect; height: number; top: number }>(undefined);

  const pin = useCallback((on: boolean) => {
    pinned.current = on;
    setAway(!on);
    if (on) setBelow(false);
  }, []);

  // The end stays in view: it is followed, not jumped to, so that no line hops.
  useEffect(() => {
    const box = scroll.current;
    const inner = list.current;
    const under = foot.current;
    if (!box || !inner || !under) return;
    let frame = 0;
    let exact = 0;
    const end = () => box.scrollHeight - box.clientHeight;
    const follow = () => {
      frame = 0;
      if (!pinned.current || inner.querySelector('.kc-empty')) return;
      const rest = end() - exact;
      if (rest < 0.5 || rest > box.clientHeight * 0.8) {
        box.scrollTop = exact = end();
        return;
      }
      exact += rest * 0.16;
      box.scrollTop = exact;
      frame = requestAnimationFrame(follow);
    };
    let height = 0;
    const sizes = new ResizeObserver(() => {
      setFootHeight(under.offsetHeight);
      const grew = inner.offsetHeight > height;
      height = inner.offsetHeight;
      if (!pinned.current) {
        if (grew && !folding.current) setBelow(true);
      } else if (!frame) {
        exact = box.scrollTop;
        frame = requestAnimationFrame(follow);
      }
    });
    sizes.observe(inner);
    sizes.observe(under);
    sizes.observe(box);
    // An empty chat taller than the screen begins at its top; there is no end to follow yet.
    box.scrollTop = inner.querySelector('.kc-empty') ? 0 : end();

    let last = box.scrollTop;
    let touched = 0;
    const touch = () => (touched = performance.now());
    const moved = () => {
      const now = box.scrollTop;
      const up = now < last - 1;
      last = now;
      if (now < box.clientHeight && up && latest.current.hasOlder) latest.current.onOlder?.();
      if (up && !folding.current && performance.now() - touched < 1200 && end() - now > NEAR) {
        // Whoever reads back does not wait for the rest either.
        live.finish();
        pin(false);
      } else if (!pinned.current && !folding.current && end() - now <= NEAR) pin(true);
    };
    // To unfold a message is no word about the answer that is written below it.
    const all = (event: Event) => {
      if (!(event.target as HTMLElement).closest('.kc-all')) live.finish();
    };
    box.addEventListener('click', all);
    box.addEventListener('scroll', moved, { passive: true });
    for (const name of ['wheel', 'touchmove', 'keydown', 'pointerdown'] as const)
      box.addEventListener(name, touch, { passive: true });
    return () => {
      sizes.disconnect();
      cancelAnimationFrame(frame);
      box.removeEventListener('click', all);
      box.removeEventListener('scroll', moved);
      for (const name of ['wheel', 'touchmove', 'keydown', 'pointerdown'] as const)
        box.removeEventListener(name, touch);
    };
  }, [live, pin]);

  // Older ones came above: what one reads stays where it is.
  const first = useRef<{ id?: string; height: number }>({ height: 0 });
  useLayoutEffect(() => {
    const box = scroll.current;
    const inner = list.current;
    if (!box || !inner) return;
    const was = first.current;
    const id = drawn[0]?.id;
    if (was.id && id !== was.id && drawn.some((item) => item.id === was.id))
      box.scrollTop += inner.offsetHeight - was.height;
    first.current = { id, height: inner.offsetHeight };
  }, [drawn]);

  // The text lifts out of the field and becomes the bubble; the rest makes room for it.
  useLayoutEffect(() => {
    const going = flight.current;
    const box = scroll.current;
    const inner = list.current;
    if (!going || !box || !inner) return;
    const bubble = inner.querySelector<HTMLElement>(`[data-bubble="${CSS.escape(going.id)}"]`);
    if (!bubble) return;
    flight.current = undefined;
    box.scrollTop = box.scrollHeight;
    still.current = true;
    if (calm()) return;
    const timing = { duration: SEND_MS, easing: SPRING, fill: 'backwards' } as const;
    const mine = bubble.closest('.kc-item');
    const others = [...inner.children].filter((child) => child !== mine).slice(-NEW);
    const moved = inner.offsetHeight - going.height;
    if (going.top > 0)
      for (const other of others)
        other.animate([{ transform: `translateY(${moved}px)` }, { transform: 'none' }], timing);
    const words_ = bubble.querySelector(':scope>.kc-prompt')?.getBoundingClientRect() ?? bubble.getBoundingClientRect();
    bubble.animate(
      [
        { transform: `translate(${going.from.left - words_.left}px, ${going.from.top - words_.top}px)` },
        { transform: 'none' },
      ],
      timing,
    );
    bubble.animate([{ color: color.text }, { color: color.onMine }], { ...timing, duration: SEND_MS * 0.6 });
    bubble.animate([{ opacity: 0, transform: 'scale(1.04, 1.1)' }, { opacity: 1, transform: 'none' }], {
      ...timing,
      pseudoElement: '::before',
    });
    // It has arrived: its light goes on, once.
    bubble.animate([{ opacity: 0 }, { opacity: 1, offset: 0.35 }, { opacity: 0 }], {
      duration: 480,
      delay: SEND_MS * 0.55,
      pseudoElement: '::after',
    });
  }, [color, drawn, still]);

  const send = (text: string, from: DOMRect, files: string[] = []) => {
    const id = crypto.randomUUID?.() ?? `m${Date.now()}-${Math.random().toString(36).slice(2)}`;
    flight.current = { id, from, height: list.current?.offsetHeight ?? 0, top: scroll.current?.scrollHeight ?? 0 };
    pin(true);
    props.onSend({ id, text, ...(files.length ? { files } : {}) });
  };

  const toEnd = useCallback(
    (animated = true) => {
      const box = scroll.current;
      if (!box) return;
      pin(true);
      const far = box.scrollHeight - box.clientHeight - box.scrollTop > box.clientHeight * 2;
      box.scrollTo({ top: box.scrollHeight, behavior: animated && !far ? 'smooth' : 'instant' });
    },
    [pin],
  );

  useImperativeHandle(
    ref,
    () => ({
      append: (id, delta, anew) => rows.append(id, delta, anew),
      scrollToEnd: toEnd,
      focus: () => field.current?.focus(),
      setDraft: (text, notSent) => {
        if (flight.current?.id === notSent) flight.current = undefined;
        field.current?.set(text);
      },
      openFile: ({ uri, name, file, type }) => {
        if (type && !type.startsWith('image/')) return void window.open(uri, '_blank', 'noopener');
        const from = file ? scroll.current?.querySelector(`[data-file="${CSS.escape(file)}"]`)?.getBoundingClientRect() : undefined;
        setShown({ uri, name, type, from });
      },
    }),
    [rows, toEnd],
  );

  // A finished answer is said once and whole, never word by word.
  const last = drawn[drawn.length - 1];
  const finished = useRef<string>(undefined);
  const said = last?.kind === 'answer' && last.done ? last : undefined;
  const [toSay, setToSay] = useState('');
  useEffect(() => {
    if (finished.current !== undefined && said && said.id !== finished.current) setToSay(said.plain);
    finished.current = said?.id ?? '';
  }, [said]);

  const working = last?.kind === 'work' && last.seconds === undefined ? last : undefined;
  const ran = useRef<string>(undefined);
  if (working) ran.current = working.id;
  const empty = drawn.length === 0;
  // The words may all be here and not yet be on the page: until then it writes.
  const seen = writing && (presence.state === 'idle' || presence.state === 'thinking')
    ? { ...presence, state: 'writing' as const, label: undefined } : presence;
  useLayoutEffect(() => {
    if (empty) largeAt.current = large.current?.getBoundingClientRect();
  });

  // With nothing to do and the answer read, the figure leaves the page to the words.
  const [resting, setResting] = useState(false);
  const quiet = seen.state === 'idle' && !working;
  useEffect(() => {
    setResting(false);
    if (!quiet) return;
    const timer = setTimeout(() => setResting(true), RESTS_MS);
    return () => clearTimeout(timer);
  }, [quiet, last?.id]);

  return (
    <View style={[{ flex: 1 }, props.style]}>
      <style href="karmax-expo-chat" precedence="medium">{css + filesCss}</style>
      <LookContext value={look}><PicturesContext value={shelf}>
        <div className="kc" style={vars} onContextMenu={(event) => {
          const item = (event.target as HTMLElement).closest<HTMLElement>('[data-id]')?.dataset.id;
          const found = drawn.find(({ id }) => id === item);
          const text = found?.kind === 'answer' ? found.plain : found?.kind === 'mine' ? found.text : '';
          if (!text || getSelection()?.toString()) return;
          event.preventDefault();
          const box = event.currentTarget.getBoundingClientRect();
          setMenu({ text, x: Math.min(event.clientX - box.left, box.width - 192), y: Math.min(event.clientY - box.top, box.height - 160) });
        }}>
          <div ref={scroll} className="kc-scroll" tabIndex={-1}>
            <div ref={list} className="kc-list" style={{ paddingTop: top, paddingBottom: footHeight - FADE + 24 }}>
              {empty ? (
                <>
                  <div className="kc-empty">
                    <div className="kc-aurora" aria-hidden />
                    <div className="kc-moonrise">
                      <div ref={large}><LivingMoon px={112} presence={presence} color={color} beat={live.beat} /></div>
                    </div>
                    {greeting ? <h1>{greeting}</h1> : null}
                  </div>
                  <div className="kc-starters">
                    {starters.map((starter, nth) => (
                      <button key={starter.text} type="button" className="kc-starter" style={{ '--nth': nth } as CSSProperties} onClick={(event) => {
                        const box = event.currentTarget.getBoundingClientRect();
                        send(starter.send ?? starter.text, new DOMRect(box.left + 18, box.top + 14, box.width, box.height));
                      }}>
                        {starter.text}
                      </button>
                    ))}
                  </div>
                </>
              ) : (
                <>
                  {drawn.map((item, at) =>
                    item === working ? null : (
                      <ItemView key={item.id} item={item} old={at < drawn.length - NEW} fresh={at >= freshFrom || item.id === ran.current} live={live} calls={calls} />
                    ),
                  )}
                  <div ref={end} className="kc-end" data-off={resting || undefined}>
                    <LivingMoon px={26} presence={seen} color={color} beat={live.beat} from={largeAt.current}
                      step={working ? `${working.id} ${working.steps.length}` : undefined} />
                    <Now item={working} label={seen.state === 'idle' ? undefined : seen.label} thinks={seen.state === 'thinking'} />
                  </div>
                </>
              )}
            </div>
          </div>
          {top > 0 ? <div className="kc-head" style={{ height: top + 16 }} /> : null}
          <div ref={foot} className="kc-foot" style={{ paddingBottom: Math.max(12, bottom) }}>
            <button type="button" className="kc-new" data-off={!away || undefined} data-bare={!below || undefined}
              aria-label={words.newBelow} onClick={() => toEnd()}>
              <i><Down /></i>
              {below ? <span className="kc-medium">{words.newBelow}</span> : null}
            </button>
            <Composer ref={field} composer={composer} onSend={send} onStop={() => {
              live.finish();
              if (composer.canStop) props.onStop?.();
            }} writing={writing} onDraft={props.onDraft} onAttach={props.onAttach} onPaste={props.onPaste} onFile={props.onFile}
              onFileRemove={props.onFileRemove} onFileRetry={props.onFileRetry} onChoice={props.onChoice} />
          </div>
          {menu ? <Menu {...menu} close={() => setMenu(undefined)} quote={(text) => field.current?.quote(text)} words={words} /> : null}
          {shown ? <Viewer {...shown} close={() => setShown(undefined)} /> : null}
          <div className="kc-said" aria-live="polite">{toSay}</div>
        </div>
      </PicturesContext></LookContext>
    </View>
  );
}

const NO_PICTURES: Record<string, string> = {};

const ItemView = memo(function ItemView({ item, old, fresh: now, live, calls }: {
  item: NativeItem;
  old: boolean;
  fresh: boolean;
  live: Live;
  calls: Calls;
}) {
  const [fresh] = useState(now);
  return (
    <div className="kc-item" data-kind={item.kind} data-id={item.id} data-old={old || undefined}>
      {item.kind === 'mine' ? <Mine item={item} calls={calls} />
        : item.kind === 'answer' ? <AnswerView item={item} live={live} fresh={fresh} />
        : item.kind === 'work' ? <Worked item={item} fresh={fresh} />
        : item.kind === 'question' ? <QuestionView item={item} calls={calls} fresh={fresh} />
        : item.kind === 'card' ? <CardView item={item} calls={calls} fresh={fresh} />
        : item.kind === 'day' ? <div className="kc-day kc-fact">{item.text}</div>
        : (
          <div className="kc-notice" role="status">
            {item.tone && item.tone !== 'plain' ? <span className="kc-dot" data-tone={item.tone} /> : null}
            <div>
              {item.text}
              {item.action ? (
                <button type="button" className="kc-action" onClick={() => calls.onAction?.({ item: item.id, action: item.action?.id ?? '' })}>
                  {item.action.label}
                </button>
              ) : null}
            </div>
          </div>
        )}
    </div>
  );
});

function Menu({ x, y, text, close, quote, words }: {
  x: number;
  y: number;
  text: string;
  close: () => void;
  quote: (text: string) => void;
  words: Look['words'];
}) {
  const box = useRef<HTMLDivElement>(null);
  useEffect(() => {
    box.current?.querySelector('button')?.focus();
    const out = (event: Event) => {
      if (event instanceof KeyboardEvent ? event.key === 'Escape' : !box.current?.contains(event.target as Node)) close();
    };
    addEventListener('pointerdown', out, true);
    addEventListener('keydown', out);
    return () => {
      removeEventListener('pointerdown', out, true);
      removeEventListener('keydown', out);
    };
  }, [close]);
  const does = (run: () => void) => () => {
    run();
    close();
  };
  return (
    <div ref={box} className="kc-menu" role="menu" style={{ left: x, top: y }}>
      <button type="button" role="menuitem" onClick={does(() => void copyText(text))}>{words.copy}</button>
      {typeof navigator.share === 'function' ? (
        <button type="button" role="menuitem" onClick={does(() => void navigator.share({ text }).catch(() => {}))}>{words.share}</button>
      ) : null}
      <button type="button" role="menuitem" onClick={does(() => quote(text))}>{words.quote}</button>
    </div>
  );
}
