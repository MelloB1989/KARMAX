package safegit

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// inContainer are the files whose shell scripts run in an agent's container,
// where git is the agent's own.
var inContainer = []string{"internal/agent/agent.go", "internal/daemon/snapshots.go", "internal/cleanup/container.go",
	"internal/mirror/container.go", "internal/daemon/packscript.go"}

// inDevpod runs in a devpod alone (cmd/devpod-link), and starts no git: "git" is
// a command of its own there, for git's credential helper.
const inDevpod = "internal/devpods/access/link/commands.go"

// gitNames are the identifiers taken to hold git's path.
var gitNames = regexp.MustCompile(`(?i)^git(path|bin)?$`)

// shellGit is a shell line that runs git: at its start, or after $( | & ; {.
var shellGit = regexp.MustCompile(`(^|\n)[ \t]*git[ \t]|(\$\(|[|&;{])[ \t]*git[ \t]`)

// TestNoGitOutsideSafegit is a lint: git is started only through safegit,
// and no host-side shell string runs git.
func TestNoGitOutsideSafegit(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		// Pinned upstream code (the caveman engine), run only in agent containers.
		if err == nil && d.IsDir() && p == filepath.Join(root, "third_party") {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if filepath.Dir(rel) == filepath.Join("internal", "safegit") || filepath.ToSlash(rel) == inDevpod {
			return nil
		}
		for _, f := range lintGit(t, p, !slices.Contains(inContainer, filepath.ToSlash(rel))) {
			t.Errorf("%s:%s", rel, f)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// lintGit is each place in a file that starts git some other way than
// through safegit; scripts too when shell.
func lintGit(t *testing.T, path string, shell bool) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{} // the file's string constants, by name
	ast.Inspect(file, func(n ast.Node) bool {
		if g, ok := n.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, s := range g.Specs {
				vs := s.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if v, ok := stringOf(vs.Values[i], consts); ok {
							consts[name.Name] = v
						}
					}
				}
			}
		}
		return true
	})
	isGit := func(e ast.Expr) bool {
		if id, ok := e.(*ast.Ident); ok && gitNames.MatchString(id.Name) {
			return true
		}
		v, ok := stringOf(e, consts)
		return ok && v == "git"
	}
	var found []string
	say := func(n ast.Node, what string) {
		found = append(found, strconv.Itoa(fset.Position(n.Pos()).Line)+": "+what)
	}
	// scripts are the string literals a shell runs: those after sh -c or
	// bash -c, and every one of more than a line.
	scripts := map[ast.Expr]bool{}
	shellArgs := func(args []ast.Expr) {
		for i := 0; i+2 < len(args); i++ {
			sh, _ := stringOf(args[i], consts)
			c, _ := stringOf(args[i+1], consts)
			if c == "-c" && slices.Contains([]string{"sh", "bash", "/bin/sh", "/bin/bash"}, sh) {
				scripts[args[i+2]] = true
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			shellArgs(n.Args)
		case *ast.CompositeLit:
			shellArgs(n.Elts)
		}
		return true
	})
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "exec" {
				return true
			}
			at := map[string]int{"Command": 0, "CommandContext": 1}
			if i, ok := at[sel.Sel.Name]; ok && len(n.Args) > i && isGit(n.Args[i]) {
				say(n, "exec."+sel.Sel.Name+" runs git without safegit")
			}
		case *ast.CompositeLit:
			if len(n.Elts) > 0 && isGit(n.Elts[0]) {
				if _, ok := n.Type.(*ast.ArrayType); ok {
					say(n, "an argv that starts with git")
				}
			}
		case *ast.BasicLit:
			v, err := strconv.Unquote(n.Value)
			if shell && n.Kind == token.STRING && err == nil && (scripts[n] || strings.Contains(v, "\n")) && shellGit.MatchString(v) {
				say(n, "a shell string that runs git on fleetd's host")
			}
		}
		return true
	})
	return found
}

// stringOf is e's value when it is a string literal, a constant of consts,
// or a + of them.
func stringOf(e ast.Expr, consts map[string]string) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(e.Value)
		return v, err == nil
	case *ast.Ident:
		v, ok := consts[e.Name]
		return v, ok
	case *ast.ParenExpr:
		return stringOf(e.X, consts)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		a, ok1 := stringOf(e.X, consts)
		b, ok2 := stringOf(e.Y, consts)
		return a + b, ok1 && ok2
	}
	return "", false
}

func TestTheLintFindsGit(t *testing.T) {
	src := `package x

import (
	"fmt"
	"os/exec"
)

const gitBin = "git"
const name = "g" + "it"
const script = "set -e\n  git status\n"

func f(gitPath string) {
	exec.Command("git", "status")
	exec.CommandContext(nil, name, "log")
	exec.Command(gitPath)
	exec.Command(gitBin)
	_ = []string{"git", "-C", "."}
	exec.Command("sh", "-c", "x=$(git rev-parse HEAD)")
	exec.Command("sh", "-c", "echo git is fine; ls")
	_ = fmt.Errorf("git %s: failed", "x")
	exec.Command("gitk")
}
`
	p := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := lintGit(t, p, true)
	if len(got) != 7 {
		t.Fatalf("found %d, want 7:\n%s", len(got), strings.Join(got, "\n"))
	}
	if got := lintGit(t, p, false); len(got) != 5 {
		t.Fatalf("in a container's file, found %d, want 5:\n%s", len(got), strings.Join(got, "\n"))
	}
}
