package circle

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The functions that start a model or a session, each of which asks Allow
// first. A new one fails TestEveryModelStartPassesTheGate until it does too.
var gatedStarts = []string{
	"internal/harness/supervisor.go openLocked", // every session, and every turn of a warm one
	"internal/sessionconsult/consult.go execRun",
	"internal/tools/builtin/claude_code.go runCLIOnce",
	"pkg/karmahelper/anthropicdirect.go AskDirect",
	"pkg/karmahelper/claudecode.go PrimeTurn",
	"pkg/karmahelper/karmahelper.go ChatWithTurnTools",
}

// What reaches a model inside a package, and the only functions that may use
// it: each is one of gatedStarts, or is called only by those.
var insideOnly = map[string]map[string][]string{
	"internal/harness": {
		"spawn":      {"openLocked"},
		"openLocked": {"open", "reviveOne"},
		"open":       {"sendWith"},
	},
	"pkg/karmahelper": {
		"chat":                  {"ChatWithTurnTools"},
		"chatViaClaudeCode":     {"ChatWithTurnTools", "chat"},
		"claudeCodeRunner":      {"chatViaClaudeCode", "PrimeTurn"},
		"warm":                  {"PrimeTurn"},
		"chatWithRetry":         {"chat"},
		"ChatCompletionManaged": {"AskDirect", "completeManaged"},
	},
}

// Programs that are run and are no model: each file, and what it runs.
var otherPrograms = map[string]string{
	"internal/circle/memoryfallback.go": "the operator's own memory server of harness.mcp_servers, which the session's CLI started itself before",
	"cmd/karmax/audit_cmd.go":           "claude, in the operator's own terminal, not in the daemon",
	"cmd/karmax/onboard.go":             "wacli", "cmd/karmax/setup_cmd.go": "go version", "cmd/karmax/work_hook_git.go": "git",
	"internal/api/device.go": "tailscale", "internal/api/server.go": "wacli",
	"internal/browser/browser.go": "the browser", "internal/callarchive/audio.go": "ffmpeg",
	"internal/comms/whatsapp/replay.go": "wacli", "internal/comms/whatsapp/sent.go": "wacli", "internal/comms/whatsapp/whatsapp.go": "wacli",
	"internal/connectors/github/ghcli.go": "gh", "internal/connectors/googleworkspace/googleworkspace.go": "gog",
	"internal/harness/limits.go":    "systemd-run and systemctl",
	"internal/harness/session.go":   "claude, in spawn, which insideOnly holds to openLocked",
	"internal/integration/login.go": "the operator's browser", "internal/loopinstall/setup.go": "go and git",
	"internal/runtime/selfcarehost.go":               "git",
	"internal/runtime/voicesessions.go":              "fleetctl, on the operator's own calls",
	"internal/runtime/wasmhost.go":                   "a workflow's own helper program, which the operator installed",
	"internal/resources/exec.go":                     "the shell of a check the operator wrote",
	"internal/resources/watch.go":                    "the resource watchers",
	"internal/integration/adapters.go":               "the sign-in helpers",
	"internal/loopinstall/loopinstall.go":            "git and go, in the operator's terminal",
	"internal/mcp/bridge.go":                         "the operator's MCP servers",
	"internal/tools/builtin/whatsapp_integration.go": "wacli",
	"internal/tools/builtin/gog.go":                  "gog",
	"internal/tools/builtin/whatsapp.go":             "wacli",
	"internal/tools/builtin/gog_schema.go":           "gog",
	"internal/tools/builtin/monitor.go":              "wacli",
	"internal/tools/builtin/notify.go":               "notify-send",
	"internal/tools/builtin/shell.go":                "the shell: not StartsNothing, so the operator's",
	"internal/tools/builtin/wacli.go":                "wacli",
	"internal/tools/builtin/whatsapp_media.go":       "wacli",
	"internal/safety/childenv.go":                    "safety.Command, whose callers are looked at like exec's",
	"internal/sources/googleacct/run.go":             "gog",
}

// Who may import what calls a model.
var modelLibraries = map[string][]string{
	"github.com/MelloB1989/karma/ai": {"pkg/karmahelper/", "internal/tools/builtin/gofunctool.go"}, // the latter for a type
	"github.com/anthropics/":         {"pkg/karmahelper/"},
	"github.com/openai/":             nil,
	"github.com/sashabaranov/":       nil,
	"github.com/MelloB1989/karma/ai/jev": { // answers a fixed choice: no words, tools or session
		"cmd/routecuts/", "internal/jevgate/", "internal/reflex/", "internal/runtime/reflexkit.go", "internal/workroute/"},
}

func TestEveryModelStartPassesTheGate(t *testing.T) {
	root := filepath.Join("..", "..")
	var gated []string
	files := 0
	for _, dir := range []string{"internal", "cmd", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			files++
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			checkImports(t, rel, f)
			inside := insideOnly[filepath.ToSlash(filepath.Dir(rel))]
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					if starts, _ := callsIn(f, decl); starts {
						t.Errorf("%s: a program is run outside a function", rel)
					}
					continue
				}
				starts, called := callsIn(f, fn)
				asks := slices.Contains(called, "circle.Allow")
				if asks {
					gated = append(gated, rel+" "+fn.Name.Name)
				}
				if starts && !asks && otherPrograms[rel] == "" {
					t.Errorf("%s: %s runs a program and does not ask circle.Allow: if it can start a model it must, else name it in otherPrograms", rel, fn.Name.Name)
				}
				for _, c := range called {
					if c = c[strings.LastIndexByte(c, '.')+1:]; inside[c] != nil && !slices.Contains(inside[c], fn.Name.Name) {
						t.Errorf("%s: %s reaches a model by %s, past the gate", rel, fn.Name.Name, c)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 200 {
		t.Fatalf("only %d files were read", files)
	}
	slices.Sort(gated)
	if !slices.Equal(gated, gatedStarts) {
		t.Errorf("the functions that ask circle.Allow are\n%s\nwant\n%s", strings.Join(gated, "\n"), strings.Join(gatedStarts, "\n"))
	}
}

func checkImports(t *testing.T, rel string, f *ast.File) {
	for _, im := range f.Imports {
		path, _ := strconv.Unquote(im.Path.Value)
		best := ""
		for lib := range modelLibraries {
			if (path == lib || strings.HasSuffix(lib, "/") && strings.HasPrefix(path, lib)) && len(lib) > len(best) {
				best = lib
			}
		}
		if best != "" && !slices.ContainsFunc(modelLibraries[best], func(ok string) bool { return strings.HasPrefix(rel, ok) }) {
			t.Errorf("%s imports %s: call a model through pkg/karmahelper, which passes the gate", rel, path)
		}
	}
}

// calls are the functions n calls, and whether it runs a program.
func calls(n ast.Node) (runs bool, names []string) {
	f, _ := n.(*ast.File)
	return callsIn(f, n)
}

// harmless is what os/exec has that starts nothing.
var harmless = map[string]bool{"LookPath": true, "ErrNotFound": true, "ErrDot": true, "ErrWaitDelay": true, "Error": true, "ExitError": true}

// starters are the functions of other packages that run a program.
var starters = map[string][]string{
	"os":                    {"StartProcess"},
	"syscall":               {"Exec", "ForkExec", "StartProcess", "Syscall", "Syscall6", "RawSyscall", "RawSyscall6"},
	"golang.org/x/sys/unix": {"Exec", "Syscall", "Syscall6", "RawSyscall", "RawSyscall6"},
	"github.com/MelloB1989/karmax/internal/safety": {"Command"},
}

// callsIn reads n, a part of f, whose imports say what a name stands for.
func callsIn(f *ast.File, n ast.Node) (runs bool, names []string) {
	pkgs, dots := map[string]string{}, []string{}
	if f != nil {
		for _, im := range f.Imports {
			p := strings.Trim(im.Path.Value, "\"`")
			name := p[strings.LastIndexByte(p, '/')+1:]
			if im.Name != nil {
				name = im.Name.Name
			}
			if name == "." {
				dots = append(dots, p)
			}
			pkgs[name] = p
		}
	}
	starts := func(pkg, name string) bool {
		if pkg == "os/exec" {
			return ast.IsExported(name) && !harmless[name]
		}
		return slices.Contains(starters[pkg], name)
	}
	pointers := map[ast.Node]bool{} // *exec.Cmd is a type, and makes none
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			switch fn := x.Fun.(type) {
			case *ast.Ident:
				names = append(names, fn.Name)
			case *ast.SelectorExpr:
				name := fn.Sel.Name
				if id, ok := fn.X.(*ast.Ident); ok {
					name = id.Name + "." + name
				}
				names = append(names, name)
			}
		case *ast.StarExpr:
			pointers[x.X] = true
		case *ast.SelectorExpr: // named, not only called: it may be kept in a variable
			if id, ok := x.X.(*ast.Ident); ok && !(pointers[x] && x.Sel.Name == "Cmd") && starts(pkgs[id.Name], x.Sel.Name) {
				runs = true
			}
		case *ast.Ident:
			for _, p := range dots {
				if p == "os/exec" && !pointers[x] && (x.Name == "Command" || x.Name == "CommandContext" || x.Name == "Cmd") || p != "os/exec" && starts(p, x.Name) {
					runs = true
				}
			}
		}
		return true
	})
	return runs, names
}

// Functions that hand on an event somebody else made, who said its cause.
var handsOn = map[string]bool{
	"internal/bus/bus.go Publish":         true,
	"internal/agent/latereply.go publish": true,
}

// What makes an event with its cause.
var saysCause = map[string]bool{"BusEvent": true, "EventFor": true, "backgroundTurnEvent": true}

// Whoever publishes an event says who caused it, or it is nobody's.
func TestEveryPublishSaysWhoCausedIt(t *testing.T) {
	root, seen := filepath.Join("..", ".."), 0
	for _, dir := range []string{"internal", "cmd", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				if saysCause[fn.Name.Name] && !says(fn) {
					t.Errorf("%s: %s makes an event and does not say its cause", rel, fn.Name.Name)
				}
				made := map[string]bool{} // variables set to an event with its cause
				ast.Inspect(fn, func(n ast.Node) bool {
					if as, ok := n.(*ast.AssignStmt); ok && len(as.Rhs) == 1 {
						if id, ok := as.Lhs[0].(*ast.Ident); ok && says(as.Rhs[0]) {
							made[id.Name] = true
						}
					}
					return true
				})
				ast.Inspect(fn, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || len(call.Args) != 1 {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "Publish" && sel.Sel.Name != "publish" {
						return true
					}
					seen++
					id, _ := call.Args[0].(*ast.Ident)
					if !says(call.Args[0]) && !(id != nil && made[id.Name]) && !handsOn[filepath.ToSlash(rel)+" "+fn.Name.Name] && !sourceEvents(filepath.ToSlash(rel), f) {
						t.Errorf("%s: %s publishes an event and does not say who caused it: use Event.By", rel, fn.Name.Name)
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
	if seen < 25 {
		t.Fatalf("only %d places were seen to publish", seen)
	}
}

// sourceEvents reports a file that publishes sources.Events, which BusEvent
// makes bus events of: it does not even import the bus' NewEvent.
func sourceEvents(rel string, f *ast.File) bool {
	if rel == "internal/resources/watch.go" {
		return true
	}
	_, called := callsIn(f, f)
	return strings.HasPrefix(rel, "internal/sources/") && !slices.Contains(called, "bus.NewEvent")
}

func says(n ast.Node) (ok bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			ok = ok || x.Sel.Name == "By" || saysCause[x.Sel.Name]
		case *ast.Ident:
			ok = ok || saysCause[x.Name]
		}
		return true
	})
	return ok
}
