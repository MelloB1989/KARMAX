package views

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Shadows and filters are the costly part of css: a phone paints each of them
// again for each element that has one, over an area that grows with its
// lengths. So their lengths, how many stand together, and the number of
// elements that carry one all have a limit, and they are written in a form of
// which all three can be read.
const (
	maxEffectPx = 64 // a length in a shadow or a blur
	maxEffects  = 4  // shadows or functions in one declaration
	maxNested   = 4  // functions of filters that lie in each other, together
	maxCarriers = 40 // elements with a shadow or a filter in a view
)

// element is one of the page's, in the order they open.
type element struct {
	tag     string
	classes []string
	size    int // how many it is with all that is in it
}

// inlineStyle is the style attribute of the element number of.
type inlineStyle struct {
	of    int
	css   string
	where func(int) string
}

// reach is an upper limit of how many elements something is given to: the
// elements themselves, and with all that is in them.
type reach struct{ own, within int }

// filters is what one element has of them, for itself and for the boxes css
// makes in it (::before): filter and backdrop-filter of each. Of several rules
// for one of these the browser takes one, so only the longest counts.
type filters [4]struct {
	functions int
	name      string
	where     func() string
}

// The page's own elements count from 0; these two are around them.
const (
	theHTML = -2
	theBody = -1
)

// effects judges the shadows and filters of a page that the other checks have
// passed: brackets are in pairs, texts are closed, and there is no backslash.
type effects struct {
	r        *Refusal
	names    map[string]reach // by tag and by "." with a class, in small letters
	els      []element
	at       map[string][]int // where in els a name stands, by the same names
	filters  map[int]*filters // by element
	all      int
	carriers int
	full     bool
	// notColours are the variables that are given something other than one
	// plain colour, and uses where a shadow takes its colour from a variable.
	notColours map[string]bool
	uses       []colourUse
}

type colourUse struct {
	name, property string
	where          func() string
}

func checkEffects(r *Refusal, css string, els []element, styles []inlineStyle) {
	e := &effects{r: r, names: map[string]reach{}, els: els, at: map[string][]int{}, filters: map[int]*filters{}, all: len(els) + 2, notColours: map[string]bool{}} // 2: html and body
	for name := range designNotColours() {
		e.notColours[name] = true
	}
	for i, el := range els {
		for _, name := range append([]string{el.tag}, el.classes...) {
			e.at[name] = append(e.at[name], i)
			n := e.names[name]
			e.names[name] = reach{n.own + 1, n.within + el.size}
		}
	}
	e.block(blank(css), 0, len(css), within{where: func(at int) string { return line("css", css, at) }})
	for _, s := range styles {
		if r.full() {
			return
		}
		to := reach{1, els[s.of].size}
		e.block(blank(s.css), 0, len(s.css), within{style: true, where: s.where, to: func() reach { return to }, of: s.of})
	}
	e.nested()
	for _, u := range e.uses {
		if e.notColours[u.name] {
			r.add(u.where(), "%s takes its colour from %s, which is not one plain colour; write the colour itself, or a variable of the design system like var(--k-accent).", u.property, u.name)
		}
	}
}

// designNotColours are the variables of the design system that are no colour.
var designNotColours = sync.OnceValue(func() map[string]bool {
	e := &effects{r: &Refusal{}, notColours: map[string]bool{}}
	e.block(blank(Design), 0, len(Design), within{where: func(int) string { return "" }})
	return e.notColours
})

// blank is css with each comment made spaces and each text in quotes made x,
// every other letter in its place.
func blank(css string) string {
	b := []byte(css)
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '/' && i+1 < len(b) && b[i+1] == '*':
			end := strings.Index(css[i+2:], "*/") + i + 4
			for ; i < end; i++ {
				b[i] = ' '
			}
			i--
		case b[i] == '"' || b[i] == '\'':
			for quote := b[i]; i+1 < len(b) && b[i+1] != quote; i++ {
				b[i+1] = 'x'
			}
			i++
		}
	}
	return string(b)
}

// within is where a block of css stands.
type within struct {
	style  bool // in a rule: declarations stand here
	nested bool // in a rule within a rule
	frames bool // in @keyframes
	where  func(at int) string
	to     func() reach // the elements of the rule
	head   string       // the selector of the rule, "" in a style attribute
	of     int          // the element of a style attribute
}

// block reads the statements of css from one place to another, as a browser
// parts them: each ends with a ; or with a block of its own.
func (e *effects) block(css string, from, to int, in within) {
	for at := from; at < to && !e.r.full(); {
		for at < to && strings.IndexByte(" \t\r\n;", css[at]) >= 0 {
			at++
		}
		if at == to {
			return
		}
		// The value of a variable may hold a block; it is no rule then.
		variable := in.style && strings.HasPrefix(css[at:to], "--")
		end, deep := at, 0
		for ; end < to; end++ {
			c := css[end]
			if deep == 0 && (c == ';' || c == '{' && !variable) {
				break
			}
			if strings.IndexByte("([{", c) >= 0 {
				deep++
			} else if strings.IndexByte(")]}", c) >= 0 {
				deep--
			}
		}
		if end == to || css[end] == ';' {
			if in.style {
				e.declaration(css[at:end], at, in)
			}
			at = end + 1
			continue
		}
		head, start := css[at:end], end+1
		for deep = 1; deep > 0; {
			end++
			if css[end] == '{' {
				deep++
			} else if css[end] == '}' {
				deep--
			}
		}
		inner := in
		switch {
		case head[0] == '@':
			inner.frames = in.frames || strings.HasPrefix(strings.ToLower(head), "@keyframes")
		default:
			inner.style, inner.nested, inner.head = true, in.style, head
			inner.to = sync.OnceValue(func() reach { return e.selected(head) })
		}
		e.block(css, start, end, inner)
		at = end + 1
	}
}

var (
	important = regexp.MustCompile(`(?i)\s*!\s*important\s*$`)
	vendor    = regexp.MustCompile(`^-(webkit|moz|ms|o)-`)
	pixels    = regexp.MustCompile(`(?i)^[+-]?(\d+(?:\.\d+)?|\.\d+)(px)?$`)
	colour    = regexp.MustCompile(`(?is)^(#[0-9a-f]{3,8}|[a-z]+|(rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(.*\))$`)
	colourVar = regexp.MustCompile(`(?i)^var\(\s*(--[^\s,()]+)\s*\)$`)
	function  = regexp.MustCompile(`(?is)^([a-z][a-z-]*)\((.*)\)$`)
)

func (e *effects) declaration(s string, at int, in within) {
	name, value, ok := strings.Cut(s, ":")
	if !ok {
		return
	}
	name, value = strings.TrimSpace(name), strings.TrimSpace(important.ReplaceAllString(value, ""))
	if strings.HasPrefix(name, "--") {
		if !colour.MatchString(value) || len(parts(value)) != 1 {
			e.notColours[name] = true
		}
		return
	}
	name = strings.ToLower(name)
	property := vendor.ReplaceAllString(name, "")
	var why string
	switch {
	case in.frames:
		why = "may not stand in @keyframes; move opacity or transform"
	case in.nested:
		why = "may not stand in a rule within a rule; write that rule by itself"
	}
	switch property {
	case "all":
		e.r.add(in.where(at), "all is not allowed; name the properties you mean.")
		return
	case "box-shadow", "text-shadow":
		if strings.EqualFold(value, "none") {
			return
		}
		shadows := split(value, ',')
		if why == "" && len(shadows) > maxEffects {
			why = "has " + strconv.Itoa(len(shadows)) + " shadows, and " + strconv.Itoa(maxEffects) + " is the most"
		}
		for _, one := range shadows {
			if why == "" {
				why = e.shadow(one, name, at, in)
			}
		}
	case "filter", "backdrop-filter":
		if strings.EqualFold(value, "none") {
			return
		}
		if why == "" {
			why = e.filter(value, name, at, in)
		}
	default:
		return
	}
	if why != "" {
		e.r.add(in.where(at), "%s %s.", name, why)
		return
	}
	n := in.to().own
	if property == "text-shadow" { // what is in an element has it too
		n = in.to().within
	}
	if e.carriers += n; e.carriers > maxCarriers && !e.full {
		e.full = true
		e.r.add(in.where(at), "with this %s up to %d elements have a shadow or a filter, and %d is the most; give it to fewer, by a class of their own.", name, e.carriers, maxCarriers)
	}
	if (property == "filter" || property == "backdrop-filter") && !e.full { // so there are few of them
		e.note(property, name, len(parts(value)), at, in)
	}
}

// note keeps for each element of a rule that it has a filter of so many functions.
func (e *effects) note(property, name string, functions, at int, in within) {
	give := func(el int, made bool) {
		has := e.filters[el]
		if has == nil {
			has = &filters{}
			e.filters[el] = has
		}
		slot := &has[0]
		if property == "backdrop-filter" {
			slot = &has[1]
		}
		if made {
			slot = &has[2]
			if property == "backdrop-filter" {
				slot = &has[3]
			}
		}
		if functions > slot.functions {
			slot.functions, slot.name, slot.where = functions, name, func() string { return in.where(at) }
		}
	}
	if in.head == "" {
		give(in.of, false)
		return
	}
	for _, one := range split(strings.ToLower(in.head), ',') {
		t := targetOf(one)
		if t.root != "body" && (t.root == "html" || t.names == nil) {
			give(theHTML, t.made)
		}
		if t.root != "html" && (t.root == "body" || t.names == nil) {
			give(theBody, t.made)
		}
		if t.root != "" {
			continue
		}
		if t.names == nil {
			for i := range e.els {
				give(i, t.made)
			}
			continue
		}
		for _, i := range e.at[t.names[0]] {
			if el := e.els[i]; !slices.ContainsFunc(t.names, func(n string) bool { return n != el.tag && !slices.Contains(el.classes, n) }) {
				give(i, t.made)
			}
		}
	}
}

// nested refuses filters that lie in each other when they have too many
// functions together: a phone paints all that is in an element once more for
// each filter around it.
func (e *effects) nested() {
	if e.full || len(e.filters) == 0 {
		return
	}
	type around struct{ end, functions int }
	open := []around{{len(e.els), 0}}
	visit := func(el, end int) bool {
		has := e.filters[el]
		if has == nil {
			return true
		}
		outer := open[len(open)-1].functions
		own := outer + has[0].functions + has[1].functions
		if sum := own + has[2].functions + has[3].functions; sum > maxNested {
			for i := len(has) - 1; i >= 0; i-- {
				if has[i].functions > 0 {
					e.r.add(has[i].where(), "with this %s, filters that lie in each other have up to %d functions together, and %d is the most; take the filter off the outer or the inner element.", has[i].name, sum, maxNested)
					return false
				}
			}
		}
		open = append(open, around{end, own})
		return true
	}
	if !visit(theHTML, len(e.els)) || !visit(theBody, len(e.els)) {
		return
	}
	for i, el := range e.els {
		for len(open) > 1 && open[len(open)-1].end <= i {
			open = open[:len(open)-1]
		}
		if !visit(i, i+el.size) {
			return
		}
	}
}

const (
	shadowForm = "takes two to four lengths in px, up to 64 each, and one plain colour, like 0 2px 12px rgb(0 0 0 / .2); no calc, and var only for the colour"
	filterForm = "takes up to 4 functions written out, like blur(12px) saturate(1.2); no var in place of one"
)

// shadow says what is wrong with one shadow, "" when nothing is.
func (e *effects) shadow(s, property string, at int, in within) string {
	lengths, colours := 0, 0
	for _, p := range parts(s) {
		if ok, isLength := length(p); isLength {
			if lengths++; !ok {
				return shadowForm
			}
			continue
		}
		if m := colourVar.FindStringSubmatch(p); m != nil {
			e.uses = append(e.uses, colourUse{m[1], property, func() string { return in.where(at) }})
		} else if strings.EqualFold(p, "inset") {
			continue
		} else if !colour.MatchString(p) {
			return shadowForm
		}
		colours++
	}
	if lengths < 2 || lengths > 4 || colours > 1 {
		return shadowForm
	}
	return ""
}

// filter says what is wrong with the value of a filter, "" when nothing is.
func (e *effects) filter(value, property string, at int, in within) string {
	all := parts(value)
	if len(all) > maxEffects {
		return filterForm
	}
	for _, p := range all {
		m := function.FindStringSubmatch(p)
		if m == nil {
			return filterForm
		}
		switch strings.ToLower(m[1]) {
		case "var":
			return filterForm
		case "blur":
			if ok, _ := length(strings.TrimSpace(m[2])); !ok && strings.TrimSpace(m[2]) != "" {
				return "takes blur() with a length in px up to 64, like blur(12px); no calc and no var"
			}
		case "drop-shadow":
			if why := e.shadow(m[2], property, at, in); why != "" {
				return "with drop-shadow() " + why
			}
		}
	}
	return ""
}

// length reads a length in px; ok says that it is not too long.
func length(s string) (ok, isLength bool) {
	m := pixels.FindStringSubmatch(s)
	if m == nil {
		return false, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	return err == nil && n <= maxEffectPx && (m[2] != "" || n == 0), true
}

// split parts a value at a letter that stands in no bracket.
func split(s string, by byte) []string {
	var out []string
	from, deep := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case strings.IndexByte("([{", c) >= 0:
			deep++
		case strings.IndexByte(")]}", c) >= 0:
			deep--
		case c == by && deep == 0:
			out = append(out, s[from:i])
			from = i + 1
		}
	}
	return append(out, s[from:])
}

// parts are the pieces of a value: they end at a space or after a bracket.
func parts(s string) []string {
	var out []string
	from, deep := 0, 0
	cut := func(to int) {
		if p := strings.TrimSpace(s[from:to]); p != "" {
			out = append(out, p)
		}
		from = to
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case strings.IndexByte("([{", c) >= 0:
			deep++
		case strings.IndexByte(")]}", c) >= 0:
			if deep--; deep == 0 {
				cut(i + 1)
			}
		case deep == 0 && strings.IndexByte(" \t\r\n", c) >= 0:
			cut(i)
		}
	}
	cut(len(s))
	return out
}

// lastName is a selector's last part that is a tag, classes, or both.
var lastName = regexp.MustCompile(`^([a-z][a-z0-9-]*)?((?:\.[a-z0-9_\x{80}-\x{10ffff}-]+)*)$`)

// target is what one selector is for, as far as its last part says.
type target struct {
	names []string // the tag and the classes it asks for; nil when it can be any element
	root  string   // html or body, when it is for that one
	made  bool     // for a box css makes in the element, like ::before
}

var makesBox = regexp.MustCompile(`::|:(before|after)`)

func targetOf(selector string) (t target) {
	var flat strings.Builder
	deep := 0
	for i := 0; i < len(selector); i++ {
		switch c := selector[i]; {
		case c == '(' || c == '[':
			deep++
		case c == ')' || c == ']':
			deep--
		case deep == 0:
			flat.WriteByte(c)
		}
	}
	steps := strings.FieldsFunc(flat.String(), func(c rune) bool { return strings.ContainsRune(" \t\r\n>+~|", c) })
	if len(steps) == 0 {
		return t
	}
	t.made = makesBox.MatchString(steps[len(steps)-1])
	last, _, _ := strings.Cut(steps[len(steps)-1], ":")
	m := lastName.FindStringSubmatch(last)
	if m == nil {
		return t
	}
	if m[1] == "html" || m[1] == "body" {
		t.root = m[1]
		return t
	}
	for _, class := range strings.Split(m[2], ".")[1:] {
		t.names = append(t.names, "."+class)
	}
	if m[1] != "" {
		t.names = append(t.names, m[1])
	}
	return t
}

// selected is how many elements a selector can mean at the most: those that
// have the tag and the classes of its last part, and all where it has none.
func (e *effects) selected(selector string) reach {
	var sum reach
	for _, one := range split(strings.ToLower(selector), ',') {
		n := reach{e.all, e.all}
		for _, name := range targetOf(one).names {
			has := e.names[name]
			n = reach{min(n.own, has.own), min(n.within, has.within)}
		}
		sum = reach{sum.own + n.own, sum.within + n.within}
	}
	return sum
}
