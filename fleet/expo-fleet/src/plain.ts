/** Markdown as plain words, for one line of a list. Names such as `max_open_files` stay whole. */
export const plainWords = (markdown: string): string =>
  markdown
    .replace(/^\s*(`{3,}|~{3,}).*$/gm, '')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/^\s*(#{1,6}|>|[-*+]|\d+\.)\s+/gm, '')
    .replace(/(\*\*|__|~~)(?=\S)(.*?\S)\1/g, '$2')
    .replace(/(^|[^\w*])([*_])(?=\S)([^*_]*\S)\2(?![\w*])/g, '$1$3')
    .replace(/`/g, '')
    .replace(/\s+/g, ' ')
    .trim();
