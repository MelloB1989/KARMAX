// Command scan lists what a source tree turns on by itself, one per line: kind,
// key and place, separated by tabs. Given two trees it lists what the second
// adds. Nested Go modules are scanned too, each under its folder.
package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MelloB1989/karmax/internal/worktest"
)

func main() {
	if len(os.Args) != 2 && len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: scan <tree> [<newer tree>]")
		os.Exit(2)
	}
	found := scanModules(os.Args[1])
	if len(os.Args) == 3 {
		found = worktest.Added(found, scanModules(os.Args[2]))
	}
	for _, d := range found {
		fmt.Printf("%s\t%s\t%s\n", d.Kind, d.Key, d.Where)
	}
}

func scanModules(root string) []worktest.Default {
	mods := []string{"."}
	check(filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			switch e.Name() {
			case ".git", "testdata", "vendor", "node_modules", "third_party":
				return filepath.SkipDir
			}
			return nil
		}
		if rel, _ := filepath.Rel(root, filepath.Dir(p)); e.Name() == "go.mod" && rel != "." {
			mods = append(mods, rel)
		}
		return nil
	}))
	var out []worktest.Default
	for _, mod := range mods {
		found, err := worktest.Scan(filepath.Join(root, mod))
		check(err)
		for _, d := range found {
			if mod != "." {
				d.Key, d.Where = mod+": "+d.Key, filepath.Join(mod, d.Where)
			}
			out = append(out, d)
		}
	}
	return out
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "scan:", err)
		os.Exit(1)
	}
}
