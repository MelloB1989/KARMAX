# Counting

`wordcount.Count` reads its input once and fills `Stats`:

- `Lines`: newline characters, as POSIX `wc -l` counts them.
- `Words`: runs of letters, digits and apostrophes.
- `Bytes`: bytes read.
- `Chars`: runes read (new); invalid UTF-8 counts one rune per bad byte.

`cmd/wc` prints the columns lines, words, chars, bytes in that order, each
`%7d`, then the name (`-` for stdin, `total` for several files). With none
of `-l -w -m -c` it prints lines, words and bytes, as now; with any, only
those columns. A missing file is an error naming it, exit status 1.
