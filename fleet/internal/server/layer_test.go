package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/exthost"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

type noFiles struct{ FilesOps }

type noDesk struct{ DeskOps }

// Whatever order the layers are put on in, each is found, and so is the daemon.
func TestEveryLayerIsFoundInAnyOrder(t *testing.T) {
	t.Parallel()
	type bare struct{ Ops }
	on := []func(Ops) Ops{
		func(o Ops) Ops { return WithDesk(o, noDesk{}) },
		func(o Ops) Ops { return WithSkills(o, &skills.Registry{}) },
		func(o Ops) Ops { return WithKarmaxNotes(o, "/notes") },
		func(o Ops) Ops { return WithFiles(o, noFiles{}, &LAN{}) },
		func(o Ops) Ops { return WithAccess(o, &Groups{}) },
		func(o Ops) Ops { return WithExtensions(o, &exthost.Hosts{}) },
	}
	for first := range on {
		var ops Ops = &bare{}
		daemon := ops
		for i := range on {
			ops = on[(first+i)%len(on)](ops)
		}
		f, lan := filesOf(ops)
		if deskOf(ops) == nil || skillsOf(ops) == nil || karmaxNotesOf(ops) != "/notes" || f == nil || lan == nil ||
			groupsOf(ops) == nil || extensionsOf(ops) == nil || innerOps(ops) != daemon {
			t.Errorf("from layer %d on, something is hidden", first)
		}
	}
	if none := Ops(&bare{}); deskOf(none) != nil || skillsOf(none) != nil || karmaxNotesOf(none) != "" || groupsOf(none) != nil || extensionsOf(none) != nil {
		t.Error("a layer is found where there is none")
	}
}

// A layer that embeds Ops itself hides everything below it.
func TestOnlyLayerEmbedsOps(t *testing.T) {
	t.Parallel()
	ps, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		ast.Inspect(p, func(n ast.Node) bool {
			s, ok := n.(*ast.TypeSpec)
			if !ok || s.Name.Name == "layer" {
				return true
			}
			if st, ok := s.Type.(*ast.StructType); ok {
				for _, f := range st.Fields.List {
					if id, ok := f.Type.(*ast.Ident); ok && len(f.Names) == 0 && id.Name == "Ops" {
						t.Errorf("%s embeds Ops: it must embed layer", s.Name.Name)
					}
				}
			}
			return true
		})
	}
}

// What fleetd can do beyond Ops is asked for through opsAs, innerOps or layerOf: in the real fleetd ops is a layer, which
// has none of it, and asking ops itself is never answered.
func TestNothingAsksALayerForMoreThanOps(t *testing.T) {
	t.Parallel()
	ps, err := parser.ParseDir(token.NewFileSet(), ".", func(f fs.FileInfo) bool {
		return !strings.HasSuffix(f.Name(), "_test.go") && f.Name() != "layer.go"
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		for file, f := range p.Files {
			ast.Inspect(f, func(n ast.Node) bool {
				a, ok := n.(*ast.TypeAssertExpr)
				if !ok {
					return true
				}
				name := ""
				switch x := a.X.(type) {
				case *ast.Ident:
					name = x.Name
				case *ast.SelectorExpr:
					name = x.Sel.Name
				}
				if to, _ := a.Type.(*ast.Ident); strings.EqualFold(name, "ops") && (to == nil || to.Name != "layered") {
					t.Errorf("%s asks a layer itself: use opsAs", file)
				}
				return true
			})
		}
	}
}

// And the daemon has it.
var _ leadReader = (*daemon.Fleet)(nil)
