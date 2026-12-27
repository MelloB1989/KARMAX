import { MarkdownStream, parse, plainText } from './markdown';
import type { AnswerItem, Block, Item, LinkResolver, NativeItem, NativeRow } from './types';

type Patch = (id: string, from: number, blocks: Block[], done: boolean) => Promise<void> | void;
type Open = {
  stream: MarkdownStream;
  /** What the view got first; while the answer is open its row stays this one. */
  first: NativeItem;
  /** The first block the view does not have as it is now. */
  dirty: number | undefined;
};

const later = (run: () => void) =>
  typeof requestAnimationFrame === 'function' ? requestAnimationFrame(run) : setTimeout(run, 16);

/**
 * Between the props of the chat and the side that draws: answers become blocks, an item
 * that did not change stays the same value, and text that streams in goes by patches,
 * at most one per frame. No React in here.
 */
export class Rows {
  private open = new Map<string, Open>();
  private known = new WeakMap<Item, NativeItem>();
  private json = new WeakMap<NativeItem, string>();
  private planned = false;
  private early = new Map<string, string>();

  constructor(
    private patch: Patch,
    private resolveLink?: LinkResolver,
  ) {}

  setResolver(resolveLink: LinkResolver | undefined) {
    if (resolveLink === this.resolveLink) return;
    this.resolveLink = resolveLink;
    this.known = new WeakMap();
  }

  of(items: Item[]): NativeItem[] {
    return items.map((item) => (item.kind === 'answer' ? this.answer(item) : item));
  }

  native(items: Item[]): NativeRow[] {
    return this.of(items).map((item) => {
      let json = this.json.get(item);
      if (json === undefined) this.json.set(item, (json = JSON.stringify(item)));
      return [item.id, json];
    });
  }

  append(id: string, delta: string, anew = false) {
    const open = this.open.get(id);
    // Text can be faster than React: it waits for its item.
    if (!open) {
      this.early.set(id, (anew ? '' : (this.early.get(id) ?? '')) + delta);
      return;
    }
    const { from } = open.stream.append(delta, anew);
    this.touch(open, from);
  }

  private answer(item: AnswerItem): NativeItem {
    const { text, ...rest } = item;
    const open = this.open.get(item.id);
    if (!item.done) {
      if (open) return open.first;
      const early = this.early.get(item.id) ?? '';
      this.early.delete(item.id);
      const stream = new MarkdownStream(text + early, this.resolveLink);
      const first: NativeItem = { ...rest, blocks: stream.blocks, plain: plainText(stream.blocks) };
      this.open.set(item.id, { stream, first, dirty: undefined });
      return first;
    }
    let whole = this.known.get(item);
    if (!whole) {
      this.early.delete(item.id);
      let blocks: Block[];
      if (open) {
        const { from } = open.stream.finish(text);
        blocks = open.stream.blocks;
        this.open.delete(item.id);
        void this.patch(item.id, Math.min(from, open.dirty ?? from), blocks.slice(Math.min(from, open.dirty ?? from)), true);
      } else blocks = parse(text, { resolveLink: this.resolveLink });
      whole = { ...rest, blocks, plain: plainText(blocks) };
      this.known.set(item, whole);
    }
    return whole;
  }

  private touch(open: Open, from: number) {
    open.dirty = Math.min(open.dirty ?? from, from);
    if (this.planned) return;
    this.planned = true;
    later(() => this.flush());
  }

  private flush() {
    this.planned = false;
    for (const [id, open] of this.open) {
      if (open.dirty === undefined) continue;
      const from = open.dirty;
      open.dirty = undefined;
      const sent = this.patch(id, from, open.stream.blocks.slice(from), false);
      // The view was not there yet: the next frame brings it again.
      sent?.catch(() => this.open.get(id) === open && this.touch(open, from));
    }
  }
}
