// devpod-link is the program in a devpod: it holds the person's short-lived
// access in memory, gives it to git, gh and aws, and masks it in what leaves.
package main

import (
	"os"

	"github.com/MelloB1989/karmax/fleet/internal/devpods/access/link"
)

func main() { os.Exit(link.Run(os.Args, os.Stdin, os.Stdout, os.Stderr)) }
