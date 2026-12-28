import type { Block } from '../types';

/** The answers that are arriving, between the patches and what is drawn. */
export class Live {
  private answers = new Map<string, { blocks: Block[]; done: boolean }>();
  private listeners = new Map<string, () => void>();
  /** Counts what became visible: the moon brightens with it. */
  beat = { current: 0 };
  /** Answers whose words are not all on the page yet, though they may all be here. */
  private writing = new Set<string>();
  private hurry = new Set<string>();
  onWriting?: (on: boolean) => void;

  writes(id: string, on: boolean) {
    const before = this.writing.size;
    if (on) this.writing.add(id);
    else this.writing.delete(id);
    if (before === 0 || this.writing.size === 0) this.onWriting?.(this.writing.size > 0);
  }

  /** All that is here at once: somebody does not want to wait for it. */
  finish() {
    for (const id of this.writing) this.hurry.add(id);
  }

  hurries = (id: string) => this.hurry.delete(id);

  patch = (id: string, from: number, blocks: Block[], done: boolean) => {
    const old = this.answers.get(id)?.blocks ?? [];
    this.answers.set(id, { blocks: [...old.slice(0, from), ...blocks], done });
    this.listeners.get(id)?.();
  };

  get = (id: string) => this.answers.get(id);

  /** What an answer had when it was first given. */
  begin(id: string, blocks: Block[]) {
    if (!this.answers.has(id)) this.answers.set(id, { blocks, done: false });
  }

  listen(id: string, run: () => void) {
    this.listeners.set(id, run);
    return () => {
      if (this.listeners.get(id) === run) this.listeners.delete(id);
    };
  }
}
