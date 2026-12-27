import type { Block } from '../types';

/** The answers that are arriving, between the patches and what is drawn. */
export class Live {
  private answers = new Map<string, { blocks: Block[]; done: boolean }>();
  private listeners = new Map<string, () => void>();
  /** Counts what became visible: the moon brightens with it. */
  beat = { current: 0 };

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
