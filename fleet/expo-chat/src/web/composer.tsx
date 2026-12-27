import { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState, type Ref } from 'react';
import type { Composer as Props } from '../types';
import { Plus, Stop, Up } from './icons';
import { useLook } from './look';

export type ComposerRef = {
  focus: () => void;
  set: (text: string) => void;
  quote: (text: string) => void;
};

export function Composer({ ref, composer, onSend, onStop, onDraft, onAttach }: {
  ref: Ref<ComposerRef>;
  composer: Props;
  /** `from`: where the text stood, for its way into the list. */
  onSend: (text: string, from: DOMRect) => void;
  onStop?: () => void;
  onDraft?: (event: { text: string }) => void;
  onAttach?: () => void;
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

  useImperativeHandle(ref, () => ({
    focus: () => field.current?.focus(),
    set: change,
    quote: (quoted) => {
      change(`${quoted.split('\n').map((line) => `> ${line}`).join('\n')}\n\n${draft.current.text}`);
      field.current?.focus();
    },
  }));

  const ready = text.trim().length > 0 && text.length <= (composer.max ?? Infinity);
  const stops = composer.canStop && !text.trim();
  const send = () => {
    const area = field.current;
    if (!ready || !area) return;
    const style = getComputedStyle(area);
    const box = area.getBoundingClientRect();
    const left = parseFloat(style.paddingLeft);
    const top = parseFloat(style.paddingTop);
    onSend(text.trim(), new DOMRect(box.left + left, box.top + top, box.width - left, box.height - 2 * top));
    change('');
    say();
  };

  return (
    <>
      {composer.note ? <div className="kc-note kc-fact" role="status">{composer.note}</div> : null}
      {composer.enabled ? (
        <div className="kc-field">
          {composer.canAttach ? (
            <button type="button" className="kc-plus" aria-label={words.attach} onClick={onAttach}><Plus /></button>
          ) : null}
          <textarea ref={field} rows={1} value={text} placeholder={composer.placeholder} aria-label={composer.placeholder}
            onChange={({ target }) => change(target.value)}
            onKeyDown={(event) => {
              // With a mouse the return key sends; on a phone it is a new line.
              if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
              if (!matchMedia('(pointer: fine)').matches) return;
              event.preventDefault();
              send();
            }} />
          <button type="button" className="kc-go" data-off={!(ready || stops) || undefined} tabIndex={ready || stops ? 0 : -1}
            aria-hidden={!(ready || stops)} aria-label={stops ? words.stop : words.send}
            onPointerDown={(event) => event.preventDefault()} onClick={stops ? onStop : send}>
            <span>{stops ? <Stop /> : <Up />}</span>
          </button>
        </div>
      ) : null}
    </>
  );
}
