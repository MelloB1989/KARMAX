import type { Block, Span } from '../types';

/*
 * The rhythm of the arriving text. A model sends in gusts; a reader wants a steady
 * hand. So the words that are there are let out at a pace that follows how many wait.
 */

const WORD = /\s*\S+\s*/g;

export const wordsOf = (text: string): string[] => text.match(WORD) ?? (text ? [text] : []);

const spanSize = (span: Span) => ('chip' in span ? 1 : wordsOf(span.text).length);
const spansSize = (spans: Span[]) => spans.reduce((sum, span) => sum + spanSize(span), 0);

const sizes = new WeakMap<Block, number>();

/** How many beats a block takes: a word, a line of code, a row of a table. */
export function sizeOf(block: Block): number {
  let size = sizes.get(block);
  if (size === undefined) sizes.set(block, (size = Math.max(1, measure(block))));
  return size;
}

function measure(block: Block): number {
  switch (block.type) {
    case 'heading':
    case 'text':
      return spansSize(block.spans);
    case 'list':
      return block.items.reduce((sum, item) => sum + Math.max(1, spansSize(item.spans)), 0);
    case 'code':
      return block.text.split('\n').length * 2;
    case 'quote':
      return block.blocks.reduce((sum, inner) => sum + sizeOf(inner), 0);
    case 'table':
      return (block.rows.length + 1) * 3;
    case 'rule':
      return 1;
  }
}

function cutSpans(spans: Span[], beats: number): Span[] {
  const out: Span[] = [];
  let left = beats;
  for (const span of spans) {
    if (left <= 0) break;
    const size = spanSize(span);
    if (size <= left || 'chip' in span) out.push(span);
    else out.push({ ...span, text: wordsOf(span.text).slice(0, left).join('') });
    left -= size;
  }
  return out;
}

/** The first `beats` of a block. */
export function cut(block: Block, beats: number): Block {
  if (beats >= sizeOf(block)) return block;
  switch (block.type) {
    case 'heading':
    case 'text':
      return { ...block, spans: cutSpans(block.spans, beats) };
    case 'list': {
      const items = [];
      let left = beats;
      for (const item of block.items) {
        if (left <= 0) break;
        items.push({ ...item, spans: cutSpans(item.spans, left) });
        left -= Math.max(1, spansSize(item.spans));
      }
      return { ...block, items };
    }
    case 'code':
      return { ...block, text: block.text.split('\n').slice(0, Math.ceil(beats / 2)).join('\n') };
    case 'quote': {
      const blocks = [];
      let left = beats;
      for (const inner of block.blocks) {
        if (left <= 0) break;
        blocks.push(cut(inner, left));
        left -= sizeOf(inner);
      }
      return { ...block, blocks };
    }
    case 'table':
      return { ...block, rows: block.rows.slice(0, Math.max(0, Math.ceil(beats / 3) - 1)) };
    case 'rule':
      return block;
  }
}

/** Words per second: calm while little waits, and never further behind than this. */
const CALM = 22;
const BEHIND_S = 0.45;
/** So many words at once are not a gust any more: somebody has thought, and says it all. */
const BURST = 60;
const LONGEST_S = 3.5;

/** The time in which that much is written: a page in two seconds, a book in three and a half. */
const spread = (waiting: number) => Math.min(LONGEST_S, 0.6 + waiting * 0.005);

/**
 * How fast an answer is let out. Small pieces are caught up with at once. A burst flows at
 * one even pace until it is out, and what comes meanwhile flows with it: the end of the
 * text arriving does not hurry its beginning.
 */
export class Pace {
  private left = 0;
  private even = 0;

  /** Beats that are due after `dt` seconds, when `waiting` are not shown yet. */
  due(waiting: number, dt: number): number {
    if (waiting - this.left >= BURST) this.even = Math.max(this.even, waiting / spread(waiting));
    const speed = this.even ? Math.max(this.even, waiting / LONGEST_S) : Math.max(CALM, waiting / BEHIND_S);
    const out = Math.min(waiting, speed * dt);
    this.left = waiting - out;
    if (this.left <= 0) this.even = 0;
    return out;
  }
}
