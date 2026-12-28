/** An answer that took longer than this says less about the server's clock than a quicker one before it. */
const QUICK_MS = 5_000;
/** The header counts in whole seconds, and an answer is a moment on its way. */
const SAME_MS = 2_000;

/**
 * How far the server's clock is ahead of the phone's, from the `Date` of its answers. The two can
 * be minutes apart, so a time of the one is never held against a time of the other without it.
 */
export class ServerClock {
  /** Milliseconds, below 0 when it is behind; undefined until an answer has told it. */
  ahead: number | undefined;
  private took = Infinity;

  /** An answer that was asked for at `asked` and came at `got`, by the phone's clock. True: `ahead` is another now. */
  hear(headers: { get(name: string): string | null } | undefined, asked: number, got = Date.now()): boolean {
    const date = Date.parse(headers?.get('date') ?? '');
    const took = got - asked;
    if (!Number.isFinite(date) || took < 0 || took > Math.max(QUICK_MS, this.took)) return false;
    this.took = took;
    // It was written at some moment between the two.
    const ahead = date - (asked + got) / 2;
    if (this.ahead !== undefined && Math.abs(ahead - this.ahead) <= SAME_MS) return false;
    this.ahead = ahead;
    return true;
  }
}
