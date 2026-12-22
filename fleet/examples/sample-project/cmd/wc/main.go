// Command wc prints lines, words and bytes of its files (or stdin), and with -top N the N most frequent words.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"example.com/wordcount/wordcount"
)

func main() {
	top := flag.Int("top", 0, "also print the N most frequent words")
	flag.Parse()
	if err := run(os.Stdout, flag.Args(), *top); err != nil {
		fmt.Fprintln(os.Stderr, "wc:", err)
		os.Exit(1)
	}
}

func run(out io.Writer, files []string, top int) error {
	var r io.Reader = os.Stdin
	name := "-"
	if len(files) > 0 {
		var rs []io.Reader
		for _, f := range files {
			fh, err := os.Open(f)
			if err != nil {
				return err
			}
			defer fh.Close()
			rs = append(rs, fh)
		}
		r, name = io.MultiReader(rs...), files[0]
		if len(files) > 1 {
			name = "total"
		}
	}
	s, err := wordcount.Count(r)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%7d %7d %7d %s\n", s.Lines, s.Words, s.Bytes, name)
	if top > 0 {
		for _, w := range s.Top(top) {
			fmt.Fprintf(out, "%7d %s\n", w.Count, w.Word)
		}
	}
	return nil
}
