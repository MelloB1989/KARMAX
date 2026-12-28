/** How many lines of a person's message stay, when the host does not say. */
export const PROMPT_LINES = 10;
/** Fewer hidden lines than this are not worth a tap. */
const LEAST = 4;

/** From how many lines on a message is cut that keeps `lines` of them; 0 cuts none. */
export const foldsFrom = (lines: number): number => (lines > 0 ? lines + LEAST : Infinity);

/**
 * The beginning of a person's message, enough to see whether it is cut: a pasted log is
 * never put on the page as a whole to find out that it is long. The same text when
 * nothing is left out. `most` is more letters than so many lines can hold.
 */
export function headOf(text: string, lines: number, most = 4000): string {
  if (lines <= 0) return text;
  let end = -1;
  for (let line = foldsFrom(lines); line >= 0 && end < most; line--) {
    const next = text.indexOf('\n', end + 1);
    if (next < 0) {
      end = text.length;
      break;
    }
    end = next;
  }
  end = Math.min(end, most);
  if (end >= text.length) return text;
  // No letter is cut in two.
  const code = text.charCodeAt(end - 1);
  return text.slice(0, code >= 0xd800 && code < 0xdc00 ? end - 1 : end);
}
