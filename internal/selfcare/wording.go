package selfcare

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"strconv"
	"strings"
)

// loud are the methods that log at error level or above.
var loud = map[string]bool{"Error": true, "Errorf": true, "Errorw": true, "Errorln": true,
	"DPanic": true, "Panic": true, "Panicf": true, "Panicw": true, "Fatal": true, "Fatalf": true, "Fatalw": true}

// stillLogged reports whether the source still logs the message of a fault as
// an error, and whether that is known: the source may not be at hand. A file
// that is gone logs nothing.
func stillLogged(code func(string) ([]byte, error), path, template string) (found, known bool) {
	if code == nil {
		return false, false
	}
	src, err := code(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, true
	}
	if err != nil {
		return false, false
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		return false, false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || found {
			return !found
		}
		fn, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		args := call.Args
		if fn.Sel.Name == "Check" && len(args) == 2 {
			// logger.Check(zapcore.ErrorLevel, "message")
			lvl, ok := args[0].(*ast.SelectorExpr)
			if !ok || !loud[strings.TrimSuffix(lvl.Sel.Name, "Level")] {
				return true
			}
			args = args[1:]
		} else if !loud[fn.Sel.Name] {
			return true
		}
		if len(args) == 0 {
			return true
		}
		if lit, ok := args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if s, err := strconv.Unquote(lit.Value); err == nil && Template(s) == template {
				found = true
			}
		}
		return true
	})
	return found, true
}
