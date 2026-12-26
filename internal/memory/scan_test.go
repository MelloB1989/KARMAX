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

	"github.com/MelloB1989/karmax/internal/memory"
)

const (
	memoryPkg = "github.com/MelloB1989/karmax/internal/memory"
	storePkg  = "github.com/MelloB1989/karmax/internal/store"
)

// storeReads hand out the local memory rows. With GitLoom as the store those
// are what it left behind the day it took over.
var storeReads = []string{"ListMemoryEntries", "SearchMemoryEntries", "SearchPageIndexNodes", "PageIndexChildren", "GetPageIndexNode", "LoadPageIndexTree"}

// exempt read the local rows for what they are and hand them to nobody.
// Everything else that reads without saying who asks is in memory.Unconverted,
// and while that names anything the rule cannot be switched on.
var exempt = []string{
	"cmd/karmax/migrate_cmd.go runMigration", // moves the rows themselves
}

// asStored may read memory without what the marks say of it (Reader.AsStored
// and History, and what a move of the operator's reads: see moves). None of
// them may tell it to anybody as what is so.
var asStored = []string{
	"internal/memmerge/merge.go listEntries",    // compares notes with one another
	"cmd/karmax/memory_people_cmd.go applyPlan", // the operator's command: into their own undo file
}

// moves are the methods of Manager that move facts word for word, and hand them
// out without asking who reads.
var moves = []string{"Move", "MoveBack", "Holds", "Finds"}

// sourceless build a MemoryEntry with content and no Source, and are not
// writes of something new.
var sourceless = []string{
	"cmd/karmax/migrate_cmd.go migrateChatSummaries", // carries rows written before sources were kept
	"cmd/karmax/migrate_cmd.go toMemoryEntry",        // the same
	"cmd/memverify/main.go main",                     // works out a path and writes nothing
	"internal/runtime/voicehost.go memoryBrief",      // renders stored rows
}

// scan type-checks every package that uses memory and reports, by file and
// function, the calls that read a Manager directly and the entries built
// without a source, and those that read memory word for word.
func scan(t *testing.T) (readers, unsourced, raw []string) {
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
		if slices.Contains(p.Imports, memoryPkg) || slices.Contains(p.Imports, storePkg) && p.ImportPath != memoryPkg {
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
	st, err := imp.Import(storePkg)
	if err != nil {
		t.Fatal(err)
	}
	database := types.NewPointer(st.Scope().Lookup("Store").Type())
	manager := types.NewPointer(mem.Scope().Lookup("Manager").Type())
	reader := mem.Scope().Lookup("Reader").Type()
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
						if s == nil || s.Kind() == types.FieldVal {
							return true
						}
						if types.Identical(s.Recv(), database) && slices.Contains(storeReads, n.Sel.Name) {
							readers = append(readers, where)
						}
						if types.Identical(s.Recv(), reader) && slices.Contains([]string{"AsStored", "History"}, n.Sel.Name) {
							raw = append(raw, where)
						}
						iface, isIface := s.Recv().Underlying().(*types.Interface)
						if !types.Identical(s.Recv(), manager) && !(isIface && types.Implements(manager, iface)) {
							return true
						}
						if slices.Contains(moves, n.Sel.Name) {
							raw = append(raw, where)
						}
						if reads[n.Sel.Name] {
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
	return readers, unsourced, raw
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

// check compares what was found with a list.
func check(t *testing.T, found, listed []string, advice string) {
	t.Helper()
	used := map[string]bool{}
	for _, f := range found {
		used[f] = true
		if !slices.Contains(listed, f) {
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
	readers, unsourced, raw := scan(t)
	check(t, readers, append(exempt, memory.Unconverted...), "reads memory without saying who asks: use Manager.As or Manager.Recall")
	check(t, unsourced, sourceless, "builds a memory without a Source: use memory.SourceFrom, SourceOf, ChatSource or Internal")
	check(t, raw, asStored, "reads memory without what the marks say of it: use another method of Reader, or say in asStored why not")
}
