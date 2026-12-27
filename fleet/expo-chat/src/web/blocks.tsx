import { memo, useEffect, useRef, useState, type CSSProperties, type ReactNode } from 'react';
import type { Block, Span } from '../types';
import { Check } from './icons';
import { copyText, useLook } from './look';
import { Moon } from './moon';
import { wordsOf } from './pace';
import { Roll } from './roll';

/** One block of an answer. `fresh`: its words fade in, each when it is first drawn. */
export const BlockView = memo(function BlockView({ block, fresh }: { block: Block; fresh: boolean }) {
  switch (block.type) {
    case 'heading': {
      const Tag = (['h2', 'h3', 'h4'] as const)[block.level - 1] ?? 'h4';
      return <Tag><Spans spans={block.spans} fresh={fresh} /></Tag>;
    }
    case 'text':
      return <p><Spans spans={block.spans} fresh={fresh} /></p>;
    case 'list':
      return (
        <ul>
          {block.items.map((item, at) => (
            <li key={at} style={{ '--depth': item.depth } as CSSProperties} className={fresh ? 'kc-w' : undefined}>
              {item.checked === undefined ? (
                <i>{item.marker}</i>
              ) : (
                <span className="kc-box" data-on={item.checked || undefined}>
                  {item.checked ? <Check size={10} /> : null}
                </span>
              )}
              <span><Spans spans={item.spans} fresh={fresh} /></span>
            </li>
          ))}
        </ul>
      );
    case 'code':
      return <Code text={block.text} lang={block.lang} fresh={fresh} />;
    case 'quote':
      return (
        <blockquote>
          {block.blocks.map((inner, at) => <BlockView key={at} block={inner} fresh={fresh} />)}
        </blockquote>
      );
    case 'table': {
      const cell = (spans: Span[], at: number, Tag: 'th' | 'td') => (
        <Tag key={at} style={{ textAlign: block.align[at] ?? 'left' }}><Spans spans={spans} fresh={false} /></Tag>
      );
      return (
        <div className="kc-table" tabIndex={0} role="region">
          <table>
            <thead><tr>{block.head.map((spans, at) => cell(spans, at, 'th'))}</tr></thead>
            <tbody>
              {block.rows.map((row, at) => (
                <tr key={at} className={fresh ? 'kc-w' : undefined}>{row.map((spans, i) => cell(spans, i, 'td'))}</tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    }
    case 'rule':
      return <hr />;
  }
});

function Spans({ spans, fresh }: { spans: Span[]; fresh: boolean }) {
  const { color, onLink } = useLook();
  return spans.map((span, at) => {
    const open = (url: string) => (event: { preventDefault: () => void }) => {
      event.preventDefault();
      onLink(url);
    };
    if ('chip' in span) {
      const { title, progress, tone } = span.chip;
      return (
        <button key={at} type="button" className={`kc-chip ${fresh ? 'kc-w' : ''}`} onClick={open(span.href)}>
          {progress === undefined ? null : <Moon px={16} phase={progress} tone={tone} color={color} />}
          <span>{title}</span>
        </button>
      );
    }
    let out: ReactNode = fresh
      ? wordsOf(span.text).map((word, i) => <span key={i} className="kc-w">{word}</span>)
      : span.text;
    if (span.code) out = <code>{out}</code>;
    if (span.strike) out = <s>{out}</s>;
    if (span.bold || span.italic)
      out = (
        <span className={span.bold ? 'kc-strong' : undefined}
          style={span.italic ? { fontStyle: 'italic', fontFamily: span.bold ? undefined : 'var(--f-italic)' } : undefined}>
          {out}
        </span>
      );
    return span.href ? (
      <a key={at} href={span.href} onClick={open(span.href)}>{out}</a>
    ) : (
      <span key={at}>{out}</span>
    );
  });
}

function Code({ text, lang, fresh }: { text: string; lang?: string; fresh: boolean }) {
  const { words } = useLook();
  const [copied, setCopied] = useState(false);
  const [more, setMore] = useState(false);
  const pre = useRef<HTMLPreElement>(null);
  const look = () => {
    const box = pre.current;
    if (box) setMore(box.scrollWidth - box.clientWidth - box.scrollLeft > 2);
  };
  useEffect(look, [text]);
  const copy = () => {
    void copyText(text).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1600);
    });
  };
  return (
    <div className="kc-code" data-more={more || undefined}>
      <header>
        <span className="kc-fact">{lang ?? ''}</span>
        <button type="button" onClick={copy}><Roll id={copied ? 'copied' : 'copy'}>{copied ? <><Check drawn /> {words.copied}</> : words.copy}</Roll></button>
      </header>
      <pre ref={pre} onScroll={look}>
        {fresh
          ? text.split('\n').map((line, at, all) => (
              <span key={at} className="kc-w">{at < all.length - 1 ? `${line}\n` : line}</span>
            ))
          : text}
      </pre>
    </div>
  );
}
