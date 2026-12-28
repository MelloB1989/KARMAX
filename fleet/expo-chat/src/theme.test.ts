import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mergeTheme } from './theme';

test('the picture of the moon goes through the theme, beside the colours', () => {
  const theme = mergeTheme({ moon: { picture: 7 }, light: { moon: { veil: 0.16 } } });
  assert.deepEqual(theme.moon, { picture: 7 });
  assert.equal(theme.light.moon.veil, 0.16);
  assert.equal(theme.light.moon.night, mergeTheme().light.moon.night);
  assert.equal(theme.dark.moon.veil, undefined);
});

test('without a picture there is none', () => assert.deepEqual(mergeTheme({ scheme: 'dark' }).moon, {}));
