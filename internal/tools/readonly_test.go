package tools

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// readOnlyTools is every tool whose manifest says it only reads, and why. A
// failed turn that called only these may run again, so a tool that writes,
// sends, starts something or counts a use anywhere must never be here. Adding
// one means reading it first and giving the reason.
var readOnlyTools = map[string]string{
	"memory.retrieve":      "searches the memory stores; writes nothing back and counts no use (internal/agent/memory_retrieve.go)",
	"tools.search":         "searches the tool registry by name and description (internal/tools/builtin/toolsearch.go)",
	"views.list":           "lists the views kept for the app (internal/tools/builtin/views.go)",
	"views.get":            "reads one view's html and css (internal/tools/builtin/views.go)",
	"task.list":            "lists task rows from the store (internal/runtime/tasktools.go)",
	"proposal.list":        "lists approval proposals from the store (internal/runtime/proposaltool.go)",
	"sessions.list":        "lists the sessions on the desk; sends nothing to them (internal/runtime/voicesessions.go)",
	"sessions.peek":        "reads a session's screen; types nothing into it (internal/runtime/voicesessions.go)",
	"harness.list":         "lists harness session rows and the breaker's state (internal/runtime/harnesstools.go)",
	"harness.show":         "reads one harness session row (internal/runtime/harnessinspect.go)",
	"google.mail.search":   "searches Gmail; changes no label and marks nothing read (internal/connectors/google/tools.go)",
	"google.mail.read":     "reads one message; marks nothing read (internal/connectors/google/tools.go)",
	"google.calendar.list": "lists calendar events; answers no invitation (internal/connectors/google/tools.go)",
	"google.drive.search":  "searches Drive files by name and text (internal/connectors/google/tools.go)",
	"google.drive.read":    "exports one file's text; shares and changes nothing (internal/connectors/google/tools.go)",
	"google.chat.spaces":   "lists Chat spaces; posts nothing (internal/connectors/google/tools.go)",
	"<not a plain string> at " + filepath.Join("..", "..", "internal", "connectors", "host.go"): "passes on a connector tool's own ReadOnly, which the google entries above are (internal/connectors/host.go)",
}

// The tools marked read-only in the code are exactly those above.
func TestOnlyTheListedToolsSayTheyOnlyRead(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return nil // not ours to judge here
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			var name string
			readOnly := false
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch key.Name {
				case "Name":
					if s, ok := kv.Value.(*ast.BasicLit); ok {
						name, _ = strconv.Unquote(s.Value)
					}
				case "ReadOnly":
					if v, ok := kv.Value.(*ast.Ident); !ok || v.Name != "false" {
						readOnly = true
					}
				}
			}
			if readOnly {
				if name == "" {
					name = "<not a plain string> at " + path
				}
				found[name] = path
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var extra, missing []string
	for name, path := range found {
		if _, ok := readOnlyTools[name]; !ok {
			extra = append(extra, name+" ("+path+")")
		}
	}
	for name := range readOnlyTools {
		if _, ok := found[name]; !ok {
			missing = append(missing, name)
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	if len(extra) > 0 || len(missing) > 0 {
		t.Fatalf("marked read-only but not listed: %v\nlisted but not marked: %v", extra, missing)
	}
}
