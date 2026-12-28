// Command fleet-check runs the fleet's checks on a change where fleetd does not: in a repository's own CI.
//
//	fleet-check tests [--base origin/main] [--head HEAD]
//
// It exits 1 when the change fails, 2 when it could not tell.
package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/check"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// git runs git here through safegit: the change checked may come from anyone, and so may the repository's config. A
// repository whose own config names a program is refused, not run.
func git(ctx context.Context, args ...string) (string, error) {
	c, err := safegit.Command(ctx, ".", nil, args...)
	if err != nil {
		return "", err
	}
	var out, errs bytes.Buffer
	c.Stdout, c.Stderr = &out, &errs
	if err := c.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errs.String()))
	}
	return out.String(), nil
}

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	fs := flag.NewFlagSet("fleet-check tests", flag.ContinueOnError)
	base := fs.String("base", "origin/main", "the branch the change is for")
	head := fs.String("head", "HEAD", "the change's last commit")
	if len(args) == 0 || args[0] != "tests" {
		fmt.Fprintln(os.Stderr, "usage: fleet-check tests [--base origin/main] [--head HEAD]")
		return 2
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	ctx := context.Background()
	files, err := check.Changed(ctx, git, *base, *head)
	var bad []string
	if err == nil {
		bad, err = check.Tests(ctx, git, *base, *head, files)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "fleet-check:", err)
		return 2
	}
	for _, b := range bad {
		fmt.Println("RED:", b)
	}
	if len(bad) > 0 {
		return 1
	}
	fmt.Printf("OK: %d files changed\n", len(files))
	return 0
}
