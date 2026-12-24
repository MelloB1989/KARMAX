package comms_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// connectorMethods are what a connector does to reach a person.
var connectorMethods = map[string]bool{"Send": true, "SendEmbed": true, "SendFile": true, "SendReplying": true, "PostThread": true, "Place": true}

// outsideTheDoor are calls that reach a connector outside comms.Door, each
// with why. The list is meant to stay short.
var outsideTheDoor = map[string]string{
	"comms/slack/slack.go SendEmbed":    "cards: no caller outside tests (sendscan_test.go)",
	"../cmd/karmax/call_cmd.go callCmd": "the operator's own `karmax call` in their terminal: no turn, nothing it answers",
}

type listed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Standard                bool
}

// Every function that reaches a connector — a call of a comms.Channel, a
// Threader, a channel's SendReplying or a voice.Provider, or of a type that
// is one, from outside the connector's own package — does so inside the func
// given to comms.Door. A new way out fails here until it goes through the
// door.
func TestEveryWayOutGoesThroughTheDoor(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks the whole tree")
	}
	root := moduleRoot(t)
	cmd := exec.Command("go", "list", "-export", "-deps", "-json", "./internal/...", "./cmd/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	pkgs := map[string]listed{}
	var order []string
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listed
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		pkgs[p.ImportPath] = p
		if !p.Standard && strings.HasPrefix(p.ImportPath, "github.com/MelloB1989/karmax/") {
			order = append(order, p.ImportPath)
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(pkgs[path].Export)
	})
	const commsPath = "github.com/MelloB1989/karmax/internal/comms"
	const voicePath = "github.com/MelloB1989/karmax/internal/voice"
	ifaces := map[string]*types.Interface{}
	for path, names := range map[string][]string{commsPath: {"Channel", "Threader", "idSender"}, voicePath: {"Provider"}} {
		p, err := imp.Import(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names {
			if o := p.Scope().Lookup(n); o != nil { // idSender is unexported: known by its package below
				ifaces[path+"."+n] = o.Type().Underlying().(*types.Interface)
			}
		}
	}
	// connectorSigs are the signatures of the connectors' methods, by name: a
	// local interface with the same method reaches a connector as well.
	connectorSigs := map[string][]*types.Signature{}
	for _, i := range ifaces {
		for m := range i.Methods() {
			if connectorMethods[m.Name()] {
				connectorSigs[m.Name()] = append(connectorSigs[m.Name()], m.Type().(*types.Signature))
			}
		}
	}
	connector := func(recv types.Type) bool {
		if nt, ok := types.Unalias(recv).(*types.Named); ok && types.IsInterface(nt) && nt.Obj().Pkg() != nil {
			if p := nt.Obj().Pkg().Path(); p == commsPath || p == voicePath {
				return true // an interface of comms or voice whose method is a connector's
			}
		}
		for _, i := range ifaces {
			if types.Identical(recv.Underlying(), i) || types.Implements(recv, i) || types.Implements(types.NewPointer(recv), i) {
				return true
			}
		}
		return false
	}
	var found []string
	for _, path := range order {
		p := pkgs[path]
		var files []*ast.File
		for _, f := range p.GoFiles {
			af, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, af)
		}
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}}
		if _, err := (&types.Config{Importer: imp, Error: func(error) {}}).Check(path, fset, files, info); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, f := range files {
			rel, _ := filepath.Rel(filepath.Join(root, "internal"), fset.File(f.Pos()).Name())
			var doors []ast.Node // func literals given to comms.Door or comms.Guarded
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var obj types.Object
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					obj = info.Uses[fun.Sel]
				case *ast.Ident:
					obj = info.Uses[fun]
				}
				if obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == commsPath && (obj.Name() == "Door" || obj.Name() == "Guarded") { // Guarded sends through Door
					for _, a := range call.Args {
						if fl, ok := a.(*ast.FuncLit); ok {
							doors = append(doors, fl)
						}
					}
				}
				return true
			})
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok {
					continue
				}
				// Every selection of a connector's method counts, called or
				// taken as a value (f := ch.Send), on its own type, a comms or
				// voice interface, or any interface with the same method.
				ast.Inspect(fd, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok || !connectorMethods[sel.Sel.Name] {
						return true
					}
					call := sel // its span is what must lie inside a door
					s := info.Selections[sel]
					if s == nil || s.Kind() != types.MethodVal && s.Kind() != types.MethodExpr {
						return true
					}
					likeOne := false
					if types.IsInterface(s.Recv()) {
						for _, sig := range connectorSigs[sel.Sel.Name] {
							got := s.Obj().Type().(*types.Signature)
							likeOne = likeOne || types.Identical(types.NewSignatureType(nil, nil, nil, got.Params(), got.Results(), got.Variadic()),
								types.NewSignatureType(nil, nil, nil, sig.Params(), sig.Results(), sig.Variadic()))
						}
					}
					if !likeOne && !connector(s.Recv()) {
						return true
					}
					fn := s.Obj().(*types.Func)
					sig := fn.Type().(*types.Signature)
					if _, isIface := s.Recv().Underlying().(*types.Interface); !isIface && fn.Pkg() != nil && fn.Pkg().Path() == path {
						return true // a connector's own call of its own method
					}
					if sig.Recv() != nil {
						if _, isIface := sig.Recv().Type().Underlying().(*types.Interface); !isIface && fn.Pkg().Path() == path {
							return true
						}
					}
					for _, d := range doors {
						if d.Pos() <= call.Pos() && call.End() <= d.End() {
							return true
						}
					}
					key := rel + " " + fd.Name.Name
					if _, ok := outsideTheDoor[key]; !ok {
						found = append(found, key+": "+sel.Sel.Name+" at "+fset.Position(call.Pos()).String())
					}
					return true
				})
			}
		}
	}
	sort.Strings(found)
	for _, f := range found {
		t.Errorf("reaches a connector outside comms.Door: %s", f)
	}
}

func moduleRoot(t *testing.T) string {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if f, err := os.Open(filepath.Join(dir, "go.mod")); err == nil {
			sc := bufio.NewScanner(f)
			sc.Scan()
			f.Close()
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod")
		}
		dir = parent
	}
}
