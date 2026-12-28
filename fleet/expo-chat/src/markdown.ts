import type { Block, LinkResolver, ListEntry, Span, TextSpan } from './types';

/*
 * The one parser: markdown to blocks, for iOS, Android and the web. It knows what
 * agents write (headings, lists, tables, code, quotes, links), and no HTML.
 *
 * `open` says that the text is still arriving. Then a marker that is only half there
 * is held back or taken as finished, so that nobody ever sees a raw `**`.
 */

export type ParseOptions = { open?: boolean; resolveLink?: LinkResolver };

/** A block and the line it begins in, which is where a stream goes on from. */
type Placed = { block: Block; line: number };

const FENCE = /^ {0,3}(`{3,}|~{3,})\s*([^`]*)$/;
const HEADING = /^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const RULE = /^ {0,3}([-*_])(?:\s*\1){2,}\s*$/;
const ENTRY = /^(\s*)([-*+]|\d{1,9}[.)])(?:\s+(.*))?$/;
const QUOTE = /^ {0,3}>\s?(.*)$/;
const TABLE_RULE = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;
/** The last line, when all there is of it could become a marker. */
const HALF_LINE = /^\s*(#{1,6}|[-*+_]{1,3}|\d{1,9}[.)]?|`{1,3}\S*|~{1,3}\S*|>|\|.*|[-*+]\s+\[[ xX]?\]?|\d{1,9}[.)]\s+)\s*$/;

export function parse(text: string, options: ParseOptions = {}): Block[] {
  return blocksOf(text.replace(/\r\n?/g, '\n').split('\n'), options).map(({ block }) => block);
}

function blocksOf(lines: string[], options: ParseOptions): Placed[] {
  const out: Placed[] = [];
  const { open } = options;
  let end = lines.length;
  let at = 0;
  // The last line of a text that is arriving has no end yet.
  const tail = open ? lines[end - 1] : undefined;
  if (tail !== undefined && HALF_LINE.test(tail) && !insideFence(lines, end - 1)) end -= 1;
  // The head of a table is one only when its rule is there.
  if (open) {
    const last = lines[end - 1] === '' ? end - 2 : end - 1;
    const head = (line: string | undefined) => line?.trimStart().startsWith('|') ?? false;
    if (head(lines[last]) && !head(lines[last - 1]) && !insideFence(lines, last)) end = last;
  }

  const spans = (source: string, line: number) =>
    inline(source, { ...options, open: open && line >= end - 1 });

  while (at < end) {
    const line = lines[at] ?? '';
    const start = at;
    if (!line.trim()) {
      at += 1;
      continue;
    }

    const fence = FENCE.exec(line);
    if (fence) {
      const [, sign = '```', info = ''] = fence;
      const body: string[] = [];
      at += 1;
      while (at < lines.length && !closes(lines[at] ?? '', sign)) {
        body.push(lines[at] ?? '');
        at += 1;
      }
      // The closing fence may be arriving, sign by sign.
      if (at >= lines.length && open && /^\s*[`~]{1,2}$/.test(body[body.length - 1] ?? ''))
        body.pop();
      at += 1;
      const lang = info.trim().split(/\s+/)[0];
      out.push({
        line: start,
        block: { type: 'code', ...(lang ? { lang } : {}), text: body.join('\n').replace(/\n+$/, '') },
      });
      continue;
    }

    const heading = HEADING.exec(line);
    if (heading) {
      const level = Math.min(3, heading[1]?.length ?? 1) as 1 | 2 | 3;
      out.push({ line: start, block: { type: 'heading', level, spans: spans(heading[2] ?? '', at) } });
      at += 1;
      continue;
    }

    if (RULE.test(line)) {
      out.push({ line: start, block: { type: 'rule' } });
      at += 1;
      continue;
    }

    if (QUOTE.test(line)) {
      const inner: string[] = [];
      while (at < end) {
        const quoted = QUOTE.exec(lines[at] ?? '');
        // A line without its sign still belongs to the paragraph above it.
        if (!quoted && (!(lines[at] ?? '').trim() || begins(lines[at] ?? ''))) break;
        inner.push(quoted ? (quoted[1] ?? '') : (lines[at] ?? ''));
        at += 1;
      }
      const blocks = blocksOf(inner, { ...options, open: open && at >= end }).map((b) => b.block);
      out.push({ line: start, block: { type: 'quote', blocks } });
      continue;
    }

    if (ENTRY.test(line)) {
      const list = listAt(lines, at, end, spans);
      out.push({ line: start, block: list.block });
      at = list.next;
      continue;
    }

    if (isTable(lines, at, end)) {
      const align = cells(lines[at + 1] ?? '').map((cell) =>
        /^:.*:$/.test(cell) ? 'center' : cell.endsWith(':') ? 'right' : 'left',
      );
      const row = (index: number) => {
        const found = cells(lines[index] ?? '');
        return align.map((_, column) => spans(found[column] ?? '', index));
      };
      const head = row(at);
      at += 2;
      const rows: Span[][][] = [];
      while (at < end && (lines[at] ?? '').includes('|')) {
        rows.push(row(at));
        at += 1;
      }
      out.push({ line: start, block: { type: 'table', align, head, rows } });
      continue;
    }

    const words: string[] = [];
    while (at < end) {
      const next = lines[at] ?? '';
      if (!next.trim()) break;
      if (words.length > 0 && (begins(next) || isTable(lines, at, end))) break;
      // Two spaces at the end are a line of its own; everything else flows.
      words.push(/ {2,}$|\\$/.test(next) ? `${next.replace(/\\$/, '').trim()}\n` : `${next.trim()} `);
      at += 1;
    }
    const held = spans(words.join('').trimEnd(), at - 1);
    if (held.length > 0) out.push({ line: start, block: { type: 'text', spans: held } });
  }
  return out;
}

const closes = (line: string, sign: string) =>
  line.trim().length >= sign.length && line.trim().split('').every((c) => c === sign[0]);

function insideFence(lines: string[], until: number): boolean {
  let sign: string | undefined;
  for (let i = 0; i < until; i++) {
    const line = lines[i] ?? '';
    if (sign) {
      if (closes(line, sign)) sign = undefined;
    } else sign = FENCE.exec(line)?.[1];
  }
  return sign !== undefined;
}

/** Whether a line ends the paragraph above it. A number does so only as "1.". */
const begins = (line: string) =>
  FENCE.test(line) ||
  HEADING.test(line) ||
  RULE.test(line) ||
  QUOTE.test(line) ||
  /^\s*([-*+]|1[.)])\s+\S/.test(line);

const isTable = (lines: string[], at: number, end: number) =>
  at + 1 < end &&
  (lines[at] ?? '').includes('|') &&
  (lines[at + 1] ?? '').includes('-') &&
  TABLE_RULE.test(lines[at + 1] ?? '') &&
  cells(lines[at] ?? '').length === cells(lines[at + 1] ?? '').length;

function cells(line: string): string[] {
  const out: string[] = [];
  let cell = '';
  let code = false;
  for (let i = 0; i < line.length; i++) {
    const c = line[i] ?? '';
    if (c === '\\' && line[i + 1] === '|') {
      cell += '|';
      i += 1;
    } else if (c === '|' && !code) {
      out.push(cell.trim());
      cell = '';
    } else {
      if (c === '`') code = !code;
      cell += c;
    }
  }
  out.push(cell.trim());
  if (line.trimStart().startsWith('|')) out.shift();
  if (out.length > 1 && out[out.length - 1] === '') out.pop();
  return out;
}

function listAt(
  lines: string[],
  from: number,
  end: number,
  spans: (source: string, line: number) => Span[],
): { block: Block; next: number } {
  type Level = { indent: number; ordered: boolean; count: number };
  const levels: Level[] = [];
  const entries: { text: string; line: number; depth: number; marker: string; checked?: boolean }[] = [];
  const outer = ENTRY.exec(lines[from] ?? '');
  const ordered = /\d/.test(outer?.[2] ?? '');
  let at = from;
  while (at < end) {
    const line = lines[at] ?? '';
    if (!line.trim()) {
      // An empty line ends the list, unless it goes on behind it.
      const next = lines.slice(at, end).find((later) => later.trim());
      if (!next || !(ENTRY.test(next) || /^\s{2,}\S/.test(next)) || RULE.test(next)) break;
      at += 1;
      continue;
    }
    const entry = RULE.test(line) ? null : ENTRY.exec(line);
    if (entry) {
      const [, space = '', sign = '-', body = ''] = entry;
      const indent = space.replace(/\t/g, '    ').length;
      const numbered = /\d/.test(sign);
      while (levels.length > 1 && indent < (levels[levels.length - 1]?.indent ?? 0)) levels.pop();
      const top = levels[levels.length - 1];
      if (!top || indent > top.indent + 1) {
        levels.push({ indent, ordered: numbered, count: numbered ? parseInt(sign, 10) : 0 });
      } else if (top.ordered !== numbered) {
        // Another kind of list at the same place is another list.
        if (levels.length === 1) break;
        levels[levels.length - 1] = { indent, ordered: numbered, count: numbered ? parseInt(sign, 10) : 0 };
      } else top.count += 1;
      const level = levels[levels.length - 1];
      const task = /^\[([ xX])\]\s+(.*)$/.exec(body);
      entries.push({
        text: task ? (task[2] ?? '') : body,
        line: at,
        depth: levels.length - 1,
        marker: numbered ? `${level?.count ?? 1}.` : '•',
        ...(task ? { checked: task[1] !== ' ' } : {}),
      });
    } else {
      const last = entries[entries.length - 1];
      if (!last || FENCE.test(line) || HEADING.test(line) || RULE.test(line) || QUOTE.test(line)) break;
      // After an empty line only an indented one still belongs to the entry.
      const gap = !(lines[at - 1] ?? '').trim();
      if (gap && !/^\s{2,}/.test(line)) break;
      last.text += gap ? `\n${line.trim()}` : ` ${line.trim()}`;
      last.line = at;
    }
    at += 1;
  }
  const items: ListEntry[] = entries.map(({ text, line, ...entry }) => ({
    ...entry,
    spans: spans(text, line),
  }));
  return { block: { type: 'list', ordered, items }, next: at };
}

// ---------------------------------------------------------------------------- inline

type Style = Omit<TextSpan, 'text'>;

/** What nobody should open by a tap on a link in a chat. */
const UNSAFE = /^\s*(javascript|data|vbscript|file|content|intent|blob):/i;
const BARE = /^https?:\/\/[^\s<>"'`]+/i;

export function inline(source: string, options: ParseOptions = {}, style: Style = {}): Span[] {
  const out: Span[] = [];
  let plain = '';
  const push = (spans: Span[]) => {
    for (const span of spans) {
      const last = out[out.length - 1];
      if (last && 'text' in last && 'text' in span && sameStyle(last, span)) last.text += span.text;
      else out.push(span);
    }
  };
  const add = (text: string, more: Style = {}) => {
    if (text) push([{ text, ...style, ...more }]);
  };
  const flush = () => {
    add(plain);
    plain = '';
  };
  const link = (label: string, href: string) => {
    flush();
    const words = plainOf(inline(label));
    const chip = options.resolveLink?.(href, words);
    if (chip) out.push({ chip, href });
    else if (UNSAFE.test(href)) push(inline(label, options, style));
    else push(inline(label, { ...options, resolveLink: undefined }, { ...style, href }));
  };

  let i = 0;
  while (i < source.length) {
    const c = source[i] ?? '';
    const rest = source.slice(i);

    if (c === '\\' && /[\\`*_{}[\]()#+\-.!|~<>]/.test(source[i + 1] ?? '')) {
      plain += source[i + 1];
      i += 2;
      continue;
    }

    if (c === '`') {
      const sign = /^`+/.exec(rest)?.[0] ?? '`';
      const close = closing(source, i + sign.length, sign);
      if (close > 0 || options.open) {
        const code = source.slice(i + sign.length, close > 0 ? close : undefined);
        flush();
        add(/^ .*[^ ].* $/.test(code) ? code.slice(1, -1) : code.replace(/`+$/, ''), { code: true });
        i = close > 0 ? close + sign.length : source.length;
        continue;
      }
      plain += sign;
      i += sign.length;
      continue;
    }

    if (c === '[' || (c === '!' && source[i + 1] === '[')) {
      const from = c === '!' ? i + 1 : i;
      const label = bracket(source, from);
      if (label > 0 && source[label + 1] === '(') {
        const close = paren(source, label + 1);
        if (close > 0) {
          const href = source.slice(label + 2, close).trim().replace(/\s+["'(].*$/, '');
          link(source.slice(from + 1, label), href.replace(/^<|>$/g, ''));
          i = close + 1;
          continue;
        }
      }
      // Half a link: its words now, and that it is one a moment later.
      if (options.open && (label < 0 || (label > 0 && /^\]\([^\s]*$/.test(source.slice(label))))) {
        flush();
        push(inline(source.slice(from + 1, label > 0 ? label : undefined), options, style));
        i = source.length;
        continue;
      }
    }

    if (c === '<') {
      const auto = /^<((?:https?:\/\/|mailto:)[^\s<>]+)>/i.exec(rest);
      if (auto?.[1]) {
        link(auto[1].replace(/^mailto:/i, ''), auto[1]);
        i += auto[0].length;
        continue;
      }
      const br = /^<br\s*\/?>/i.exec(rest);
      if (br) {
        plain += '\n';
        i += br[0].length;
        continue;
      }
    }

    if ((c === 'h' || c === 'H') && !style.href && !/[\p{L}\p{N}]/u.test(source[i - 1] ?? '')) {
      const bare = BARE.exec(rest)?.[0];
      if (bare) {
        // The full stop belongs to the sentence, and so does a bracket it never opened.
        let url = bare.replace(/[.,;:!?*_]+$/, '');
        while (url.endsWith(')') && count(url, ')') > count(url, '(')) url = url.slice(0, -1);
        flush();
        const chip = options.resolveLink?.(url, url);
        if (chip) out.push({ chip, href: url });
        else add(url.replace(/^https?:\/\//i, ''), { href: url });
        i += url.length;
        continue;
      }
    }

    const sign = /^(\*\*\*|\*\*|\*|___|__|_|~~)/.exec(rest)?.[0];
    if (sign) {
      const inWord = sign[0] === '_' && /[\p{L}\p{N}]/u.test(source[i - 1] ?? '');
      const opens = !inWord && /\S/.test(source[i + sign.length] ?? '');
      const more: Style =
        sign === '~~'
          ? { strike: true }
          : { ...(sign.length !== 2 ? { italic: true } : {}), ...(sign.length > 1 ? { bold: true } : {}) };
      if (opens) {
        const close = closing(source, i + sign.length, sign);
        if (close > 0 || options.open) {
          flush();
          const inner = source.slice(i + sign.length, close > 0 ? close : undefined);
          push(inline(close > 0 ? inner : inner.replace(/[*_~]+$/, ''), options, { ...style, ...more }));
          i = close > 0 ? close + sign.length : source.length;
          continue;
        }
      } else if (options.open && i + sign.length === source.length) {
        i = source.length;
        continue;
      }
      plain += sign;
      i += sign.length;
      continue;
    }

    plain += c;
    i += 1;
  }
  flush();
  return out;
}

const count = (text: string, sign: string) => text.split(sign).length - 1;

const sameStyle = (a: TextSpan, b: TextSpan) =>
  a.bold === b.bold &&
  a.italic === b.italic &&
  a.code === b.code &&
  a.strike === b.strike &&
  a.href === b.href;

/** Where `sign` closes, or -1. Code goes before everything else. */
function closing(source: string, from: number, sign: string): number {
  const code = sign[0] === '`';
  for (let i = from; i < source.length; i++) {
    const c = source[i];
    if (!code && c === '\\') {
      i += 1;
      continue;
    }
    if (!code && c === '`') {
      const run = /^`+/.exec(source.slice(i))?.[0] ?? '`';
      const end = closing(source, i + run.length, run);
      if (end > 0) i = end + run.length - 1;
      continue;
    }
    if (c !== sign[0]) continue;
    let run = 1;
    while (source[i + run] === c) run += 1;
    const fits = code ? run === sign.length : run === sign.length || (run === 3 && sign.length < 3);
    const word = c === '_' && /[\p{L}\p{N}]/u.test(source[i + run] ?? '');
    if (fits && i > from - (code ? 1 : 0) && !word && (code || /\S/.test(source[i - 1] ?? '')))
      return code ? i : i + (run - sign.length);
    i += run - 1;
  }
  return -1;
}

function bracket(source: string, from: number): number {
  let depth = 0;
  for (let i = from; i < source.length; i++) {
    if (source[i] === '\\') i += 1;
    else if (source[i] === '[') depth += 1;
    else if (source[i] === ']' && --depth === 0) return i;
  }
  return -1;
}

function paren(source: string, from: number): number {
  let depth = 0;
  for (let i = from; i < source.length; i++) {
    if (source[i] === '(') depth += 1;
    else if (source[i] === ')' && --depth === 0) return i;
    else if (source[i] === '\n') return -1;
  }
  return -1;
}

// ---------------------------------------------------------------------------- plain text

const plainOf = (spans: Span[]) =>
  spans.map((span) => ('chip' in span ? span.chip.title : span.text)).join('');

/** Clean text, for copy, share and a screen reader: no signs, but its order. */
export function plainText(blocks: Block[]): string {
  return blocks
    .map((block): string => {
      switch (block.type) {
        case 'heading':
        case 'text':
          return plainOf(block.spans);
        case 'list':
          return block.items
            .map((item) => `${'  '.repeat(item.depth)}${item.marker} ${plainOf(item.spans)}`)
            .join('\n');
        case 'code':
          return block.text;
        case 'quote':
          return plainText(block.blocks);
        case 'table':
          return [block.head, ...block.rows].map((row) => row.map(plainOf).join('\t')).join('\n');
        case 'rule':
          return '';
      }
    })
    .filter(Boolean)
    .join('\n\n');
}

// ---------------------------------------------------------------------------- streaming

export type Tail = { from: number; blocks: Block[] };

/**
 * An answer that is arriving. Only what begins with the last open block is read again,
 * so the thousandth word costs as much as the tenth.
 */
export class MarkdownStream {
  text = '';
  blocks: Block[] = [];
  /** Where the last block begins in `text`; what is before it is final. */
  private at = 0;

  constructor(
    text = '',
    private resolveLink?: LinkResolver,
  ) {
    this.append(text);
  }

  /** `anew`: what had arrived is void, the text begins again. */
  append(delta: string, anew = false): Tail {
    if (anew) {
      this.text = '';
      this.at = 0;
      this.blocks = [];
    }
    this.text += delta;
    return this.read(true);
  }

  /** The whole of it is here. Text that is not what had arrived is read from the start. */
  finish(text = this.text): Tail {
    if (text !== this.text) {
      if (!text.startsWith(this.text.slice(0, this.at))) {
        this.at = 0;
        this.blocks = [];
      }
      this.text = text;
    }
    return this.read(false);
  }

  private read(open: boolean): Tail {
    const lines = this.text.slice(this.at).replace(/\r\n/g, '\n').split('\n');
    const found = blocksOf(lines, { open, resolveLink: this.resolveLink });
    // `at` is where the last known block begins, so that one is replaced.
    const from = Math.max(0, this.blocks.length - 1);
    const blocks = found.map(({ block }) => block);
    this.blocks = [...this.blocks.slice(0, from), ...blocks];
    const last = found[found.length - 1];
    if (last && !this.text.includes('\r'))
      this.at += lines.slice(0, last.line).reduce((sum, line) => sum + line.length + 1, 0);
    return { from, blocks };
  }
}
