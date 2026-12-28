import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mergeTheme } from './theme';
import { themes } from './themes';

test('the picture of the moon goes through the theme, beside the colours', () => {
  const theme = mergeTheme({ moon: { picture: 7 }, light: { moon: { veil: 0.16 } } });
  assert.deepEqual(theme.moon, { picture: 7 });
  assert.equal(theme.light.moon.veil, 0.16);
  assert.equal(theme.light.moon.night, mergeTheme().light.moon.night);
  assert.equal(theme.dark.moon.veil, undefined);
});

test('without a picture there is none', () => assert.deepEqual(mergeTheme({ scheme: 'dark' }).moon, {}));

/** What WCAG calls the contrast of two colours "#RRGGBB". */
function contrast(a: string, b: string): number {
  const light = (colour: string) => {
    const [r = 0, g = 0, b = 0] = [1, 3, 5]
      .map((at) => parseInt(colour.slice(at, at + 2), 16) / 255)
      .map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const [low = 0, high = 0] = [light(a), light(b)].sort((x, y) => x - y);
  return (high + 0.05) / (low + 0.05);
}

test("another person's bubble is read in every theme, and is not one's own", () => {
  for (const { name, theme } of [{ name: 'standard', theme: undefined }, ...Object.values(themes)]) {
    for (const way of ['light', 'dark'] as const) {
      const { text, surface, mine, background } = mergeTheme(theme)[way];
      const say = `${name} ${way}`;
      assert.ok(contrast(String(text), String(surface)) >= 7, say);
      assert.ok(!mine.includes(surface), say);
      assert.notEqual(surface, background, say);
    }
  }
});
