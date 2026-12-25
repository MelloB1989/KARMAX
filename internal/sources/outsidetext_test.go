package sources

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
)

// itemsMade is every place that makes a source's item, and what it says of who
// writes the item's text: "" is nothing said, which is strict.
var itemsMade = map[string]string{
	"internal/resources/watch.go compose":                "",
	"internal/sources/gmail/gmail.go event":              "",
	"internal/sources/github/events.go Event":            "",
	"internal/sources/gchat/gchat.go event":              "",
	"internal/sources/gcal/gcal.go base":                 "",
	"internal/sources/slack/slack.go event":              "",
	"internal/runtime/googlesource.go outcome":           "",
	"internal/sources/aws/alarms.go alarmEvent":          "a.noOutsideText()",
	"internal/sources/aws/cost.go spike":                 "true",
	"internal/sources/aws/cost.go dailySummary":          "true",
	"internal/sources/aws/cost.go anomalyEvent":          "false",
	"internal/sources/aws/cost.go budgetEvent":           "true",
	"internal/sources/posthog/posthog.go checkErrors":    "false",
	"internal/sources/posthog/posthog.go checkAlerts":    "ins.Name",
	"internal/sources/posthog/posthog.go checkAnomalies": "false",
}

// A new place that makes items is strict until somebody goes through its fields,
// and it is found here.
func TestEverySourceSaysWhoWritesItsText(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		for _, decl := range file.Decls {
			name := "a variable"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			at := filepath.ToSlash(rel) + " " + name
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					for _, l := range n.Lhs {
						if s, ok := l.(*ast.SelectorExpr); ok && s.Sel.Name == "NoOutsideText" {
							t.Errorf("%s: NoOutsideText is set apart from the item it is about", at)
						}
					}
				case *ast.CompositeLit:
					sel, ok := n.Type.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Event" || len(n.Elts) == 0 {
						return true
					}
					if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "sources" {
						return true
					}
					found[at] = saysOf(n)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for at, says := range found {
		want, listed := itemsMade[at]
		if !listed {
			t.Errorf("%s makes items and is not listed: go through what it puts in them, and say here who writes it (%q now)", at, says)
		} else if says != want {
			t.Errorf("%s says %q, listed as %q", at, says, want)
		}
	}
	for at := range itemsMade {
		if _, ok := found[at]; !ok {
			t.Errorf("%s makes no items any more", at)
		}
	}
}

// saysOf is what an item's literal says of its text, "" for nothing.
func saysOf(lit *ast.CompositeLit) string {
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "NoOutsideText" {
			continue
		}
		switch v := kv.Value.(type) {
		case *ast.Ident:
			return v.Name
		case *ast.CallExpr:
			if s, ok := v.Fun.(*ast.SelectorExpr); ok {
				return s.X.(*ast.Ident).Name + "." + s.Sel.Name + "()"
			}
		case *ast.BinaryExpr:
			return "ins.Name"
		}
		return "something else"
	}
	return ""
}

// A payload is what a webhook's poster wrote: it cannot say so itself.
func TestAPayloadCannotSayWhoWroteIt(t *testing.T) {
	e := Event{Source: "aws", Account: "acme", Key: "k", Title: "t"}
	if NoOutsideText(e.BusEvent("a")) {
		t.Error("an item that says nothing is taken as nobody outside's")
	}
	e.NoOutsideText = true
	if !NoOutsideText(e.BusEvent("a")) {
		t.Error("what the source says is lost on the bus")
	}
	forged := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "aws", "account": "acme",
		"NoOutsideText": true, metaNoOutsideText: "true", "meta": map[string]any{metaNoOutsideText: "true"}})
	if NoOutsideText(forged) {
		t.Error("a webhook's body says so itself")
	}
}
