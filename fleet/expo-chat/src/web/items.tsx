import { memo, useEffect, useId, useState } from 'react';
import type { AgentChatProps, Answer, CardItem, MineItem, QuestionItem, WorkItem } from '../types';
import { Check, Cross, More } from './icons';
import { timeText, useLook } from './look';

export type Calls = Pick<AgentChatProps, 'onAnswer' | 'onAction' | 'onRetry' | 'onLink'>;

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
    <div className="kc-mine">
      {item.author ? <div className="kc-fact" style={{ padding: '0 .375rem .25rem' }}>{item.author}</div> : null}
      <div className="kc-bubble" data-bubble={item.id}><span>{item.text}</span></div>
      {below ? (
        <div className="kc-below kc-fact kc-in">
          {state === 'failed' ? <span className="kc-dot" data-tone="broken" /> : null}
          <span>{below}</span>
          {state === 'failed' && calls.onRetry ? (
            <button type="button" className="kc-medium" onClick={() => calls.onRetry?.({ id: item.id })}>{words.retry}</button>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

/** What is being done now, beside the figure: one line that changes. */
export function WorkNow({ item }: { item: WorkItem }) {
  const { words } = useLook();
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, []);
  const step = item.steps.findLast(({ state }) => state === 'running') ?? item.steps[item.steps.length - 1];
  const seconds = (now - item.since) / 1000;
  return (
    <div className="kc-now">
      <span key={item.steps.length}>
        <span>{step?.label}</span>
        {seconds >= 2 ? <span className="kc-fact" aria-hidden>{timeText(seconds, words)}</span> : null}
      </span>
    </div>
  );
}

export function Worked({ item }: { item: WorkItem }) {
  const { words } = useLook();
  const [open, setOpen] = useState(false);
  const id = useId();
  const n = item.steps.length;
  const line = (n === 1 ? words.workedOne : words.worked)
    .replace('{time}', timeText(Math.max(1, item.seconds ?? 0), words))
    .replace('{n}', String(n));
  return (
    <div>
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

export const QuestionView = memo(function QuestionView({ item, calls }: { item: QuestionItem; calls: Calls }) {
  const { words } = useLook();
  const { questions, answered, state } = item;
  const [picked, setPicked] = useState<Answer[]>(() => questions.map(() => ({ choices: [] })));
  if (answered || state === 'closed')
    return (
      <div className="kc-in" style={{ display: 'grid', gap: '.5rem' }}>
        {questions.map((question, at) => (
          <div key={at} className="kc-chosen">
            {answered ? <Check size={14} /> : null}
            <div style={{ minWidth: 0 }}>
              <div className="kc-fact">{question.text}</div>
              <div className={answered ? 'kc-medium' : 'kc-fact'}>{answered ? said(answered[at]) : words.closed}</div>
            </div>
          </div>
        ))}
      </div>
    );
  const change = (at: number, next: Answer) => setPicked(picked.map((old, i) => (i === at ? next : old)));
  const ready = picked.every(({ choices, text }) => choices.length > 0 || text?.trim());
  return (
    <div className="kc-card kc-in">
      {questions.map((question, at) => {
        const { choices, text } = picked[at] ?? { choices: [] };
        const multi = question.multi ?? false;
        return (
          <div key={at} role={multi ? 'group' : 'radiogroup'} aria-label={question.text}>
            {question.header ? <div className="kc-fact" style={{ paddingBottom: '.25rem' }}>{question.header}</div> : null}
            <h4 style={{ paddingBottom: '.75rem' }}>{question.text}</h4>
            <div className="kc-options">
              {question.options.map(({ label, about }) => {
                const on = choices.includes(label);
                const next = multi ? (on ? choices.filter((c) => c !== label) : [...choices, label]) : [label];
                return (
                  <button key={label} type="button" className="kc-option" role={multi ? 'checkbox' : 'radio'} aria-checked={on}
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
            onClick={() =>
              calls.onAnswer?.({
                question: item.id,
                answers: picked.map(({ choices, text }) => ({ choices, ...(text?.trim() ? { text: text.trim() } : {}) })),
              })
            }>
            {words.answer}
          </button>
        </div>
      ) : null}
    </div>
  );
});

export const CardView = memo(function CardView({ item, calls }: { item: CardItem; calls: Calls }) {
  const { state, note } = item;
  return (
    <div className="kc-card">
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
                <Tag style={{ textDecoration: 'inherit' }}>{part.text}</Tag>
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
        <div className={state === 'done' ? 'kc-chosen kc-in' : 'kc-notice kc-in'} role="status">
          {state === 'done' ? <Check size={14} /> : state === 'failed' ? <span className="kc-dot" data-tone="broken" /> : null}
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
