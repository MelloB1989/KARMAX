package sources

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// notMessages are the functions that build a sources.Event that is not a
// message someone wrote, and so belongs to no conversation. Adding a source
// that emits messages must NOT add to this list: it sets the event's
// Conversation instead (docs/CONVERSATIONS.md).
var notMessages = map[string]string{
	"resources/watch.go:compose":      "a host's resource alarm",
	"runtime/googlesource.go:outcome": "an account signed out",
}

// TestEveryMessageSourceSetsAConversation fails when code under internal/
// builds a sources.Event, or publishes a comms.message, without saying which
// conversation it belongs to. The orchestrator gives each conversation its
// own session; a source that forgets sends every message it emits to one
// shared session, mixing up the people it talks to.
func TestEveryMessageSourceSetsAConversation(t *testing.T) {
	root := ".." // internal/
	fset := token.NewFileSet()
	var missing []string
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			builds, sets := scanFunc(fn.Body)
			if builds == 0 {
				continue
			}
			checked++
			where := rel + ":" + fn.Name.Name
			if _, exempt := notMessages[where]; exempt {
				continue
			}
			if !sets {
				missing = append(missing, where)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("found no event constructors at all: the scan is broken")
	}
	for _, m := range missing {
		t.Errorf("%s builds a message event without a conversation: set sources.Event.Conversation, or wrap it in bus.WithConversation (docs/CONVERSATIONS.md)", m)
	}
}

// scanFunc counts the message events a function builds (a non-empty
// sources.Event literal, or a comms.message bus event) and reports whether
// it also names their conversation.
func scanFunc(body *ast.BlockStmt) (builds int, sets bool) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if isSourcesEvent(x.Type) && len(x.Elts) > 0 {
				builds++
				for _, e := range x.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Conversation" {
							sets = true
						}
					}
				}
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "NewEvent":
					if len(x.Args) > 0 && isCommsMessage(x.Args[0]) {
						builds++
					}
				case "WithConversation":
					sets = true
				}
			}
		case *ast.AssignStmt:
			for _, l := range x.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "Conversation" {
					sets = true
				}
			}
		}
		return true
	})
	return builds, sets
}

func isSourcesEvent(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Event" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "sources"
}

func isCommsMessage(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name == "EventCommsMessage"
	case *ast.SelectorExpr:
		return x.Sel.Name == "EventCommsMessage"
	}
	return false
}
