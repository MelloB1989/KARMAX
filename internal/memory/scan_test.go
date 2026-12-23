package memory_test

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const memoryPkg = "github.com/MelloB1989/karmax/internal/memory"

// directReaders read memory without Recall, by file and function. Each is one
// to convert: take it out once it is. Nothing may be added.
var directReaders = []string{
	"cmd/karmax/compare_cmd.go",
	"cmd/memcat/main.go main",
	"cmd/memingest/main.go confirm",
	"cmd/memverify/main.go main",
	"internal/agent/agent.go",
	"internal/agent/memory_retrieve.go",
	"internal/agent/retrieval_tools.go",
	"internal/agent/sourceevent.go",
	"internal/api/cleanup.go",
	"internal/api/graph.go",
	"internal/api/server.go",
	"internal/chatmemory/extract.go",
	"internal/memmerge/merge.go",
	"internal/review/review.go",
	"internal/runtime/loophost.go",
	"internal/runtime/social.go",
	"internal/runtime/voicehost.go",
	"internal/social/livecheck/main.go",
	"internal/tools/builtin/claude_code.go",
}

// sourceless build a MemoryEntry with content and no Source, and are not
// writes of something new.
var sourceless = []string{
	"cmd/karmax/migrate_cmd.go",     // carries rows written before sources were kept
	"cmd/memverify/main.go",         // works out a path and writes nothing
	"internal/runtime/voicehost.go", // renders stored rows
}

// scan type-checks every package that uses memory and reports, by file and
// function, the calls that read a Manager directly and the entries built
// without a source.
func scan(t *testing.T) (readers, unsourced []string) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,Imports,ImportMap,Error", "./...")
	cmd.Dir, cmd.Stderr = root, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	type pkg struct {
		ImportPath, Dir, Export string
		GoFiles, Imports        []string
		ImportMap               map[string]string
	}
	exports := map[string]string{}
	var users []pkg
	for dec := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p pkg
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		if slices.Contains(p.Imports, memoryPkg) {
			users = append(users, p)
		}
	}
	if len(users) < 5 {
		t.Fatalf("only %d packages use memory; the scan is not looking at the repository", len(users))
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	mem, err := imp.Import(memoryPkg)
	if err != nil {
		t.Fatal(err)
	}
	manager := types.NewPointer(mem.Scope().Lookup("Manager").Type())
	entry := mem.Scope().Lookup("MemoryEntry").Type()
	reads := readMethods(mem, manager)

	for _, p := range users {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Types: map[ast.Expr]types.TypeAndValue{}}
		conf := types.Config{Importer: mapped{imp, p.ImportMap}, Error: func(error) {}}
		if _, err := conf.Check(p.ImportPath, fset, files, info); err != nil {
			t.Fatalf("%s does not type-check: %v", p.ImportPath, err)
		}
		for _, f := range files {
			rel, _ := filepath.Rel(root, fset.Position(f.Pos()).Filename)
			for _, d := range f.Decls {
				where := filepath.ToSlash(rel)
				if fn, ok := d.(*ast.FuncDecl); ok {
					where += " " + fn.Name.Name
				}
				ast.Inspect(d, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.SelectorExpr:
						s := info.Selections[n]
						if s == nil || s.Kind() == types.FieldVal || !reads[n.Sel.Name] {
							return true
						}
						iface, isIface := s.Recv().Underlying().(*types.Interface)
						if types.Identical(s.Recv(), manager) || isIface && types.Implements(manager, iface) {
							readers = append(readers, where)
						}
					case *ast.CompositeLit:
						if types.Identical(info.Types[n].Type, entry) && has(n, "Content") && !has(n, "Source") {
							unsourced = append(unsourced, where)
						}
					}
					return true
				})
			}
		}
	}
	return readers, unsourced
}

type mapped struct {
	types.Importer
	to map[string]string
}

func (m mapped) Import(path string) (*types.Package, error) {
	if to, ok := m.to[path]; ok {
		path = to
	}
	return m.Importer.Import(path)
}

func has(l *ast.CompositeLit, field string) bool {
	return slices.ContainsFunc(l.Elts, func(e ast.Expr) bool {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return false
		}
		id, ok := kv.Key.(*ast.Ident)
		return ok && id.Name == field
	})
}

// readMethods are Manager's methods that hand out memories, but for Recall and
// what looks at the memory a caller already names.
func readMethods(mem *types.Package, manager types.Type) map[string]bool {
	out := map[string]bool{}
	set := types.NewMethodSet(manager)
	for i := range set.Len() {
		fn := set.At(i).Obj()
		if !fn.Exported() || fn.Name() == "Recall" {
			continue
		}
		res := fn.Type().(*types.Signature).Results()
		for j := range res.Len() {
			typ := res.At(j).Type().String()
			for _, held := range []string{"SearchResult", "MemoryEntry", "Answered", "Graph", "Past"} {
				if strings.HasSuffix(typ, mem.Path()+"."+held) {
					out[fn.Name()] = true
				}
			}
		}
	}
	return out
}

// check compares what was found with a list of files, or files and functions.
func check(t *testing.T, found, listed []string, advice string) {
	t.Helper()
	used := map[string]bool{}
	for _, f := range found {
		file, _, _ := strings.Cut(f, " ")
		switch {
		case slices.Contains(listed, f):
			used[f] = true
		case slices.Contains(listed, file):
			used[file] = true
		default:
			t.Errorf("%s %s", f, advice)
		}
	}
	for _, l := range listed {
		if !used[l] {
			t.Errorf("%s is listed and no longer does it: take it off the list", l)
		}
	}
}

func TestMemoryIsReadThroughRecallAndWrittenWithASource(t *testing.T) {
	if testing.Short() {
		t.Skip("lists and type-checks the repository")
	}
	readers, unsourced := scan(t)
	check(t, readers, directReaders, "reads memory directly: use Manager.Recall, which decides what the asker may be told")
	check(t, unsourced, sourceless, "builds a memory without a Source: use memory.SourceFrom, SourceOf, ChatSource or Internal")
}
