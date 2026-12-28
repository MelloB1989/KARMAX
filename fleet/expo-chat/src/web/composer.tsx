import { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type Ref } from 'react';
import type { AgentChatProps, Choice, Composer as Props } from '../types';
import { Check, Plus, Stop, Up } from './icons';
import { sendingOf } from '../files';
import { Ring, Tray } from './files';
import { useLook } from './look';
import { Roll } from './roll';

export type ComposerRef = {
  focus: () => void;
  set: (text: string) => void;
  quote: (text: string) => void;
};

export function Composer({ ref, composer, onSend, onStop, onDraft, onAttach, onPaste, onFile, onFileRemove, onFileRetry, onChoice, writing }: Pick<AgentChatProps, 'onAttach' | 'onPaste' | 'onFile' | 'onFileRemove' | 'onFileRetry'> & {
  ref: Ref<ComposerRef>;
  composer: Props;
  /** `from`: where the text stood, for its way into the list. */
  onSend: (text: string, from: DOMRect, files: string[]) => void;
  onStop?: () => void;
  onDraft?: (event: { text: string }) => void;
  onChoice?: (event: { id: string; value: string }) => void;
  /** Words are still being let out, though all of them are here. */
  writing: boolean;
}) {
  const { words } = useLook();
  const [text, setText] = useState(composer.draft ?? '');
  const field = useRef<HTMLTextAreaElement>(null);
  const draft = useRef({ text, told: text, timer: 0 });
  const tell = useRef(onDraft);
  tell.current = onDraft;

  useLayoutEffect(() => {
    const area = field.current;
    if (!area) return;
    area.style.height = 'auto';
    area.style.height = `${area.scrollHeight}px`;
  }, [text]);

  const say = () => {
    const now = draft.current;
    clearTimeout(now.timer);
    now.timer = 0;
    if (now.text !== now.told) tell.current?.({ text: (now.told = now.text) });
  };
  const change = (next: string) => {
    setText(next);
    draft.current.text = next;
    if (!draft.current.timer) draft.current.timer = window.setTimeout(say, 300);
  };
  // What one wrote is not lost with the view.
  useEffect(() => say, []);

  const [, again] = useState(0);
  useImperativeHandle(ref, () => ({
    focus: () => field.current?.focus(),
    // What waited for its files does not go with other words: nobody pressed for that.
    set: (next) => {
      setAsked(false);
      gone.current.clear();
      again((n) => n + 1);
      change(next);
    },
    quote: (quoted) => {
      change(`${quoted.split('\n').map((line) => `> ${line}`).join('\n')}\n\n${draft.current.text}`);
      field.current?.focus();
    },
  }));

  // Named in `onSend` already; the host takes them away in a moment.
  const gone = useRef(new Set<string>());
  for (const id of gone.current) if (!composer.files?.some((file) => file.id === id)) gone.current.delete(id);
  const files = composer.files?.filter(({ id }) => !gone.current.has(id)) ?? [];
  const uploads = sendingOf(files);
  const [asked, setAsked] = useState(false);
  const ready = (text.trim().length > 0 || files.length > 0) && text.length <= (composer.max ?? Infinity);
  const stops = (composer.canStop || writing) && !text.trim() && files.length === 0;
  const waits = asked && ready && uploads === 'waits';
  const send = () => {
    const area = field.current;
    if (!ready || !area) return;
    // A second press takes it back.
    if (uploads !== 'ready') return setAsked(uploads === 'waits' && !asked);
    setAsked(false);
    for (const { id } of files) gone.current.add(id);
    const style = getComputedStyle(area);
    const box = area.getBoundingClientRect();
    const left = parseFloat(style.paddingLeft);
    const top = parseFloat(style.paddingTop);
    onSend(text.trim(), new DOMRect(box.left + left, box.top + top, box.width - left, box.height - 2 * top), files.map(({ id }) => id));
    change('');
    say();
  };

  const sendNow = useRef(send);
  sendNow.current = send;
  const enabled = composer.enabled;
  useEffect(() => {
    if (!asked) return;
    if (uploads === 'ready' && enabled) sendNow.current();
    else if (uploads === 'failed') setAsked(false);
  }, [asked, enabled, uploads]);
  const note = composer.note || (waits ? words.filesWait : enabled && uploads === 'failed' ? words.filesFailed : undefined);

  return (
    <>
      {note ? <div className="kc-note kc-fact" role="status">{note}</div> : null}
      {composer.enabled ? (
        <div className="kc-field" data-choices={composer.choices?.length ? '' : undefined} data-files={files.length ? '' : undefined}>
          <Tray files={files} onFile={onFile} onRemove={onFileRemove} onRetry={onFileRetry} />
          {composer.canAttach ? (
            <Attach options={composer.attach} onAttach={onAttach} />
          ) : null}
          <textarea ref={field} rows={1} value={text} placeholder={composer.placeholder} aria-label={composer.placeholder}
            onChange={({ target }) => change(target.value)}
            onPaste={(event) => {
              const found = [...event.clipboardData.files].filter(({ type }) => type.startsWith('image/'));
              if (!found.length || !composer.canAttach || !onPaste) return;
              event.preventDefault();
              onPaste({ files: found.map((file) => ({ uri: URL.createObjectURL(file), name: file.name, type: file.type })) });
            }}
            onKeyDown={(event) => {
              // With a mouse the return key sends; on a phone it is a new line.
              if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
              if (!matchMedia('(pointer: fine)').matches) return;
              event.preventDefault();
              send();
            }} />
          {composer.choices?.length ? <Choices choices={composer.choices} later={composer.canStop} onChoice={onChoice} /> : null}
          <button type="button" className="kc-go" data-stops={stops || undefined} data-waits={waits || undefined} data-off={!(ready || stops) || undefined} tabIndex={ready || stops ? 0 : -1}
            aria-hidden={!(ready || stops)} aria-label={stops ? words.stop : words.send}
            onPointerDown={(event) => event.preventDefault()} onClick={stops ? onStop : send}>
            <span>{waits ? <Ring /> : <><Up /><Stop /></>}</span>
          </button>
        </div>
      ) : null}
    </>
  );
}

function Attach({ options, onAttach }: { options: Props['attach']; onAttach: AgentChatProps['onAttach'] }) {
  const { words } = useLook();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const out = (event: Event) => {
      if (event instanceof KeyboardEvent ? event.key === 'Escape' : !root.current?.contains(event.target as Node)) setOpen(false);
    };
    root.current?.querySelector<HTMLElement>('[role=menuitem]')?.focus();
    addEventListener('pointerdown', out, true);
    addEventListener('keydown', out);
    return () => {
      removeEventListener('pointerdown', out, true);
      removeEventListener('keydown', out);
    };
  }, [open]);
  return (
    <div ref={root} className="kc-attach">
      <button type="button" className="kc-plus" aria-label={words.attach} aria-haspopup={options?.length ? 'menu' : undefined} aria-expanded={options?.length ? open : undefined}
        onClick={() => (options?.length ? setOpen(!open) : onAttach?.({}))}><Plus /></button>
      {open ? (
        <div className="kc-menu" role="menu">
          {options?.map(({ id, label }) => (
            <button key={id} type="button" role="menuitem" onClick={() => { setOpen(false); onAttach?.({ id }); }}>{label}</button>
          ))}
        </div>
      ) : null}
    </div>
  );
}

/** What answers, in one word; a tap opens the rest. */
function Choices({ choices, later, onChoice }: {
  choices: Choice[];
  later: boolean;
  onChoice?: (event: { id: string; value: string }) => void;
}) {
  const { words } = useLook();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const chosen = choices
    .flatMap(({ value, options }) => options.find(({ id }) => id === value)?.label ?? [])
    .join(', ');
  useEffect(() => {
    if (!open) return;
    const all = () => [...(root.current?.querySelectorAll<HTMLElement>('[role=menuitemradio]') ?? [])];
    (all().find((one) => one.ariaChecked === 'true') ?? all()[0])?.focus();
    const out = (event: PointerEvent) => {
      if (!root.current?.contains(event.target as Node)) setOpen(false);
    };
    const key = (event: KeyboardEvent) => {
      const way = { ArrowDown: 1, ArrowUp: -1 }[event.key];
      if (way) {
        event.preventDefault();
        const list = all();
        list[(list.indexOf(document.activeElement as HTMLElement) + way + list.length) % list.length]?.focus();
      } else if (event.key === 'Escape') {
        setOpen(false);
        root.current?.querySelector('button')?.focus();
      }
    };
    addEventListener('pointerdown', out, true);
    addEventListener('keydown', key);
    return () => {
      removeEventListener('pointerdown', out, true);
      removeEventListener('keydown', key);
    };
  }, [open]);
  return (
    <div ref={root} className="kc-choices">
      <button type="button" className="kc-choice kc-medium" aria-haspopup="menu" aria-expanded={open}
        aria-label={[choices.map(({ label }) => label).join(', '), chosen].join(': ')} onClick={() => setOpen(!open)}>
        <Roll id={chosen}>{chosen || choices[0]?.label}</Roll>
      </button>
      {open ? (
        <div className="kc-menu" role="menu">
          {choices.map(({ id, label, value, options }) => (
            <div key={id} role="group" aria-label={label}>
              <div className="kc-fact">{label}</div>
              {options.map((option) => (
                <button key={option.id} type="button" role="menuitemradio" aria-checked={option.id === value}
                  onClick={() => {
                    setOpen(false);
                    if (option.id !== value) onChoice?.({ id, value: option.id });
                  }}>
                  <span>{option.label}{option.note ? <small className="kc-fact">{option.note}</small> : null}</span>
                  <Check size={14} />
                </button>
              ))}
            </div>
          ))}
          {later ? <div className="kc-fact kc-later">{words.nextAnswer}</div> : null}
        </div>
      ) : null}
    </div>
  );
}
