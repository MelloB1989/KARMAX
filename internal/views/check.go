package views

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	stdhtml "html"
	"image"
	_ "image/jpeg" // read the size of a jpeg
	_ "image/png"  // read the size of a png
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The check of a page. It allows a small, strict form of HTML and CSS and
// refuses everything else; it never changes a page. The form is narrower than
// what a browser reads, so that there is one way to read an allowed page:
// every tag is closed in order, every value is in quotes, there are no
// comments, and a value a browser acts on is written plainly, without
// entities or escapes. So nothing here has to guess what a browser would make
// of a broken page.

const (
	maxDepth    = 64
	maxCSSDepth = 16
	maxReasons  = 8
	maxImage    = 4096 // pixels, a side
)

// Refusal says why a page is not kept: one sentence for each thing found, with
// the place. Its words are for the session that wrote the page, which mends it.
type Refusal struct {
	Reasons []string
	more    bool
	tries   int
}

func (r *Refusal) Error() string {
	out := "The view was not saved. " + strings.Join(r.Reasons, " ")
	if r.more {
		out += " There is more; mend these first."
	}
	return out
}

// full reports that enough was found: the rest of a hostile page is not worth
// the time it takes to name its places.
func (r *Refusal) full() bool { return r.more || r.tries > 8*maxReasons }

func (r *Refusal) add(where, format string, args ...any) {
	r.tries++
	if len(r.Reasons) == maxReasons {
		r.more = true
		return
	}
	s := where + ": " + fmt.Sprintf(format, args...)
	if !slices.Contains(r.Reasons, s) {
		r.Reasons = append(r.Reasons, s)
	}
}

func (r *Refusal) err() error {
	if len(r.Reasons) == 0 {
		return nil
	}
	return r
}

// Check reports what in a page is not allowed, nil when all of it is.
func Check(html, css string) error {
	r := &Refusal{}
	if len(html) > MaxHTML {
		r.add("html", "it has %d KB, and %d KB is the most.", (len(html)+1023)/1024, MaxHTML/1024)
	}
	if len(css) > MaxCSS {
		r.add("css", "it has %d KB, and %d KB is the most.", (len(css)+1023)/1024, MaxCSS/1024)
	}
	if strings.TrimSpace(html) == "" {
		r.add("html", "it is empty.")
	}
	if len(r.Reasons) > 0 {
		return r
	}
	p := &page{src: html, r: r}
	if checkLetters(r, "html", html) {
		p.check()
	}
	if checkLetters(r, "css", css) {
		(&sheet{src: css, r: r, where: func(at int) string { return line("css", css, at) }}).check()
	}
	// Both have to be sound before what a rule is given to can be counted.
	if len(r.Reasons) == 0 {
		checkEffects(r, css, p.els, p.styles)
	}
	return r.err()
}

func line(what, src string, at int) string {
	return fmt.Sprintf("%s line %d", what, 1+strings.Count(src[:min(at, len(src))], "\n"))
}

// short is a piece of the page as a refusal quotes it.
func short(s string) string {
	s = strings.Map(func(c rune) rune {
		if unicode.IsSpace(c) {
			return ' '
		}
		if !unicode.IsPrint(c) {
			return -1
		}
		return c
	}, s)
	if rs := []rune(s); len(rs) > 40 {
		return string(rs[:40]) + "…"
	}
	return s
}

// checkLetters refuses what no reader sees, so that the words shown are the
// words kept.
func checkLetters(r *Refusal, what, src string) bool {
	if !utf8.ValidString(src) {
		r.add(what, "it is not valid UTF-8.")
		return false
	}
	for i, c := range src {
		if hidden(c) {
			r.add(line(what, src, i), "the hidden character U+%04X is not allowed; take it out.", c)
			return false
		}
	}
	return true
}

func hidden(c rune) bool {
	switch {
	case c == '\n' || c == '\t' || c == '\r':
		return false
	case unicode.IsControl(c),
		c == 0x061C, c == 0x180E, c == 0x200B, c == 0x200E, c == 0x200F, // marks of direction, spaces of no width
		c >= 0x2028 && c <= 0x202E, c >= 0x2060 && c <= 0x206F, c == 0xFEFF, c >= 0xFFF9 && c <= 0xFFFB,
		c >= 0xE0000 && c <= 0xE007F: // letters that are only a tag
		return true
	}
	// The two joiners, U+200C and U+200D, stay: some scripts and many emoji
	// are written with them.
	return false
}

func set(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

var (
	blockTags = set(`main header footer section article aside div p h1 h2 h3 h4 h5 h6 ul ol li dl dt dd table caption
		colgroup col thead tbody tfoot tr th td figure figcaption blockquote pre hr details summary`)
	inlineTags = set(`span b strong i em small s u mark sub sup abbr del ins q cite code kbd samp var time data br wbr img svg`)
	svgTags    = set(`g path circle ellipse rect line polyline polygon text tspan`)
	voidTags   = set(`br hr img wbr col`)
	// flatTags hold words and inline parts only: a browser would close them
	// before a block and so read another page than the one written.
	flatTags = set(`p h1 h2 h3 h4 h5 h6 summary pre`)
	// parents is where a tag has to stand, for those a browser moves otherwise.
	parents = map[string][]string{
		"li": {"ul", "ol"}, "dt": {"dl", "div"}, "dd": {"dl", "div"},
		"caption": {"table"}, "colgroup": {"table"}, "col": {"colgroup"},
		"thead": {"table"}, "tbody": {"table"}, "tfoot": {"table"},
		"tr": {"thead", "tbody", "tfoot"}, "th": {"tr"}, "td": {"tr"},
		"summary": {"details"}, "figcaption": {"figure"},
	}
	// only is what may stand directly in a tag.
	only = map[string]map[string]bool{
		"table": set(`caption colgroup thead tbody tfoot`), "colgroup": set(`col`),
		"thead": set(`tr`), "tbody": set(`tr`), "tfoot": set(`tr`), "tr": set(`th td`),
		"ul": set(`li`), "ol": set(`li`), "dl": set(`dt dd div`),
	}

	// whyNot says of the tags a session is likely to try what to do instead.
	whyNot = map[string]string{
		"script": "a view runs no code; write what it would have made into the html",
		"style":  "give the rules in css, not in html",
		"link":   "a view loads nothing; the design system is there already",
		"a":      "a view leads nowhere; write the address as text",
		"iframe": "a view loads nothing", "object": "a view loads nothing", "embed": "a view loads nothing",
		"audio": "a view loads nothing", "video": "a view loads nothing",
		"form": "a view takes no input", "input": "a view takes no input; for a tick use k-tick", "textarea": "a view takes no input",
		"button": "a view takes no input", "select": "a view takes no input", "label": "a view takes no input; use span",
		"html": "give only what goes into the body", "head": "give only what goes into the body", "body": "give only what goes into the body",
		"meta": "give only what goes into the body", "title": "give only what goes into the body; in an svg use aria-label", "base": "a view loads nothing",
		"foreignobject": "in an svg only shapes and text are allowed", "use": "write the shape out", "defs": "write the shapes out",
		"lineargradient": "use one plain colour", "radialgradient": "use one plain colour",
		"image": "in an svg only shapes and text are allowed", "animate": "in an svg only shapes and text are allowed",
		"nav": "use div", "center": "use k-center", "font": "use css",
	}
	// childless tags have no closing tag, or hold text that is no html, so a
	// refused one is not waited for.
	childless = set(`input link meta base embed source track area param frame`)
	rawTags   = set(`script style textarea title iframe noscript noembed noframes xmp plaintext`)
)

type valueKind int

const (
	aText   valueKind = iota // words; no browser acts on them
	aClass                   // names of classes
	aStyle                   // css
	aNumber                  // a whole number
	aWord                    // one plain word
	aFlag                    // no value
	aImage                   // the image itself
	aPaint                   // css as an svg shape takes it
	aXMLNS
)

var everywhere = map[string]valueKind{
	"class": aClass, "style": aStyle, "role": aWord, "title": aText, "lang": aWord, "dir": aWord,
	"aria-label": aText, "aria-hidden": aWord,
}

func kinds(words string, k valueKind) map[string]valueKind {
	out := map[string]valueKind{}
	for w := range set(words) {
		out[w] = k
	}
	return out
}

var (
	attrs = map[string]map[string]valueKind{
		"td": kinds("colspan rowspan", aNumber), "col": kinds("span", aNumber), "colgroup": kinds("span", aNumber),
		"th":   {"colspan": aNumber, "rowspan": aNumber, "scope": aWord},
		"ol":   {"start": aNumber, "reversed": aFlag, "type": aWord},
		"li":   {"value": aNumber},
		"time": {"datetime": aText}, "data": {"value": aText},
		"details": {"open": aFlag},
		"img":     {"src": aImage, "alt": aText, "width": aNumber, "height": aNumber},
	}
	svgAttrs = func() map[string]valueKind {
		out := kinds(`viewBox width height preserveAspectRatio x y x1 y1 x2 y2 cx cy r rx ry d points dx dy transform
			fill fill-opacity fill-rule stroke stroke-width stroke-linecap stroke-linejoin stroke-dasharray stroke-dashoffset
			stroke-opacity stroke-miterlimit opacity text-anchor dominant-baseline font-size font-weight font-family
			letter-spacing pathLength vector-effect`, aPaint)
		out["xmlns"] = aXMLNS
		return out
	}()
)

// page reads the html of a view.
type page struct {
	src  string
	at   int
	r    *Refusal
	open []openTag
	ink  bool // something to see was found

	els    []element // every tag, in the order they open
	styles []inlineStyle
}

type openTag struct {
	name string
	at   int
	bad  bool // refused already; what stands in it is not judged by it
	el   int  // its number in els
}

func (p *page) no(at int, format string, args ...any) {
	p.r.add(line("html", p.src, at), format, args...)
}

func (p *page) check() {
	for p.at < len(p.src) {
		next := strings.IndexByte(p.src[p.at:], '<')
		words := p.src[p.at:]
		if next >= 0 {
			words = words[:next]
		}
		p.words(words)
		if next < 0 {
			break
		}
		p.at += next
		if !p.tag() || p.r.full() {
			return
		}
	}
	if n := len(p.open); n > 0 {
		p.no(p.open[n-1].at, "<%s> is never closed; write </%[1]s>.", p.open[n-1].name)
		return
	}
	if !p.ink {
		p.r.add("html", "there is nothing in it to see.")
	}
}

func (p *page) top() openTag {
	if len(p.open) == 0 {
		return openTag{}
	}
	return p.open[len(p.open)-1]
}

func (p *page) words(s string) {
	if strings.TrimSpace(s) == "" {
		return
	}
	p.ink = true
	in := p.top()
	if in.bad {
		return
	}
	p.unseen(p.at, "the text", s)
	if only[in.name] != nil {
		p.no(p.at, "the text %q stands directly in <%s>; put it into one of the tags that go there.", short(strings.TrimSpace(s)), in.name)
	} else if in.name == "svg" || svgTags[in.name] && in.name != "text" && in.name != "tspan" {
		p.no(p.at, "the text %q stands in <%s>; in an svg text goes into <text>.", short(strings.TrimSpace(s)), in.name)
	}
}

// unseen refuses a hidden character that is written as &…;.
func (p *page) unseen(at int, what, s string) {
	if !strings.Contains(s, "&") {
		return
	}
	for _, c := range stdhtml.UnescapeString(s) {
		if hidden(c) {
			p.no(at, "%s has a &…; in it that stands for the hidden character U+%04X; take it out.", what, c)
			return
		}
	}
}

// tag reads one tag. False means that the rest cannot be read for certain.
func (p *page) tag() bool {
	start, rest := p.at, p.src[p.at:]
	switch {
	case strings.HasPrefix(rest, "<!") || strings.HasPrefix(rest, "<?"):
		p.no(start, "%q: comments and declarations are not allowed; take it out.", short(rest[:min(len(rest), 20)]))
		return false
	case strings.HasPrefix(rest, "</"):
		return p.closing()
	}
	p.at++
	name := p.name()
	if name == "" {
		p.no(start, "a lone < is not allowed; write &lt; for it.")
		return false
	}
	bad := !p.allowed(start, name)
	low := strings.ToLower(name)
	el := len(p.els)
	p.els = append(p.els, element{tag: low, size: 1})
	selfClosed, ok := p.attributes(start, name, bad)
	if !ok {
		return false
	}
	switch {
	case bad && (childless[low] || selfClosed):
		return true
	case bad && rawTags[low]:
		// What is in it is no html: go on after its closing tag.
		end := strings.Index(strings.ToLower(p.src[p.at:]), "</"+low)
		if end < 0 {
			return false
		}
		p.at += end
	case voidTags[name]:
		if name == "img" || name == "hr" {
			p.ink = true
		}
		return true
	case selfClosed:
		if svgTags[name] {
			p.ink = true
			return true
		}
		if !bad {
			p.no(start, "<%s/> does not close itself; write <%[1]s></%[1]s>.", name)
			return false
		}
	}
	if len(p.open) == maxDepth {
		p.no(start, "<%s> stands %d tags deep, and %d is the most.", name, maxDepth+1, maxDepth)
		return false
	}
	p.open = append(p.open, openTag{name, start, bad, el})
	return true
}

func letter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// name reads a name at p.at, "" when there is none.
func (p *page) name() string {
	i := p.at
	if i >= len(p.src) || !letter(p.src[i]) {
		return ""
	}
	for i < len(p.src) && (letter(p.src[i]) || p.src[i] >= '0' && p.src[i] <= '9' || p.src[i] == '-' || p.src[i] == ':' || p.src[i] == '_') {
		i++
	}
	out := p.src[p.at:i]
	p.at = i
	return out
}

func (p *page) allowed(at int, name string) bool {
	low, in := strings.ToLower(name), p.top()
	inSVG := in.name == "svg" || svgTags[in.name]
	known := blockTags[name] || inlineTags[name] || svgTags[name]
	switch {
	case !known && (blockTags[low] || inlineTags[low] || svgTags[low]):
		p.no(at, "<%s>: write names of tags in small letters.", short(name))
	case !known && whyNot[low] != "":
		p.no(at, "<%s> is not allowed: %s.", short(name), whyNot[low])
	case !known:
		p.no(at, "<%s> is not a tag a view may use.", short(name))
	case in.bad:
		return true
	case svgTags[name] && !inSVG:
		p.no(at, "<%s> goes only into an <svg>.", name)
	case inSVG && !svgTags[name]:
		p.no(at, "<%s> may not stand in an <svg>; there only shapes and text are allowed.", name)
	case parents[name] != nil && !slices.Contains(parents[name], in.name):
		p.no(at, "<%s> goes only directly into <%s>.", name, strings.Join(parents[name], "> or <"))
	case (name == "dt" || name == "dd") && in.name == "div" && (len(p.open) < 2 || p.open[len(p.open)-2].name != "dl"):
		p.no(at, "<%s> may stand in a <div> only when that stands directly in a <dl>.", name)
	case only[in.name] != nil && !only[in.name][name]:
		p.no(at, "<%s> may not stand directly in <%s>.", name, in.name)
	case blockTags[name] && p.flat() != "":
		p.no(at, "<%s> may not stand in <%s>; use <div> for the outer one.", name, p.flat())
	default:
		return true
	}
	return false
}

// flat is the open tag that takes no block, "" when there is none.
func (p *page) flat() string {
	for _, t := range p.open {
		if flatTags[t.name] || inlineTags[t.name] {
			return t.name
		}
	}
	return ""
}

func (p *page) closing() bool {
	start := p.at
	p.at += 2
	name := p.name()
	p.space()
	if name == "" || p.at >= len(p.src) || p.src[p.at] != '>' {
		p.no(start, "%q is not a closing tag.", short(p.src[start:min(len(p.src), start+20)]))
		return false
	}
	p.at++
	in := p.top()
	if in.name != name && !(in.bad && strings.EqualFold(in.name, name)) {
		switch {
		case voidTags[name] || childless[name]:
			p.no(start, "</%s> is not needed; take it out.", name)
		case in.name == "":
			p.no(start, "</%s> closes a tag that is not open.", short(name))
		default:
			p.no(start, "</%s> comes while <%s> of line %d is open; close that first.", short(name), in.name, 1+strings.Count(p.src[:in.at], "\n"))
		}
		return false
	}
	p.els[in.el].size = len(p.els) - in.el
	p.open = p.open[:len(p.open)-1]
	return true
}

func (p *page) space() bool {
	from := p.at
	for p.at < len(p.src) && strings.IndexByte(" \t\r\n", p.src[p.at]) >= 0 {
		p.at++
	}
	return p.at > from
}

// attributes reads up to the end of a tag. ok is false when it cannot be read
// for certain. The attributes of a refused tag are read and not judged.
func (p *page) attributes(tagAt int, tag string, bad bool) (selfClosed, ok bool) {
	seen := map[string]bool{}
	for {
		spaced := p.space()
		if p.at >= len(p.src) {
			p.no(tagAt, "<%s has no end; a > is missing.", short(tag))
			return false, false
		}
		if p.src[p.at] == '>' {
			p.at++
			return false, true
		}
		if strings.HasPrefix(p.src[p.at:], "/>") {
			p.at += 2
			return true, true
		}
		at := p.at
		name := p.name()
		if name == "" || !spaced {
			p.no(at, "in <%s> %q cannot be read; write attributes as name=\"value\" with a space between.", short(tag), short(p.src[at:min(len(p.src), at+20)]))
			return false, false
		}
		var value string
		has := p.at < len(p.src) && p.src[p.at] == '='
		if has {
			p.at++
			if p.at >= len(p.src) || p.src[p.at] != '"' && p.src[p.at] != '\'' {
				p.no(at, "in <%s> put the value of %s in quotes.", short(tag), short(name))
				return false, false
			}
			end := strings.IndexByte(p.src[p.at+1:], p.src[p.at])
			if end < 0 {
				p.no(at, "in <%s> the value of %s has no closing quote.", short(tag), short(name))
				return false, false
			}
			value = p.src[p.at+1 : p.at+1+end]
			p.at += end + 2
		}
		if bad {
			continue
		}
		if seen[name] {
			p.no(at, "<%s> has %s twice.", tag, name)
			continue
		}
		seen[name] = true
		p.attribute(at, tag, name, value, has)
	}
}

func (p *page) attribute(at int, tag, name, value string, has bool) {
	low := strings.ToLower(name)
	kind, ok := everywhere[name]
	if !ok {
		if tag == "svg" || svgTags[tag] {
			kind, ok = svgAttrs[name]
		} else {
			kind, ok = attrs[tag][name]
		}
	}
	if !ok {
		why := "it is not an attribute a view may use there; take it out"
		switch {
		case strings.HasPrefix(low, "on"):
			why = "a view runs no code; take it out"
		case strings.HasSuffix(low, "href"):
			why = "a view leads nowhere; write the address as text"
		case strings.HasPrefix(low, "src"):
			why = "a view loads nothing; only <img src=\"data:image/png;base64,…\"> holds an image"
		case low == "id" || strings.HasPrefix(low, "data-"):
			why = "use class"
		case low == "viewbox" || low == "pathlength" || low == "preserveaspectratio":
			why = "write viewBox, pathLength and preserveAspectRatio just so"
		case everywhere[low] != 0 || low == "class" || svgAttrs[low] != 0:
			why = "write its name in small letters, and only where it belongs"
		}
		p.no(at, "%s on <%s> is not allowed: %s.", short(name), tag, why)
		return
	}
	if (kind == aFlag) == has {
		if has {
			p.no(at, "write %s on <%s> without a value.", name, tag)
		} else {
			p.no(at, "%s on <%s> has no value.", name, tag)
		}
		return
	}
	if strings.Contains(value, "<") {
		p.no(at, "the value of %s on <%s> has a < in it; is a quote missing before it?", name, tag)
		return
	}
	if kind != aText && strings.Contains(value, "&") {
		p.no(at, "write the value of %s on <%s> plainly, without &…; in it (in a style, take single quotes).", name, tag)
		return
	}
	plain := func(also string) bool {
		return strings.IndexFunc(value, func(c rune) bool {
			return !(c < 128 && letter(byte(c)) || c >= '0' && c <= '9' || strings.ContainsRune(also, c))
		}) < 0
	}
	switch kind {
	case aText:
		p.unseen(at, name+" on <"+tag+">", value)
	case aClass:
		for _, c := range strings.Fields(strings.ToLower(value)) {
			p.els[len(p.els)-1].classes = append(p.els[len(p.els)-1].classes, "."+c)
		}
		if !plain("-_ \t\r\n") {
			p.no(at, "class on <%s> takes names of letters, digits, - and _, not %q.", tag, short(value))
		}
	case aWord:
		if !plain("-") {
			p.no(at, "%s on <%s> takes one plain word, not %q.", name, tag, short(value))
		}
	case aNumber:
		if len(value) == 0 || len(value) > 4 || strings.Trim(value, "0123456789") != "" {
			p.no(at, "%s on <%s> takes a whole number up to 9999, not %q.", name, tag, short(value))
		}
	case aStyle, aPaint:
		where := func(int) string { return line("html", p.src, at) + ", " + name + " on <" + tag + ">" }
		(&sheet{src: value, r: p.r, inline: true, where: where}).check()
		if kind == aStyle {
			p.styles = append(p.styles, inlineStyle{len(p.els) - 1, value, where})
		}
	case aXMLNS:
		if tag != "svg" || value != "http://www.w3.org/2000/svg" {
			p.no(at, "xmlns on <%s> is not needed; take it out.", tag)
		}
	case aImage:
		if why := checkImage(value); why != "" {
			p.no(at, "src on <img> %s.", why)
		}
	}
}

// checkImage reports what is wrong with an image given as a data address. Its
// letters have to be the image it says, and of a size a phone can hold: a few
// hundred bytes can stand for a picture of gigabytes.
func checkImage(src string) string {
	kind, data, _ := strings.Cut(strings.TrimPrefix(src, "data:image/"), ";base64,")
	if !strings.HasPrefix(src, "data:image/") || kind != "png" && kind != "jpeg" && kind != "webp" {
		return "takes only data:image/png, jpeg or webp with ;base64, — a view loads nothing"
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || strings.ContainsAny(data, "\r\n") {
		return "is not valid base64; give it in one line"
	}
	var w, h int
	if kind == "webp" {
		w, h = webpSize(raw)
	} else if c, got, err := image.DecodeConfig(bytes.NewReader(raw)); err == nil && got == kind {
		w, h = c.Width, c.Height
	}
	if w <= 0 || h <= 0 {
		return "says it is a " + kind + " and is not"
	}
	if w > maxImage || h > maxImage {
		return fmt.Sprintf("is %d by %d pixels, and %d a side is the most", w, h, maxImage)
	}
	return ""
}

// webpSize reads the size from the head of a webp, zero when it is none.
func webpSize(b []byte) (w, h int) {
	if len(b) < 30 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return 0, 0
	}
	switch string(b[12:16]) {
	case "VP8 ":
		if !bytes.Equal(b[23:26], []byte{0x9d, 0x01, 0x2a}) {
			return 0, 0
		}
		return int(binary.LittleEndian.Uint16(b[26:]) & 0x3fff), int(binary.LittleEndian.Uint16(b[28:]) & 0x3fff)
	case "VP8L":
		if b[20] != 0x2f {
			return 0, 0
		}
		v := binary.LittleEndian.Uint32(b[21:])
		return int(v&0x3fff) + 1, int(v>>14&0x3fff) + 1
	case "VP8X":
		n := func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }
		return n(b[24:]) + 1, n(b[27:]) + 1
	}
	return 0, 0
}

var (
	cssFunctions = set(`var calc min max clamp round abs sign mod rem
		rgb rgba hsl hsla hwb lab lch oklab oklch color color-mix light-dark
		linear-gradient radial-gradient conic-gradient repeating-linear-gradient repeating-radial-gradient repeating-conic-gradient
		translate translatex translatey translate3d rotate rotatex rotatey scale scalex scaley skew skewx skewy matrix perspective
		blur brightness contrast saturate grayscale sepia invert opacity hue-rotate drop-shadow
		cubic-bezier steps linear repeat minmax fit-content circle ellipse inset polygon counter counters
		not is where has nth-child nth-last-child nth-of-type nth-last-of-type lang dir`)
	// cssWords stand before a bracket without being functions.
	cssWords = set(`and or not only`)
	cssAt    = set(`media supports container keyframes`)
)

// sheet reads css: a stylesheet, or with inline the value of one attribute.
type sheet struct {
	src    string
	r      *Refusal
	inline bool
	where  func(at int) string
}

func (s *sheet) no(at int, format string, args ...any) { s.r.add(s.where(at), format, args...) }

func nameByte(c byte) bool {
	return letter(c) || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80
}

func (s *sheet) check() {
	type bracket struct {
		c  byte
		at int
	}
	var open []bracket
	src := s.src
	// These two are refused wherever they stand, in a comment or a text too: the
	// one hides what a word says, the other can end the stylesheet.
	if i := strings.IndexByte(src, '\\'); i >= 0 {
		s.no(i, "a backslash is not allowed; write the character itself.")
		return
	}
	if i := strings.IndexByte(src, '<'); i >= 0 {
		s.no(i, "a < is not allowed; in @media write max-width or min-width.")
		return
	}
	for i := 0; i < len(src) && !s.r.full(); {
		c := src[i]
		switch {
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				s.no(i, "a comment has no end.")
				return
			}
			i += end + 4
		case c == '"' || c == '\'':
			end := strings.IndexAny(src[i+1:], string(c)+"\r\n")
			if end < 0 || src[i+1+end] != c {
				s.no(i, "a text in quotes has no end on its line.")
				return
			}
			i += end + 2
		case c == '@':
			j := i + 1
			for j < len(src) && nameByte(src[j]) {
				j++
			}
			if name := strings.ToLower(src[i+1 : j]); s.inline || !cssAt[name] {
				why := "only @media, @supports, @container and @keyframes are"
				switch name {
				case "import":
					why = "a view loads nothing"
				case "font-face":
					why = "a view loads nothing; use var(--k-font) or var(--k-mono)"
				}
				s.no(i, "@%s is not allowed: %s.", short(src[i+1:j]), why)
			}
			i = j
		case nameByte(c):
			j := i
			for j < len(src) && nameByte(src[j]) {
				j++
			}
			if name := strings.ToLower(src[i:j]); j < len(src) && src[j] == '(' && !cssFunctions[name] {
				switch {
				case name == "url" || name == "src" || strings.HasSuffix(name, "image-set") || name == "image":
					s.no(i, "%s( is not allowed: a view loads nothing. A picture goes into <img> as data:image/png;base64.", short(src[i:j]))
				case cssWords[name]:
					s.no(i, "write a space between %s and the bracket.", name)
				default:
					s.no(i, "%s( is not a function a view may use.", short(src[i:j]))
				}
			}
			i = j
		case strings.IndexByte("([{", c) >= 0:
			if s.inline && c != '(' {
				s.no(i, "%c is not allowed here.", c)
				return
			}
			if len(open) == maxCSSDepth {
				s.no(i, "brackets stand more than %d deep.", maxCSSDepth)
				return
			}
			open = append(open, bracket{c, i})
			i++
		case strings.IndexByte(")]}", c) >= 0:
			if len(open) == 0 || strings.IndexByte("([{", open[len(open)-1].c) != strings.IndexByte(")]}", c) {
				s.no(i, "%c closes nothing.", c)
				return
			}
			open = open[:len(open)-1]
			i++
		default:
			i++
		}
	}
	if n := len(open); n > 0 {
		s.no(open[n-1].at, "%c is never closed.", open[n-1].c)
	}
}
