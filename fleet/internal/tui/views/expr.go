package views

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// The where language: field names, string/number/bool/null literals, lists,
// ==, !=, <, <=, >, >=, in, contains, matches "re", !, && and ||, with
// parentheses. It reads a row and calls nothing.
//
// Null: a missing field, an explicit null and "" are one empty value. They
// equal each other, so x == null and x == "" both mean x is empty. <, <=, >
// and >= are false when either side is empty, or when one side is a number
// and the other is not. Sorting puts empty values first.

// Limits on an expression.
const (
	MaxExprLen   = 4096
	MaxExprDepth = 32
)

// Expr is a compiled where expression.
type Expr struct {
	src  string
	root node
}

// Row is one item: field names to values as JSON decodes them (string,
// float64, bool, nil, []any, map[string]any), or time and duration values.
type Row = map[string]any

func (e *Expr) String() string { return e.src }

// Match reports whether row satisfies the expression.
func (e *Expr) Match(row Row) bool {
	if e == nil {
		return true
	}
	return truthy(e.root.eval(row))
}

type node interface{ eval(Row) any }

type (
	lit   struct{ v any }
	field struct{ name string }
	list  struct{ items []node }
	not   struct{ x node }
	logic struct {
		and  bool
		l, r node
	}
	compare struct {
		op   string
		l, r node
	}
	match struct {
		l  node
		re *regexp.Regexp
	}
)

func (n lit) eval(Row) any     { return n.v }
func (n field) eval(r Row) any { return Lookup(r, n.name) }
func (n list) eval(r Row) any {
	out := make([]any, len(n.items))
	for i, x := range n.items {
		out[i] = x.eval(r)
	}
	return out
}
func (n not) eval(r Row) any { return !truthy(n.x.eval(r)) }
func (n logic) eval(r Row) any {
	if n.and {
		return truthy(n.l.eval(r)) && truthy(n.r.eval(r))
	}
	return truthy(n.l.eval(r)) || truthy(n.r.eval(r))
}
func (n match) eval(r Row) any {
	v := n.l.eval(r)
	if v == nil {
		return false
	}
	return n.re.MatchString(Text(v))
}
func (n compare) eval(r Row) any {
	a, b := n.l.eval(r), n.r.eval(r)
	switch n.op {
	case "==":
		return equal(a, b)
	case "!=":
		return !equal(a, b)
	case "<", "<=", ">", ">=":
		c, ok := order(a, b)
		switch {
		case !ok:
			return false
		case n.op == "<":
			return c < 0
		case n.op == "<=":
			return c <= 0
		case n.op == ">":
			return c > 0
		}
		return c >= 0
	case "in":
		return contains(b, a)
	case "contains":
		return contains(a, b)
	}
	return false
}

// Lookup is row's field name; a dotted name reaches into nested objects when
// the row has no field of that exact name.
func Lookup(r Row, name string) any {
	if v, ok := r[name]; ok {
		return v
	}
	var cur any = r
	for part := range strings.SplitSeq(name, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	if f, ok := number(v); ok {
		return f != 0
	}
	return true
}

// number is v as a number: a number, a numeric string, or a duration in
// seconds.
func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x)
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case time.Duration:
		return x.Seconds(), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// Text is v as shown and compared as a string.
func Text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case time.Time:
		return x.UTC().Format(time.RFC3339)
	case time.Duration:
		return x.String()
	case []any, map[string]any:
		b, _ := json.Marshal(x)
		return string(b)
	}
	return fmt.Sprint(v)
}

func equal(a, b any) bool {
	if empty(a) || empty(b) {
		return empty(a) && empty(b)
	}
	if x, ok := a.(bool); ok {
		y, ok := b.(bool)
		return ok && x == y
	}
	if _, ok := b.(bool); ok {
		return false
	}
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return x == y
		}
	}
	return Text(a) == Text(b)
}

// empty is whether v is null, missing or "".
func empty(v any) bool {
	s, ok := v.(string)
	return v == nil || ok && s == ""
}

// order compares a and b for <, <=, > and >=: as numbers, times or text
// when both are; not at all (false) otherwise.
func order(a, b any) (int, bool) {
	if empty(a) || empty(b) {
		return 0, false
	}
	x, xn := number(a)
	y, yn := number(b)
	switch {
	case xn && yn:
		return cmpFloat(x, y), true
	case xn || yn:
		return 0, false
	}
	ta, at := a.(time.Time)
	tb, bt := b.(time.Time)
	switch {
	case at && bt:
		return ta.Compare(tb), true
	case at || bt:
		return 0, false
	}
	return strings.Compare(Text(a), Text(b)), true
}

func cmpFloat(x, y float64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// Compare orders two values: numerically when both are numbers, else as
// text. Empty values sort first.
func Compare(a, b any) int {
	switch ea, eb := empty(a), empty(b); {
	case ea && eb:
		return 0
	case ea:
		return -1
	case eb:
		return 1
	}
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return cmpFloat(x, y)
		}
	}
	if x, ok := a.(time.Time); ok {
		if y, ok := b.(time.Time); ok {
			return x.Compare(y)
		}
	}
	return strings.Compare(Text(a), Text(b))
}

// contains is whether hay (a list or a string) holds needle.
func contains(hay, needle any) bool {
	switch h := hay.(type) {
	case []any:
		for _, x := range h {
			if equal(x, needle) {
				return true
			}
		}
		return false
	case nil:
		return false
	case map[string]any:
		_, ok := h[Text(needle)]
		return ok
	}
	return strings.Contains(Text(hay), Text(needle))
}

// Compile parses a where expression.
func Compile(src string) (*Expr, error) {
	if len(src) > MaxExprLen {
		return nil, fmt.Errorf("longer than %d bytes", MaxExprLen)
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	n, err := p.or(0)
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tEOF {
		return nil, fmt.Errorf("at %d: unexpected %s", t.pos+1, t)
	}
	return &Expr{src: src, root: n}, nil
}

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tString
	tNumber
	tOp
)

type token struct {
	kind tokKind
	text string
	pos  int
	num  float64
}

func (t token) String() string {
	switch t.kind {
	case tEOF:
		return "end of expression"
	case tString:
		return strconv.Quote(t.text)
	}
	return fmt.Sprintf("%q", t.text)
}

func lex(s string) ([]token, error) {
	var toks []token
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '"' || c == '\'':
			var b strings.Builder
			j := i + 1
			for ; j < len(s) && s[j] != c; j++ {
				if s[j] == '\\' && j+1 < len(s) {
					j++
					switch s[j] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					case '"', '\'', '\\':
						b.WriteByte(s[j])
					default:
						// \d, \. and the like stay for matches
						b.WriteByte('\\')
						b.WriteByte(s[j])
					}
					continue
				}
				b.WriteByte(s[j])
			}
			if j >= len(s) {
				return nil, fmt.Errorf("at %d: unclosed string", i+1)
			}
			toks = append(toks, token{kind: tString, text: b.String(), pos: i})
			i = j + 1
		case c >= '0' && c <= '9' || c == '-' && i+1 < len(s) && (s[i+1] >= '0' && s[i+1] <= '9' || s[i+1] == '.') || c == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			j := i + 1
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' || s[j] == 'e' || s[j] == 'E' || (s[j] == '-' || s[j] == '+') && (s[j-1] == 'e' || s[j-1] == 'E')) {
				j++
			}
			f, err := strconv.ParseFloat(s[i:j], 64)
			if err != nil || math.IsInf(f, 0) {
				return nil, fmt.Errorf("at %d: bad number %q", i+1, s[i:j])
			}
			toks = append(toks, token{kind: tNumber, text: s[i:j], pos: i, num: f})
			i = j
		case c == '_' || c < 0x80 && unicode.IsLetter(rune(c)):
			j := i + 1
			for j < len(s) && (s[j] == '_' || s[j] == '-' || s[j] == '.' || s[j] < 0x80 && (unicode.IsLetter(rune(s[j])) || unicode.IsDigit(rune(s[j])))) {
				j++
			}
			toks = append(toks, token{kind: tIdent, text: s[i:j], pos: i})
			i = j
		default:
			op := ""
			for _, o := range []string{"&&", "||", "==", "!=", "<=", ">=", "<", ">", "!", "(", ")", "[", "]", ","} {
				if strings.HasPrefix(s[i:], o) {
					op = o
					break
				}
			}
			if op == "" {
				return nil, fmt.Errorf("at %d: unexpected %q", i+1, string(rune(c)))
			}
			toks = append(toks, token{kind: tOp, text: op, pos: i})
			i += len(op)
		}
	}
	return append(toks, token{kind: tEOF, pos: len(s)}), nil
}

type parser struct {
	toks []token
	i    int
}

func (p *parser) peek() token { return p.toks[p.i] }
func (p *parser) next() token {
	t := p.toks[p.i]
	if t.kind != tEOF {
		p.i++
	}
	return t
}
func (p *parser) isOp(s string) bool {
	t := p.peek()
	return t.kind == tOp && t.text == s
}

func (p *parser) deep(d int) error {
	if d > MaxExprDepth {
		return fmt.Errorf("at %d: nested deeper than %d", p.peek().pos+1, MaxExprDepth)
	}
	return nil
}

func (p *parser) or(d int) (node, error) {
	if err := p.deep(d); err != nil {
		return nil, err
	}
	l, err := p.and(d)
	for err == nil && p.isOp("||") {
		p.next()
		var r node
		if r, err = p.and(d); err == nil {
			l = logic{and: false, l: l, r: r}
		}
	}
	return l, err
}

func (p *parser) and(d int) (node, error) {
	l, err := p.unary(d)
	for err == nil && p.isOp("&&") {
		p.next()
		var r node
		if r, err = p.unary(d); err == nil {
			l = logic{and: true, l: l, r: r}
		}
	}
	return l, err
}

func (p *parser) unary(d int) (node, error) {
	if err := p.deep(d); err != nil {
		return nil, err
	}
	if p.isOp("!") {
		p.next()
		x, err := p.unary(d + 1)
		if err != nil {
			return nil, err
		}
		return not{x}, nil
	}
	return p.cmp(d)
}

func (p *parser) cmp(d int) (node, error) {
	l, err := p.primary(d)
	if err != nil {
		return nil, err
	}
	t := p.peek()
	op := ""
	switch {
	case t.kind == tOp && (t.text == "==" || t.text == "!=" || t.text == "<" || t.text == "<=" || t.text == ">" || t.text == ">="):
		op = t.text
	case t.kind == tIdent && (t.text == "in" || t.text == "contains" || t.text == "matches"):
		op = t.text
	default:
		return l, nil
	}
	p.next()
	if op == "matches" {
		rt := p.next()
		if rt.kind != tString {
			return nil, fmt.Errorf("at %d: matches takes a quoted regular expression", rt.pos+1)
		}
		re, err := regexp.Compile(rt.text)
		if err != nil {
			return nil, fmt.Errorf("at %d: bad regular expression: %v", rt.pos+1, err)
		}
		return match{l: l, re: re}, nil
	}
	r, err := p.primary(d)
	if err != nil {
		return nil, err
	}
	return compare{op: op, l: l, r: r}, nil
}

func (p *parser) primary(d int) (node, error) {
	if err := p.deep(d); err != nil {
		return nil, err
	}
	t := p.next()
	switch t.kind {
	case tString:
		return lit{t.text}, nil
	case tNumber:
		return lit{t.num}, nil
	case tIdent:
		switch t.text {
		case "true":
			return lit{true}, nil
		case "false":
			return lit{false}, nil
		case "null", "nil":
			return lit{nil}, nil
		case "in", "contains", "matches":
			return nil, fmt.Errorf("at %d: %q needs a value before it", t.pos+1, t.text)
		}
		return field{t.text}, nil
	case tOp:
		switch t.text {
		case "(":
			n, err := p.or(d + 1)
			if err != nil {
				return nil, err
			}
			if !p.isOp(")") {
				return nil, fmt.Errorf("at %d: expected ) but found %s", p.peek().pos+1, p.peek())
			}
			p.next()
			return n, nil
		case "[":
			var items []node
			for !p.isOp("]") {
				if len(items) > 0 {
					if !p.isOp(",") {
						return nil, fmt.Errorf("at %d: expected , or ] but found %s", p.peek().pos+1, p.peek())
					}
					p.next()
					if p.isOp("]") {
						break
					}
				}
				x, err := p.primary(d + 1)
				if err != nil {
					return nil, err
				}
				items = append(items, x)
			}
			p.next()
			return list{items}, nil
		}
	}
	return nil, fmt.Errorf("at %d: unexpected %s", t.pos+1, t)
}
