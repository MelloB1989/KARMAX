package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/toolscope"
)

// readCalls are the calls that read memory, the summaries of chats or a
// session's words.
var readCalls = map[string]bool{"As": true, "Recall": true, "SearchSemantic": true, "SearchSemanticWith": true, "SearchWith": true, "Answer": true,
	"HowtoNote": true, "ReadProfile": true, "ProfileSections": true, "ProfileSectionNamed": true, "SearchChatSummaries": true, "Consult": true, "readTranscript": true}

// askedElsewhere are tools that are handed readers which know the asker; that
// they hold to it is TestTheMemoryToolsAnswerTheirAsker (internal/agent).
var askedElsewhere = map[string]bool{"memory_retrieve": true, "memory_lookup": true}

// A new tool has to say here what it reads, and one that reads memory without
// asking for whom fails.
func TestEveryToolSaysWhatItReads(t *testing.T) {
	names := toolNames(t)
	known := map[string]bool{}
	for _, name := range names {
		known[tools.CanonicalName(name)] = true
	}
	for name := range workerTools {
		known[name] = true
	}
	for name := range known {
		if toolscope.ClassOf(name) == "" {
			t.Errorf("%s has no class in internal/toolscope: say what it shows", name)
		}
	}
	for _, name := range toolscope.Names("") {
		if !known[name] {
			t.Errorf("%s has a class in internal/toolscope and is no tool", name)
		}
	}

	readers := 0
	for typ, tool := range toolTypes(t) {
		if tool.name == "" || !tool.reads {
			continue
		}
		readers++
		switch class := toolscope.ClassOf(tool.name); {
		case class == toolscope.Open || class == toolscope.OperatorData || class == toolscope.SenderData:
			t.Errorf("%s (%s) reads memory or chats, and its class %q says it does not", tool.name, typ, class)
		case class == toolscope.ReadsForAsker && !tool.asks && !askedElsewhere[tool.name]:
			t.Errorf("%s (%s) reads memory without memory.AskerFrom", tool.name, typ)
		}
	}
	if readers < 10 {
		t.Fatalf("only %d tools were seen to read; the scan no longer finds them", readers)
	}
}

type toolType struct {
	name        string
	reads, asks bool
}

// toolTypes is every tool type written in KARMAX, by package directory and name,
// with what its methods call.
func toolTypes(t *testing.T) map[string]*toolType {
	t.Helper()
	out := map[string]*toolType{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			recv := fn.Recv.List[0].Type
			if star, ok := recv.(*ast.StarExpr); ok {
				recv = star.X
			}
			id, ok := recv.(*ast.Ident)
			if !ok {
				continue
			}
			key := filepath.ToSlash(filepath.Dir(p)) + "." + id.Name
			if out[key] == nil {
				out[key] = &toolType{}
			}
			tool := out[key]
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					called := ""
					switch f := n.Fun.(type) {
					case *ast.SelectorExpr:
						if pkg, ok := f.X.(*ast.Ident); !ok || pkg.Name != "errors" {
							called = f.Sel.Name
						}
					case *ast.Ident:
						called = f.Name
					}
					tool.reads = tool.reads || readCalls[called]
					tool.asks = tool.asks || called == "AskerFrom"
				case *ast.KeyValueExpr:
					k, _ := n.Key.(*ast.Ident)
					v, _ := n.Value.(*ast.BasicLit)
					if fn.Name.Name == "Manifest" && k != nil && k.Name == "Name" && v != nil && tool.name == "" {
						s, _ := strconv.Unquote(v.Value)
						tool.name = tools.CanonicalName(s)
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
	return out
}
