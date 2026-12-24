package builtin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// A tool that says it starts nothing does not reach what does: a program other
// than the messaging and Google command lines, a model session, or another
// tool's run.
func TestAToolThatSaysItStartsNothingStartsNothing(t *testing.T) {
	starts := map[string]bool{"NewSession": true, "AskDirect": true, "SendWith": true, "ChatDetailed": true, "ChatWithTools": true,
		"runCLIOnce": true, "startBackground": true, "CreateTask": true, "TakeOverRequest": true}
	says := map[string]bool{}
	reach := map[string]string{}
	for _, root := range []string{"../..", "../../../pkg"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil {
					continue
				}
				typ := filepath.Dir(p) + " " + receiver(fn)
				ast.Inspect(fn, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.KeyValueExpr:
						k, _ := n.Key.(*ast.Ident)
						v, _ := n.Value.(*ast.Ident)
						if fn.Name.Name == "Manifest" && k != nil && k.Name == "StartsNothing" && v != nil && v.Name == "true" {
							says[typ] = true
						}
					case *ast.CompositeLit:
						name := ""
						switch x := n.Type.(type) {
						case *ast.Ident:
							name = x.Name
						case *ast.SelectorExpr:
							name = x.Sel.Name
						}
						if name == "ClaudeCodeTool" {
							reach[typ] = name
						}
					case *ast.CallExpr:
						if sel, ok := n.Fun.(*ast.SelectorExpr); ok && starts[sel.Sel.Name] {
							reach[typ] = sel.Sel.Name
						}
					}
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(says) < 20 {
		t.Fatalf("only %d tools say it", len(says))
	}
	for typ := range says {
		if by := reach[typ]; by != "" {
			t.Errorf("%s says it starts nothing, and calls %s", typ, by)
		}
	}
}

func receiver(fn *ast.FuncDecl) string {
	x := fn.Recv.List[0].Type
	if star, ok := x.(*ast.StarExpr); ok {
		x = star.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
