import type { CardItem, Item, WorkStep } from '@karmax/expo-chat';
import type { ChatState, Entry, QueuedMessage, Writer } from './types';

export type ItemOptions = {
  /** What a tool's use is called: "Reading the fee report". `input` is its JSON, cut when long. */
  step: (tool: string, input: string) => { label: string; detail?: string };
  /**
   * A fenced block that is more than text: ```` ```<lang> ````. What it becomes, or
   * nothing, and then it stays text.
   */
  card?: { lang: string; read: (json: string, id: string) => CardItem | undefined };
  /** What a card has become since it was read, by its id. */
  cards?: Record<string, Partial<CardItem>>;
  day: (at: number) => string;
  /** Whose name stands above a message; nothing for one's own. */
  author?: (by: Writer) => string | undefined;
};

const fence = (lang: string) => new RegExp(`(^|\\n)\`\`\`${lang}[ \\t]*(?=\\n|$)`);

/** The part of a text that is arriving which can be shown: up to a block that will be a card. */
export function readable(text: string, lang: string | undefined): string {
  if (!lang) return text;
  const at = text.search(fence(lang));
  if (at >= 0) return text.slice(0, at);
  // The fence itself may be on its way, letter by letter.
  const line = text.slice(text.lastIndexOf('\n') + 1);
  return line && `\`\`\`${lang}`.startsWith(line) ? text.slice(0, text.length - line.length) : text;
}

/**
 * What was said, as the items of the chat. An entry that did not change gives the same
 * object again, which is what makes a long conversation cheap.
 */
export class ItemMaker {
  private made = new WeakMap<Entry, Item[]>();
  private works = new Map<string, { key: string; item: Item }>();

  constructor(private options: ItemOptions) {}

  of(state: ChatState, options: ItemOptions = this.options): Item[] {
    this.options = options;
    const out: Item[] = [];
    const { queue = [] } = state;
    // What the fleet has not told yet comes after all that it says is waiting.
    const isLate = ({ role, sent }: Entry) => queue.length > 0 && role === 'user' && !!sent && sent !== 'sent';
    const entries = state.entries.filter((entry) => !isLate(entry));
    let day = '';
    for (let at = 0; at < entries.length; at++) {
      const entry = entries[at];
      if (!entry) continue;
      const today = options.day(entry.at);
      if (today !== day) {
        day = today;
        out.push(this.keep(`day-${entry.id}`, today, () => ({ kind: 'day', id: `day-${entry.id}`, text: today })));
      }
      if (entry.role === 'tool') {
        const run = [entry];
        while (entries[at + 1]?.role === 'tool') run.push(entries[++at] as Entry);
        out.push(this.work(run, entries[at + 1], state));
      } else out.push(...this.said(entry));
    }
    for (const one of queue) out.push(this.queued(one));
    for (const entry of state.entries) if (isLate(entry)) out.push(...this.said(entry));
    return out;
  }

  private work(run: Entry[], next: Entry | undefined, { status, connection }: ChatState): Item {
    const [first] = run as [Entry];
    const last = run[run.length - 1] as Entry;
    const over = next !== undefined || (status !== 'working' && status !== 'asking') || connection === 'gone';
    const id = `work-${first.id}`;
    const key = `${run.map(({ text, done }) => `${text.length}${done}`).join()}${over}${next?.at ?? ''}`;
    return this.keep(id, key, () => ({
      kind: 'work',
      id,
      since: first.at,
      ...(over ? { seconds: Math.max(1, Math.round(((next?.at ?? last.at) - first.at) / 1000)) } : {}),
      steps: run.map((entry, n): WorkStep => ({
        id: entry.id,
        ...this.options.step(entry.tool ?? '', entry.text),
        state: over || entry.done || n < run.length - 1 ? 'done' : 'running',
      })),
    }));
  }

  /** What waits for the session stands after what was said; why it waits, or did not go, is in `state.queue`. */
  private queued({ id, client, text, files, time, by, mine, state }: QueuedMessage): Item {
    const author = !mine && by && this.options.author?.(by);
    const at = Date.parse(time) || 0;
    const shown = { waiting: 'waiting', going: 'waiting', sent: 'sent' } as const;
    return this.keep(`queue-${id}`, `${state} ${author}`, () => ({
      kind: 'mine',
      id: client ?? id,
      text: text || (files ?? []).join(', '),
      at,
      state: state in shown ? shown[state as keyof typeof shown] : 'failed',
      ...(author ? { author } : {}),
    }));
  }

  private said(entry: Entry): Item[] {
    let items = this.made.get(entry);
    if (!items) this.made.set(entry, (items = this.make(entry)));
    const { cards } = this.options;
    return cards
      ? items.map((item) => {
          const change = item.kind === 'card' ? cards[item.id] : undefined;
          return change
            ? this.keep(item.id, JSON.stringify(change), () => ({ ...item, ...change }) as Item)
            : item;
        })
      : items;
  }

  private make(entry: Entry): Item[] {
    const { id, text, at, done, sent, files } = entry;
    if (entry.role === 'user') {
      const author = entry.by && this.options.author?.(entry.by);
      return [{ kind: 'mine', id, text, at, state: sent ?? 'sent', ...(files?.length ? { files } : {}), ...(author ? { author } : {}) }];
    }
    const { card } = this.options;
    // Its text goes to the chat piece by piece (`onText`); here too it would be there twice.
    if (!done) return [{ kind: 'answer', id, text: '', done, at }];
    if (!card) return [{ kind: 'answer', id, text, done, at }];

    const items: Item[] = [];
    // The first part keeps the id: it is the answer that has been streaming.
    const say = (part: string) => {
      const words = part.trim();
      if (words || items.length === 0)
        items.push({ kind: 'answer', id: items.length ? `${id}-${items.length}` : id, text: words, done, at });
    };
    const block = new RegExp(`(?:^|\\n)\`\`\`${card.lang}[ \\t]*\\n([\\s\\S]*?)\\n\`\`\`[ \\t]*(?=\\n|$)`, 'g');
    let from = 0;
    for (const found of text.matchAll(block)) {
      const made = card.read(found[1] ?? '', `${id}-card-${found.index}`);
      if (!made) continue;
      say(text.slice(from, found.index));
      items.push(made);
      from = found.index + found[0].length;
    }
    if (from === 0) say(text);
    else if (text.slice(from).trim()) say(text.slice(from));
    return items.filter((item, n) => item.kind !== 'answer' || item.text || (n === 0 && items.length === 1));
  }

  private keep(id: string, key: string, make: () => Item): Item {
    const old = this.works.get(id);
    if (old?.key === key) return old.item;
    const item = make();
    this.works.set(id, { key, item });
    return item;
  }
}
