---
name: go-cli
description: Use when changing cmd/wc in the wordcount sample - flag handling, output format and how its run() is tested.
---

# cmd/wc

- Flags are the standard `flag` package; keep `main` to flag parsing and exit codes.
- All behaviour is in `run(out io.Writer, files []string, ...)`; test it table-driven
  with a `bytes.Buffer` and files under `t.TempDir()`, never by running the binary.
- Columns are `%7d` each, then the name; keep POSIX `wc` order: lines, words, chars, bytes.
- Run `go vet ./...` and `go test -race ./...` before you report.
