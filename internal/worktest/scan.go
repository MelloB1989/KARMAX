// Package worktest holds the checks that run before a merge.
package worktest

import (
	"crypto/sha256"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Default is one thing a source tree does without being asked.
//
// Kind is one of:
//
//	recipe     a YAML file under a recipes folder
//	loop       a loopkit.Loop literal with a name
//	nil-on     a *bool field that is on when nil
//	env-on     an environment switch that is on when unset
//	env-check  a switch compared with both on and off words: a person looks
//	env        any other environment variable that is read
//	migration  a CREATE, ALTER or DROP statement
//	unread     a Go file that does not parse, so nothing in it was checked
type Default struct{ Kind, Key, Where string }

var (
	envName   = regexp.MustCompile(`^[A-Z][A-Z0-9_]+$`)
	envWriter = regexp.MustCompile(`(?i)set|save|put|write|expand`)
	docOn     = regexp.MustCompile(`(?i)\bdefaults? (to |is )?(true|on)\b|\b(true|on) by default\b|\b(nil|unset) (means|is) (true|on)\b`)
	ddl       = regexp.MustCompile(`^\s*(CREATE|ALTER|DROP)\s+(TABLE|INDEX|UNIQUE|VIEW|TRIGGER|VIRTUAL)\b`)

	onWords  = map[string]bool{"1": true, "on": true, "true": true, "yes": true, "enabled": true}
	offWords = map[string]bool{"0": true, "off": true, "false": true, "no": true, "disabled": true}
	skipDirs = map[string]bool{"testdata": true, "vendor": true, "node_modules": true, "third_party": true}
)

// Scan reads the source under dir and lists what it turns on by itself, sorted
// by kind and key. It leaves out tests and nested Go modules.
//
// It reads syntax, not types: two fields with one name are treated alike, and
// if either is on when nil, both are listed. A false alarm costs a line in a
// list; a miss costs a surprise in someone's deployment.
func Scan(dir string) ([]Default, error) {
	s := &scanner{fset: token.NewFileSet(), consts: map[string]string{}, onNames: map[string]bool{}, onFuncs: map[string]bool{}, env: map[string]*envUse{}}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if e.IsDir() {
			if rel == "." {
				return nil
			}
			if skipDirs[e.Name()] || strings.HasPrefix(e.Name(), ".") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		return s.file(p, rel)
	})
	if err != nil {
		return nil, err
	}
	for _, f := range s.files {
		s.evidence(f)
	}
	for _, f := range s.files {
		s.calls(f)
	}
	s.finish()
	sort.Slice(s.found, func(i, j int) bool {
		a, b := s.found[i], s.found[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Where < b.Where
	})
	var out []Default
	for _, d := range s.found {
		if n := len(out); n > 0 && out[n-1].Kind == d.Kind && out[n-1].Key == d.Key {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

// Added is what after has and before does not. Where is ignored, so code that
// only moved within its folder is not new.
func Added(before, after []Default) []Default {
	had := map[[2]string]bool{}
	for _, d := range before {
		had[[2]string{d.Kind, d.Key}] = true
	}
	var out []Default
	for _, d := range after {
		if !had[[2]string{d.Kind, d.Key}] {
			out = append(out, d)
		}
	}
	return out
}

type source struct {
	dir string
	ast *ast.File
}

type boolField struct {
	key, name, where string
	documentedOn     bool
}

type envUse struct {
	where   string
	on, off bool // compared with an on word, with an off word
	forced  bool // read through a helper that was passed true
}

type scanner struct {
	fset    *token.FileSet
	files   []source
	found   []Default
	fields  []boolField
	consts  map[string]string // "dir.name" to a string constant's value
	onNames map[string]bool   // field names read as on when nil
	onFuncs map[string]bool   // helpers that read their *bool argument that way
	env     map[string]*envUse
}

func (s *scanner) add(kind, key, where string) {
	s.found = append(s.found, Default{Kind: kind, Key: key, Where: where})
}

func (s *scanner) file(p, rel string) error {
	switch ext := path.Ext(rel); {
	case ext == ".yaml" || ext == ".yml":
		for _, part := range strings.Split(path.Dir(rel), "/") {
			if part == "recipes" {
				s.add("recipe", rel, rel)
				break
			}
		}
	case ext == ".sql":
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, stmt := range strings.Split(stripSQLComments(string(body)), ";") {
			s.migration(stmt, rel)
		}
	case ext == ".go" && !strings.HasSuffix(rel, "_test.go"):
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(s.fset, rel, body, parser.ParseComments)
		if err != nil {
			s.add("unread", rel, rel)
			return nil
		}
		s.files = append(s.files, source{dir: path.Dir(rel), ast: f})
	}
	return nil
}

func stripSQLComments(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "--") {
			lines[i] = ""
		}
	}
	return strings.Join(lines, "\n")
}

// migration records a schema statement under its text, spacing aside, so a
// changed statement is new and a moved one is not.
func (s *scanner) migration(stmt, where string) {
	if !ddl.MatchString(stmt) {
		return
	}
	text := strings.Join(strings.Fields(stmt), " ")
	head := []rune(text)
	if len(head) > 80 {
		head = head[:80]
	}
	s.add("migration", fmt.Sprintf("%s #%x", string(head), sha256.Sum256([]byte(text)))[:len(string(head))+10], where)
}

func (s *scanner) where(n ast.Node) string {
	p := s.fset.Position(n.Pos())
	return p.Filename + ":" + strconv.Itoa(p.Line)
}

func (s *scanner) text(n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, s.fset, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// evidence is the first pass: constants, *bool fields, loops, statements, and
// every place a nil *bool is taken to mean on.
func (s *scanner) evidence(f source) {
	for _, decl := range f.ast.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, spec := range g.Specs {
				v := spec.(*ast.ValueSpec)
				for i, name := range v.Names {
					if i < len(v.Values) {
						if text, ok := literal(v.Values[i]); ok {
							s.consts[f.dir+"."+name.Name] = text
						}
					}
				}
			}
		}
		owner := "_"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			owner = fn.Name.Name
		}
		s.structs(f, decl, owner)
	}

	ast.Inspect(f.ast, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if text, ok := literal(n); ok {
				s.migration(text, s.where(n))
			}
		case *ast.CompositeLit:
			s.loops(f, n)
		case *ast.FuncDecl:
			if n.Body != nil {
				s.nilReads(n.Name.Name, n.Type, n.Body)
			}
		case *ast.AssignStmt: // allowed := func(p *bool) bool { … }
			for i, r := range n.Rhs {
				if fn, ok := r.(*ast.FuncLit); ok && i < len(n.Lhs) {
					if id, ok := n.Lhs[i].(*ast.Ident); ok {
						s.nilReads(id.Name, fn.Type, fn.Body)
					}
				}
			}
		}
		return true
	})
}

// structs records the *bool fields of every struct under n. A struct without a
// name goes under the function or type it is written in.
func (s *scanner) structs(f source, n ast.Node, owner string) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			s.structs(f, n.Type, n.Name.Name)
			return false
		case *ast.StructType:
			for _, field := range n.Fields.List {
				if star, ok := field.Type.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok && id.Name == "bool" {
						doc := strings.Join(strings.Fields(field.Doc.Text()+" "+field.Comment.Text()), " ")
						for _, name := range field.Names {
							s.fields = append(s.fields, boolField{
								key: f.dir + "." + owner + "." + name.Name, name: name.Name,
								where: s.where(name), documentedOn: docOn.MatchString(doc),
							})
						}
					}
				}
			}
		}
		return true
	})
}

func (s *scanner) loops(f source, lit *ast.CompositeLit) {
	kind := lit.Type
	elems := []ast.Expr{lit}
	if arr, ok := kind.(*ast.ArrayType); ok { // []loopkit.Loop{{…}, {…}}
		kind, elems = arr.Elt, nil
		for _, e := range lit.Elts {
			if c, ok := e.(*ast.CompositeLit); ok && c.Type == nil {
				elems = append(elems, c)
			}
		}
	}
	sel, ok := kind.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Loop" || s.text(sel.X) != "loopkit" {
		return
	}
	for _, e := range elems {
		for _, part := range e.(*ast.CompositeLit).Elts {
			if kv, ok := part.(*ast.KeyValueExpr); ok && s.text(kv.Key) == "Name" {
				s.add("loop", f.dir+": "+s.text(kv.Value), s.where(e))
			}
		}
	}
}

// nilReads finds the ways a nil *bool is read as true inside one function.
func (s *scanner) nilReads(fname string, sig *ast.FuncType, body *ast.BlockStmt) {
	params := map[string]bool{}
	for _, p := range sig.Params.List {
		if s.text(p.Type) == "*bool" {
			for _, name := range p.Names {
				params[name.Name] = true
			}
		}
	}
	mark := func(e ast.Expr) {
		switch e := ast.Unparen(e).(type) {
		case *ast.SelectorExpr:
			s.onNames[e.Sel.Name] = true
		case *ast.Ident:
			if params[e.Name] {
				s.onFuncs[fname] = true
			}
		}
	}
	startsTrue := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			// x == nil || *x, and x != nil && !*x
			if n.Op != token.LOR && n.Op != token.LAND {
				return true
			}
			cmp, want := token.EQL, "*"
			if n.Op == token.LAND {
				cmp, want = token.NEQ, "!*"
			}
			parts := flatten(n, n.Op)
			for _, a := range parts {
				x := nilCompared(a, cmp)
				if x == nil {
					continue
				}
				for _, b := range parts {
					if s.text(b) == want+s.text(x) {
						mark(x)
					}
				}
			}
		case *ast.AssignStmt:
			for i, r := range n.Rhs {
				if i < len(n.Lhs) && isTrue(r) {
					startsTrue[s.text(n.Lhs[i])] = true
				}
			}
		case *ast.KeyValueExpr: // Settings{Chat: true}, overwritten below
			if isTrue(n.Value) {
				startsTrue["."+s.text(n.Key)] = true
			}
		case *ast.BlockStmt:
			for i, stmt := range n.List {
				cond, ok := stmt.(*ast.IfStmt)
				if !ok {
					continue
				}
				if x := nilCompared(cond.Cond, token.EQL); x != nil && setsTrue(cond.Body) {
					mark(x)
				}
				x := nilCompared(cond.Cond, token.NEQ)
				if x == nil {
					continue
				}
				for _, in := range cond.Body.List {
					switch in := in.(type) {
					case *ast.ReturnStmt: // if x != nil { return *x }; return true
						if len(in.Results) == 1 && s.text(in.Results[0]) == "*"+s.text(x) && i+1 < len(n.List) && returnsTrue(n.List[i+1]) {
							mark(x)
						}
					case *ast.AssignStmt: // v := true; if x != nil { v = *x }
						if len(in.Lhs) == 1 && len(in.Rhs) == 1 && s.text(in.Rhs[0]) == "*"+s.text(x) {
							lhs := s.text(in.Lhs[0])
							if startsTrue[lhs] || startsTrue[lhs[strings.LastIndex(lhs, ".")+1:]] || (strings.Contains(lhs, ".") && startsTrue[lhs[strings.LastIndex(lhs, "."):]]) {
								mark(x)
							}
						}
					}
				}
			}
		}
		return true
	})
}

func flatten(e ast.Expr, op token.Token) []ast.Expr {
	e = ast.Unparen(e)
	if b, ok := e.(*ast.BinaryExpr); ok && b.Op == op {
		return append(flatten(b.X, op), flatten(b.Y, op)...)
	}
	return []ast.Expr{e}
}

// nilCompared is x when e is "x op nil".
func nilCompared(e ast.Expr, op token.Token) ast.Expr {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	if !ok || b.Op != op {
		return nil
	}
	if id, ok := b.Y.(*ast.Ident); ok && id.Name == "nil" {
		return b.X
	}
	return nil
}

func isTrue(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "true"
}

func returnsTrue(s ast.Stmt) bool {
	r, ok := s.(*ast.ReturnStmt)
	return ok && len(r.Results) == 1 && isTrue(r.Results[0])
}

func setsTrue(b *ast.BlockStmt) bool {
	for _, s := range b.List {
		if a, ok := s.(*ast.AssignStmt); ok && len(a.Rhs) == 1 && isTrue(a.Rhs[0]) {
			return true
		}
		if returnsTrue(s) {
			return true
		}
	}
	return false
}

func calleeName(c *ast.CallExpr) string {
	switch fn := c.Fun.(type) {
	case *ast.Ident:
		return fn.Name
	case *ast.SelectorExpr:
		return fn.Sel.Name
	}
	return ""
}

// calls is the second pass: helpers given a *bool field, and environment reads.
func (s *scanner) calls(f source) {
	for _, decl := range f.ast.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			passedTrue := false
			for _, a := range call.Args {
				passedTrue = passedTrue || isTrue(a)
			}
			if passedTrue || s.onFuncs[calleeName(call)] { // boolOr(c.Chat, true), allowed(r.Merge)
				for _, a := range call.Args {
					if sel, ok := a.(*ast.SelectorExpr); ok {
						s.onNames[sel.Sel.Name] = true
					}
				}
			}
			if name := s.envRead(f, call); name != "" {
				u := s.env[name]
				if u == nil {
					u = &envUse{where: s.where(call)}
					s.env[name] = u
				}
				on, off := s.compared(decl, call)
				if (off && !on || passedTrue) && !u.forced && !(u.off && !u.on) {
					u.where = s.where(call)
				}
				u.on, u.off, u.forced = u.on || on, u.off || off, u.forced || passedTrue
			}
			return true
		})
	}
}

// envRead is the variable a call reads, or "" when it reads none. A name built
// at run time keeps its fixed start: "APP_" + x is APP_*.
func (s *scanner) envRead(f source, call *ast.CallExpr) string {
	fn := calleeName(call)
	if !strings.Contains(strings.ToLower(fn), "env") || envWriter.MatchString(fn) {
		return ""
	}
	for _, a := range call.Args {
		suffix := ""
		for {
			b, ok := a.(*ast.BinaryExpr)
			if !ok || b.Op != token.ADD {
				break
			}
			a, suffix = b.X, "*"
		}
		text, ok := literal(a)
		if id, isIdent := a.(*ast.Ident); !ok && isIdent {
			text = s.consts[f.dir+"."+id.Name]
		}
		if envName.MatchString(text) {
			return text + suffix
		}
	}
	return ""
}

// compared says which words the value read by call is compared with, directly
// or through the variables it is assigned to.
func (s *scanner) compared(decl ast.Decl, call *ast.CallExpr) (on, off bool) {
	carriers := map[*ast.Object]bool{}
	carries := func(e ast.Node) bool {
		hit := false
		ast.Inspect(e, func(n ast.Node) bool {
			if n == ast.Node(call) {
				hit = true
			}
			if id, ok := n.(*ast.Ident); ok && id.Obj != nil && carriers[id.Obj] {
				hit = true
			}
			return !hit
		})
		return hit
	}
	for grew := true; grew; { // v := os.Getenv(…); w := strings.ToLower(v)
		grew = false
		ast.Inspect(decl, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for i, l := range a.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok || id.Obj == nil || carriers[id.Obj] {
					continue
				}
				r := a.Rhs[0]
				if len(a.Rhs) == len(a.Lhs) {
					r = a.Rhs[i]
				}
				if _, isFunc := r.(*ast.FuncLit); !isFunc && carriesString(r) && carries(r) {
					carriers[id.Obj], grew = true, true
				}
			}
			return true
		})
	}
	word := func(e ast.Expr) {
		if text, ok := literal(e); ok {
			text = strings.ToLower(text)
			on, off = on || onWords[text], off || offWords[text]
		}
	}
	pair := func(a, b ast.Expr) {
		if carries(a) {
			word(b)
		}
		if carries(b) {
			word(a)
		}
	}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if n.Op == token.EQL || n.Op == token.NEQ {
				pair(n.X, n.Y)
			}
		case *ast.CallExpr:
			if calleeName(n) == "EqualFold" && len(n.Args) == 2 {
				pair(n.Args[0], n.Args[1])
			}
		case *ast.SwitchStmt:
			if n.Tag != nil && carries(n.Tag) {
				for _, c := range n.Body.List {
					for _, e := range c.(*ast.CaseClause).List {
						word(e)
					}
				}
			}
		}
		return true
	})
	return on, off
}

// carriesString is false for a comparison: its result is a bool, and what that
// is compared with later says nothing about the variable.
func carriesString(e ast.Expr) bool {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	return !ok || b.Op == token.ADD
}

func (s *scanner) finish() {
	for _, f := range s.fields {
		if f.documentedOn || s.onNames[f.name] {
			s.add("nil-on", f.key, f.where)
		}
	}
	for name, u := range s.env {
		switch {
		case u.forced || u.off && !u.on:
			s.add("env-on", name, u.where)
		case u.off && u.on:
			s.add("env-check", name, u.where)
		default:
			s.add("env", name, u.where)
		}
	}
}

func literal(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	text, err := strconv.Unquote(lit.Value)
	return text, err == nil
}
