import { describe, expect, test } from 'bun:test';

import { newNonce } from '../random';

describe('newNonce', () => {
  test('uses the secure source and refuses without one', () => {
    expect(newNonce({ getRandomValues: (a) => a.fill(7) })).toBe('07'.repeat(32));
    expect(newNonce({ uuidv4: () => '3f2504e0-4f89-41d3-9a0c-0305e82c3301' })).toHaveLength(64);
    let threw = false;
    try {
      newNonce({});
    } catch {
      threw = true;
    }
    expect(threw).toBe(true);
  });
});
