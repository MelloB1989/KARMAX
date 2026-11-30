// The slice of bun:test these unit tests use, so `tsc --noEmit` type-checks
// them without pulling Bun's globals into the React Native project.
declare module 'bun:test' {
  type Matchers = {
    toBe(expected: unknown): void;
    toEqual(expected: unknown): void;
    toBeNull(): void;
    toHaveLength(n: number): void;
    toBeGreaterThan(n: number): void;
    toBeLessThanOrEqual(n: number): void;
    toBeUndefined(): void;
    toMatchObject(expected: unknown): void;
    not: Matchers;
  };
  export function describe(name: string, fn: () => void): void;
  export function test(name: string, fn: () => void | Promise<void>): void;
  export function expect(actual: unknown): Matchers;
}
