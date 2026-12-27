/** The line under a table's head. The fleet sends the last words as one line, cut at the end. */
const UNDER_HEAD = /\|[ \t]*:?-+:?[ \t]*(?:\|[ \t|:-]*|…?$)/g;

/** A table that stands in one line with the words around it: commas between its cells. */
function tableInLine(text: string): string {
  if (text.includes('\n') || text.search(UNDER_HEAD) < 0) return text;
  return text
    .replace(UNDER_HEAD, '|')
    .replace(/(^|[.!?:;,])?\s*(?:(?<!\\)\|\s*)+/g, (_pipes, before?: string) =>
      before === undefined ? ', ' : before && `${before} `,
    )
    .replace(/^, |, $/g, '')
    .replace(/\\\|/g, '|');
}

/** Markdown as plain words, for one line of a list. Names such as `max_open_files` stay whole. */
export const plainWords = (markdown: string): string =>
  tableInLine(markdown.trim())
    // The line under the head of a table, and then its rows: the cells with commas between them.
    .replace(/^[ \t|:-]*-[ \t|:-]*$/gm, (line) => (line.includes('|') ? '' : line))
    .replace(/^[ \t]*\|(.*?)\|?[ \t]*$/gm, (_row, cells: string) =>
      cells
        .split(/(?<!\\)\|/)
        .map((cell) => cell.replace(/\\\|/g, '|').trim())
        .filter(Boolean)
        .join(', '),
    )
    .replace(/^\s*(`{3,}|~{3,}).*$/gm, '')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/^\s*(#{1,6}|>|[-*+]|\d+\.)\s+/gm, '')
    .replace(/(\*\*|__|~~)(?=\S)(.*?\S)\1/g, '$2')
    .replace(/(^|[^\w*])([*_])(?=\S)([^*_]*\S)\2(?![\w*])/g, '$1$3')
    .replace(/`/g, '')
    .replace(/\s+/g, ' ')
    .trim();
