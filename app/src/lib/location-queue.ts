// The location queue: which fixes are worth keeping, and getting them to the
// daemon in batches, surviving a phone that is offline for hours. Pure (no
// React Native imports): storage and sending are injected, so `bun test`
// can drive it. src/lib/location.ts wires it to expo-location.

export type LocationPoint = {
  lat: number;
  lon: number;
  accuracy_m: number;
  at: string; // ISO 8601, when the fix was taken
};

export type QueueOptions = {
  // At least one point every intervalMin minutes while moving (default 15).
  intervalMin: number;
  // A move this far from the last kept point is significant: kept at once,
  // subject only to minGapMs (default 500 m).
  significantM: number;
  // Below this the phone is taken to be standing still and nothing is kept,
  // whatever the time (default 50 m — GPS jitter indoors).
  stillM: number;
  // Never two kept points closer together in time than this (default 2 min):
  // driving would otherwise keep one every few seconds.
  minGapMs: number;
  // Most points held while offline; the oldest go first (default 1000,
  // about ten days of a point every 15 minutes).
  maxQueued: number;
  // Points per POST (default 100).
  batchSize: number;
};

export const DEFAULT_QUEUE_OPTIONS: QueueOptions = {
  intervalMin: 15,
  significantM: 500,
  stillM: 50,
  minGapMs: 2 * 60_000,
  maxQueued: 1000,
  batchSize: 100,
};

export type QueueState = {
  // owner is the pairing (device id) the points were gathered under. They
  // are only ever sent to that pairing: a phone unpaired and paired again,
  // perhaps with a different daemon, starts from nothing.
  owner: string | null;
  pending: LocationPoint[];
  lastKept: LocationPoint | null;
  lastSentAt: string | null; // when a batch last reached the daemon
  lastSentPoint: LocationPoint | null;
  failures: number; // consecutive failed flushes, for backoff
  nextAttemptAt: string | null;
};

// emptyState is a fresh state. A function, not a shared constant: spreading
// one constant would hand every queue the same pending array.
export function emptyState(owner: string | null = null): QueueState {
  return {
    owner,
    pending: [],
    lastKept: null,
    lastSentAt: null,
    lastSentPoint: null,
    failures: 0,
    nextAttemptAt: null,
  };
}

export type QueueStorage = {
  load(): Promise<string | null>;
  save(json: string): Promise<void>;
  remove(): Promise<void>;
};

// distanceM is the great-circle distance between two points in metres.
export function distanceM(a: { lat: number; lon: number }, b: { lat: number; lon: number }): number {
  const R = 6_371_000;
  const rad = (d: number) => (d * Math.PI) / 180;
  const dLat = rad(b.lat - a.lat);
  const dLon = rad(b.lon - a.lon);
  const h = Math.sin(dLat / 2) ** 2 + Math.cos(rad(a.lat)) * Math.cos(rad(b.lat)) * Math.sin(dLon / 2) ** 2;
  return 2 * R * Math.asin(Math.min(1, Math.sqrt(h)));
}

// shouldKeep decides whether a new fix is worth sending, given the last one
// kept: the first fix always; then a significant move; then, while moving
// at all, one every intervalMin minutes. Never two within minGapMs, and
// nothing while standing still.
export function shouldKeep(prev: LocationPoint | null, next: LocationPoint, o: QueueOptions): boolean {
  if (!prev) return true;
  const elapsed = Date.parse(next.at) - Date.parse(prev.at);
  if (!(elapsed >= o.minGapMs)) return false; // also drops out-of-order fixes
  const moved = distanceM(prev, next);
  if (moved >= o.significantM) return true;
  return moved >= o.stillM && elapsed >= o.intervalMin * 60_000;
}

// backoffMs after n consecutive failures: 1, 2, 4 … minutes, at most 30.
export function backoffMs(failures: number): number {
  return Math.min(30, 2 ** Math.max(0, failures - 1)) * 60_000;
}

export class LocationQueue {
  private state: QueueState = emptyState();
  private loaded = false;
  private flushing: Promise<number> | null = null;

  constructor(
    private storage: QueueStorage,
    private opts: QueueOptions = DEFAULT_QUEUE_OPTIONS,
  ) {}

  setOptions(opts: Partial<QueueOptions>) {
    this.opts = { ...this.opts, ...opts };
  }

  async snapshot(): Promise<QueueState> {
    await this.load();
    return { ...this.state, pending: [...this.state.pending] };
  }

  // claim makes owner the pairing the queue belongs to. Anything gathered
  // under another pairing is dropped, never sent. Returns points dropped.
  async claim(owner: string): Promise<number> {
    await this.load();
    if (this.state.owner === owner) return 0;
    const dropped = this.state.pending.length;
    this.state = emptyState(owner);
    await this.save();
    return dropped;
  }

  // clear forgets everything and deletes the file: on unpair or revoke.
  async clear(): Promise<void> {
    this.state = emptyState();
    this.loaded = true;
    try {
      await this.storage.remove();
    } catch {
      // nothing stored
    }
  }

  // add filters fixes through shouldKeep and queues the kept ones; returns
  // how many were kept. Without an owner (not paired) nothing is kept.
  async add(points: LocationPoint[]): Promise<number> {
    await this.load();
    if (!this.state.owner) return 0;
    const sorted = [...points].sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
    let kept = 0;
    for (const p of sorted) {
      if (!isValid(p) || !shouldKeep(this.state.lastKept, p, this.opts)) continue;
      this.state.pending.push(p);
      this.state.lastKept = p;
      kept++;
    }
    const over = this.state.pending.length - this.opts.maxQueued;
    if (over > 0) this.state.pending.splice(0, over);
    if (kept) await this.save();
    return kept;
  }

  // dueForFlush: something is queued and any backoff has passed.
  async dueForFlush(now = new Date()): Promise<boolean> {
    await this.load();
    if (!this.state.pending.length) return false;
    const next = this.state.nextAttemptAt;
    return !next || Date.parse(next) <= now.getTime();
  }

  // flush sends what is queued, oldest first, one batch at a time. A batch
  // leaves the queue only once the daemon accepted it; a failure keeps it
  // and everything after it, and backs off. Returns the points sent. Two
  // overlapping calls (foreground and a background wake) share one run.
  flush(
    owner: string,
    send: (batch: LocationPoint[]) => Promise<void>,
    now: () => Date = () => new Date(),
  ): Promise<number> {
    if (!this.flushing) {
      this.flushing = this.runFlush(owner, send, now).finally(() => {
        this.flushing = null;
      });
    }
    return this.flushing;
  }

  private async runFlush(
    owner: string,
    send: (batch: LocationPoint[]) => Promise<void>,
    now: () => Date,
  ): Promise<number> {
    await this.load();
    // Points from another pairing never go out.
    if (this.state.owner !== owner) {
      await this.claim(owner);
      return 0;
    }
    let sent = 0;
    while (this.state.pending.length) {
      const batch = this.state.pending.slice(0, this.opts.batchSize);
      try {
        await send(batch);
      } catch {
        this.state.failures += 1;
        this.state.nextAttemptAt = new Date(now().getTime() + backoffMs(this.state.failures)).toISOString();
        await this.save();
        return sent;
      }
      this.state.pending.splice(0, batch.length);
      this.state.failures = 0;
      this.state.nextAttemptAt = null;
      this.state.lastSentAt = now().toISOString();
      this.state.lastSentPoint = batch[batch.length - 1];
      sent += batch.length;
      await this.save();
    }
    return sent;
  }

  private async load() {
    if (this.loaded) return;
    this.loaded = true;
    try {
      const raw = await this.storage.load();
      if (raw) this.state = { ...emptyState(), ...(JSON.parse(raw) as Partial<QueueState>) };
    } catch {
      this.state = emptyState();
    }
  }

  private async save() {
    try {
      await this.storage.save(JSON.stringify(this.state));
    } catch {
      // Storage full or unavailable: the queue still works from memory
      // for as long as this JS context lives.
    }
  }
}

function isValid(p: LocationPoint): boolean {
  return (
    Number.isFinite(p.lat) &&
    Number.isFinite(p.lon) &&
    Math.abs(p.lat) <= 90 &&
    Math.abs(p.lon) <= 180 &&
    !Number.isNaN(Date.parse(p.at))
  );
}
