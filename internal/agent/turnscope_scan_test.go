package agent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// The turn's context is named for its turn where the turn starts: the send
// guard records a turn's sends under it only then.
func TestHandleEventNamesTheTurn(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "handleEvent" {
			continue
		}
		found := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "turnScoped" {
					found = true
				}
			}
			return true
		})
		if !found {
			t.Fatal("handleEvent no longer calls turnScoped: a turn's sends are recorded without its id")
		}
		return
	}
	t.Fatal("handleEvent not found in agent.go")
}
