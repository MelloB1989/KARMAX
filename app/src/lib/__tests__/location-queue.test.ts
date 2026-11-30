import { describe, expect, test } from 'bun:test';

import {
  DEFAULT_QUEUE_OPTIONS,
  LocationQueue,
  backoffMs,
  distanceM,
  shouldKeep,
  type LocationPoint,
  type QueueStorage,
} from '../location-queue';

const T0 = Date.parse('2026-01-01T09:00:00Z');
// ~111 m per 0.001° of latitude.
const pt = (minutes: number, northM: number): LocationPoint => ({
  lat: 12.9 + northM / 111_000,
  lon: 77.6,
  accuracy_m: 20,
  at: new Date(T0 + minutes * 60_000).toISOString(),
});

function memoryStorage(): QueueStorage & { data: string | null } {
  return {
    data: null,
    async load() {
      return this.data;
    },
    async save(json: string) {
      this.data = json;
    },
    async remove() {
      this.data = null;
    },
  };
}

const OWNER = 'device-a';

async function owned(storage: QueueStorage, opts = DEFAULT_QUEUE_OPTIONS): Promise<LocationQueue> {
  const q = new LocationQueue(storage, opts);
  await q.claim(OWNER);
  return q;
}

describe('shouldKeep', () => {
  const o = DEFAULT_QUEUE_OPTIONS;
  test('first fix is kept', () => expect(shouldKeep(null, pt(0, 0), o)).toBe(true));
  test('standing still keeps nothing, however long', () => expect(shouldKeep(pt(0, 0), pt(120, 20), o)).toBe(false));
  test('a significant move is kept after the minimum gap', () => {
    expect(shouldKeep(pt(0, 0), pt(3, 800), o)).toBe(true);
    expect(shouldKeep(pt(0, 0), pt(1, 800), o)).toBe(false); // inside minGap
  });
  test('slow movement: one point per interval', () => {
    expect(shouldKeep(pt(0, 0), pt(10, 120), o)).toBe(false);
    expect(shouldKeep(pt(0, 0), pt(15, 120), o)).toBe(true);
  });
  test('distance is sane', () => {
    const d = distanceM(pt(0, 0), pt(0, 1000));
    expect(d).toBeGreaterThan(990);
    expect(d).toBeLessThanOrEqual(1010);
  });
});

describe('LocationQueue', () => {
  test('batches, sends oldest first and empties on success', async () => {
    const q = await owned(memoryStorage(), { ...DEFAULT_QUEUE_OPTIONS, batchSize: 2 });
    await q.add([pt(0, 0), pt(3, 600), pt(6, 1200), pt(9, 1800), pt(10, 1810)]);
    const batches: LocationPoint[][] = [];
    const sent = await q.flush(OWNER, async (b) => {
      batches.push(b);
    });
    expect(sent).toBe(4); // the last fix was jitter inside minGap
    expect(batches.map((b) => b.length)).toEqual([2, 2]);
    expect(batches[0][0].at).toBe(pt(0, 0).at);
    const s = await q.snapshot();
    expect(s.pending).toHaveLength(0);
    expect(s.lastSentPoint?.at).toBe(pt(9, 1800).at);
  });

  test('keeps points and backs off when offline, then retries', async () => {
    const storage = memoryStorage();
    const q = await owned(storage, { ...DEFAULT_QUEUE_OPTIONS, batchSize: 2 });
    await q.add([pt(0, 0), pt(3, 600), pt(6, 1200)]);
    const now = new Date(T0 + 60 * 60_000);

    let calls = 0;
    const sent = await q.flush(
      OWNER,
      async () => {
        calls++;
        if (calls === 2) throw new Error('offline');
      },
      () => now,
    );
    expect(sent).toBe(2); // first batch got through, second did not
    let s = await q.snapshot();
    expect(s.pending).toHaveLength(1);
    expect(s.failures).toBe(1);
    expect(await q.dueForFlush(now)).toBe(false);
    expect(await q.dueForFlush(new Date(now.getTime() + backoffMs(1)))).toBe(true);

    // A fresh queue on the same storage (the app was killed) picks it up.
    const again = await owned(storage);
    expect(await again.flush(OWNER, async () => {})).toBe(1);
    s = await again.snapshot();
    expect(s.pending).toHaveLength(0);
    expect(s.failures).toBe(0);
  });

  test('caps what it holds offline, dropping the oldest', async () => {
    const q = await owned(memoryStorage(), { ...DEFAULT_QUEUE_OPTIONS, maxQueued: 3 });
    await q.add([0, 1, 2, 3, 4].map((i) => pt(i * 3, i * 600)));
    const s = await q.snapshot();
    expect(s.pending).toHaveLength(3);
    expect(s.pending[0].at).toBe(pt(6, 1200).at);
  });

  test('overlapping flushes send once', async () => {
    const q = await owned(memoryStorage());
    await q.add([pt(0, 0)]);
    let calls = 0;
    const send = async () => {
      calls++;
      await new Promise((r) => setTimeout(r, 5));
    };
    await Promise.all([q.flush(OWNER, send), q.flush(OWNER, send)]);
    expect(calls).toBe(1);
  });

  test('never sends points from an earlier pairing', async () => {
    const storage = memoryStorage();
    const q = await owned(storage);
    await q.add([pt(0, 0), pt(3, 600)]);
    const sent: LocationPoint[] = [];
    // Paired again, with a different daemon: the old points are dropped.
    expect(await q.flush('device-b', async (b) => void sent.push(...b))).toBe(0);
    expect(sent).toHaveLength(0);
    expect((await q.snapshot()).pending).toHaveLength(0);
    expect((await q.snapshot()).owner).toBe('device-b');
  });

  test('keeps nothing while unpaired, and clear deletes the file', async () => {
    const storage = memoryStorage();
    const unpaired = new LocationQueue(storage);
    expect(await unpaired.add([pt(0, 0)])).toBe(0);
    const q = await owned(storage);
    await q.add([pt(0, 0)]);
    expect(storage.data).not.toBeNull();
    await q.clear();
    expect(storage.data).toBeNull();
    expect((await q.snapshot()).pending).toHaveLength(0);
  });

  test('backoff grows and is capped', () => {
    expect(backoffMs(1)).toBe(60_000);
    expect(backoffMs(3)).toBe(4 * 60_000);
    expect(backoffMs(20)).toBe(30 * 60_000);
  });
});
