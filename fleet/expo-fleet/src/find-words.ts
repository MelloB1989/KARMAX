/** Without accents and capitals, so that "resume" finds "Résumé". */
const fold = (text: string) =>
  text
    .normalize('NFD')
    .replace(/[\u0300-\u036f]/g, '')
    .toLowerCase();

export const wordsOf = (query: string): string[] => fold(query).split(/\s+/).filter(Boolean);

/** Whether every word is somewhere in these texts. */
export function hasWords(texts: readonly (string | undefined)[], words: readonly string[]): boolean {
  const all = fold(texts.filter(Boolean).join('\n'));
  return words.every((word) => all.includes(word));
}

/** A long text cut around the first of the words that is in it, so that a short row shows it. */
export function around(text: string, words: readonly string[], length = 90): string {
  const plain = fold(text);
  const at = Math.min(...words.map((word) => plain.indexOf(word)).filter((found) => found >= 0));
  if (text.length <= length || !Number.isFinite(at) || at < length / 2) return text;
  return `… ${text.slice(text.lastIndexOf(' ', at - length / 4) + 1)}`;
}

/** The text in pieces, the found words marked. Accents and capitals do not matter. */
export function markWords(text: string, words: readonly string[]): { text: string; hit: boolean }[] {
  // One letter can fold to none or to several, so every folded letter knows where it came from.
  const letters = [...text];
  const from: number[] = [];
  let folded = '';
  letters.forEach((letter, index) => {
    for (const unit of fold(letter)) {
      folded += unit;
      for (let part = 0; part < unit.length; part += 1) from.push(index);
    }
  });
  const hit = letters.map(() => false);
  for (const word of words) {
    if (!word) continue;
    for (let at = folded.indexOf(word); at >= 0; at = folded.indexOf(word, at + word.length)) {
      for (let unit = at; unit < at + word.length; unit += 1) hit[from[unit] ?? 0] = true;
    }
  }
  const pieces: { text: string; hit: boolean }[] = [];
  letters.forEach((letter, index) => {
    const last = pieces.at(-1);
    if (last && last.hit === hit[index]) last.text += letter;
    else pieces.push({ text: letter, hit: hit[index] ?? false });
  });
  return pieces;
}
