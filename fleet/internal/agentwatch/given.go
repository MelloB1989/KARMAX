package agentwatch

import (
	"regexp"
	"slices"
	"strings"
)

// What a name that sounds secret is given is blanked, whatever quotes and
// signs stand between the two. What is left as it is are a program's own words
// (plainWords), a call, a variable and a small number.

// strong are in a name that is a secret's, wherever in it.
var strong = []string{"passw", "passphrase", "pwd", "secret", "token", "apikey", "privatekey", "accesskey", "encryptionkey", "signingkey", "credential",
	"connectionstring", "connstr", "authorization", "cookie"}

// parts make a name a secret's as one of its words, weak ones only beside
// others: alone they are given many things, and only what looks random is blanked.
var (
	parts = []string{"pass", "passwd", "pw", "pswd", "psw", "cred", "creds", "dsn", "jwt", "otp", "totp", "mnemonic"}
	weak  = []string{"key", "keys", "auth", "pat", "pin", "seed", "salt", "sig", "signature"}
)

var noSigns = strings.NewReplacer("_", "", "-", "", ".", "")

const (
	noSecret = iota
	maybeSecret
	isSecret
)

func inName(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
}

// hinted are pairs of letters, one of which every name has that sounds is about.
func hinted(low string) bool {
	for i := 0; i+1 < len(low); i++ {
		switch low[i] {
		case 'p':
			if c := low[i+1]; c == 'a' || c == 'w' || c == 's' || c == 'i' {
				return true
			}
		case 's':
			if c := low[i+1]; c == 'e' || c == 'a' || c == 'i' {
				return true
			}
		case 't':
			if c := low[i+1]; c == 'o' || c == 'p' {
				return true
			}
		case 'k', 'c', 'd', 'a', 'j', 'm':
			switch low[i : i+2] {
			case "ke", "cr", "co", "ds", "au", "jw", "mn":
				return true
			}
		}
	}
	return false
}

// sounds is what a name says of its value.
func sounds(name string) int {
	if len(name) > 200 {
		name = name[len(name)-200:]
	}
	low := lower(name)
	if !hinted(low) {
		return noSecret
	}
	flat := noSigns.Replace(low)
	for _, w := range strong {
		if strings.Contains(flat, w) {
			return isSecret
		}
	}
	// its words: apart by a sign, or as in apiKey
	found, words := noSecret, 0
	for i := 0; i < len(name); {
		if c := name[i]; c == '_' || c == '-' || c == '.' {
			i++
			continue
		}
		end := i + 1
		for end < len(name) && name[end] != '_' && name[end] != '-' && name[end] != '.' &&
			!(name[end] >= 'A' && name[end] <= 'Z' && !(name[end-1] >= 'A' && name[end-1] <= 'Z')) {
			end++
		}
		w := strings.TrimRight(low[i:end], "0123456789")
		big := name[i:end] == strings.ToUpper(name[i:end])
		words++
		switch {
		case slices.Contains(parts, w), len(w) > 5 && strings.HasSuffix(w, "pass"), big && len(w) > 3 && strings.HasSuffix(w, "key"):
			found = isSecret
		case found == noSecret && slices.Contains(weak, w):
			found = maybeSecret
		}
		i = end
	}
	if found == maybeSecret && words > 1 {
		return isSecret
	}
	return found
}

// random says a value looks made by a machine: letters and digits, and long.
func random(v string) bool {
	return len(v) >= 12 && strings.ContainsAny(v, "0123456789") && strings.ContainsFunc(v, func(c rune) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' })
}

var (
	plainWords = []string{"true", "false", "nil", "null", "none", "undefined", "string", "str", "int", "bool", "boolean", "number", "any", "bytes", "byte", "error", "object",
		"required", "optional", "yes", "no", "bearer", "basic", "return", "func", "function", "new", "await", "async", "self", "this", "var", "const"}
	ident  = regexp.MustCompile(`^[&*!]*[A-Za-z_][A-Za-z0-9_]*(?:(?:\.|->|::)[A-Za-z_][A-Za-z0-9_]*)*$`)
	small  = regexp.MustCompile(`^[0-9.]{1,5}[a-zA-Z%]{0,2}$`)
	pairOf = regexp.MustCompile(`(?i)(?:name|key|id|variable|header|field)["'\\]*\s*[:=]\s*["'\\]*$`)
	// theirs is where a pair's value begins, behind its name.
	theirs = regexp.MustCompile(`(?i)\b(?:value|val|content|data|default|text)["'\\]*\s*[:=]`)
	// ahead is a value before its name.
	ahead = regexp.MustCompile(`(?i)(\bvalue["'\\]*\s*[:=]\s*["'\\]*)([^"'\\\s,}]+)(["'\\]*\s*,?\s*["'\\]*(?:name|key)["'\\]*\s*[:=]\s*["'\\]*)([A-Za-z0-9_.-]+)`)
	setTo = regexp.MustCompile(`(?i)\bset(?:env|x)?\s+["']?$`)
)

// plain says that a bare value is a program's text.
func plain(v, sep string) bool {
	switch {
	case variable.MatchString(v), small.MatchString(v), slices.Contains(plainWords, lower(v)):
		return true
	case !ident.MatchString(v) || random(v):
		return false
	}
	return sep == ":=" || strings.ContainsAny(v, ".>") || strings.Contains(v, "::")
}

func isQuote(c byte) bool { return c == '"' || c == '\'' || c == '`' }

// given blanks what a name that sounds secret is given. deep is how often it is within itself.
func given(s string, deep int) string {
	var b strings.Builder
	last := 0
	put := func(from, to int, with string) {
		b.WriteString(s[last:from])
		b.WriteString(with)
		last = to
	}
	for i := 0; i < len(s); {
		if !inName(s[i]) {
			i++
			continue
		}
		from := i
		for i < len(s) && inName(s[i]) {
			i++
		}
		how := sounds(s[from:i])
		if how == noSecret {
			continue
		}
		at, sep := valueAt(s, from, i, how)
		if at < 0 {
			continue
		}
		i = max(i, blankAt(s, at, sep, how, deep, put))
	}
	if last == 0 {
		return s
	}
	return b.String() + s[last:]
}

// skip is the first byte from at on, at most most further, that is not one of cut.
func skip(s string, at, most int, cut string) int {
	for end := min(len(s), at+most); at < end && strings.IndexByte(cut, s[at]) >= 0; {
		at++
	}
	return at
}

const (
	quotes = "\\\"'`"
	blanks = " \t\r\n"
)

// valueAt is where the value of the name s[from:to] begins, -1 for none, and the sign before it.
func valueAt(s string, from, to, how int) (int, string) {
	name := s[from:to]
	at := to
	if at < len(s) && s[at] == '[' { // x[i] = …
		if end := strings.IndexByte(s[at:min(len(s), at+40)], ']'); end > 0 {
			at += end + 1
		}
	}
	closed := skip(s, at, 24, quotes)
	quoted := closed > at
	between := quotes + "]) \t"
	if quoted {
		between += "\r\n"
	}
	sign := skip(s, closed, 40, between)
	if sign < len(s) {
		sep := ""
		switch two := s[sign:min(len(s), sign+2)]; {
		case two == ":=" || two == "=>" || two == "==" || two == "!=":
			sep = two
		case s[sign] == ':' || s[sign] == '=':
			sep = s[sign : sign+1]
		}
		if sep == "=>" && !quoted { // a function's
			return -1, ""
		}
		if sep == "==" && sign+2 < len(s) && s[sign+2] == '=' {
			sep = "==="
		}
		if sep != "" {
			return skip(s, sign+len(sep), 200, blanks), sep
		}
		if s[sign] == '>' && from > 0 && s[from-1] == '<' { // <password>…</password>
			return sign + 1, ">"
		}
	}
	if how != isSecret {
		return -1, ""
	}
	if pairOf.MatchString(s[max(0, from-40):from]) { // name: X, value: …
		if v := theirs.FindStringIndex(s[at:min(len(s), at+240)]); v != nil {
			return skip(s, at+v[1], 200, blanks), ":"
		}
	}
	next := skip(s, closed, 40, blanks+",")
	switch {
	case next == closed || next >= len(s):
	case strings.HasPrefix(name, "-"): // --token x, "--token", "x"
		if next = skip(s, next, 40, "- \t"); next < len(s) {
			return next, " "
		}
	case quoted && isQuote(s[skip(s, next, 8, "\\")%len(s)]) && strings.IndexByte(s[closed:next], ',') >= 0: // "TOKEN", "x"
		return next, ","
	case setTo.MatchString(s[max(0, from-16):from]):
		return next, " "
	case strings.IndexByte(s[closed:next], ',') < 0: // password x, the password is x
		for _, is := range []string{"is ", "was ", "to "} {
			if strings.HasPrefix(s[next:], is) {
				next += len(is)
			}
		}
		end := next
		for end < len(s) && strings.IndexByte(blanks+quotes+",;", s[end]) < 0 {
			end++
		}
		if random(s[next:end]) {
			return next, " "
		}
	}
	return -1, ""
}

// blankAt blanks the value at at and says where to go on.
func blankAt(s string, at int, sep string, how, deep int, put func(from, to int, with string)) int {
	if at >= len(s) || strings.HasPrefix(s[at:], blank) || strings.HasPrefix(s[at:], "[secret:") {
		return at
	}
	newLine := strings.LastIndexByte(s[max(0, at-200):at], '\n') >= 0 && strings.TrimRight(s[max(0, at-200):at], blanks) != s[max(0, at-200):at] &&
		strings.IndexByte(s[max(0, at-200)+len(strings.TrimRight(s[max(0, at-200):at], blanks)):at], '\n') >= 0
	switch c := s[at]; {
	case c == '-' && at+1 < len(s) && s[at+1] == ' ': // a list, one a line
		for at < len(s) && strings.HasPrefix(s[at:], "- ") {
			end := lineEnd(s, at)
			put(at+2, end, blank)
			at = skip(s, end, 200, blanks)
		}
		return at
	case (c == '|' || c == '>') && sep == ":": // the lines below
		end := lineEnd(s, at)
		first := min(end+1, len(s))
		for end < len(s) && end+1 < len(s) && strings.IndexByte(blanks, s[end+1]) >= 0 {
			end = lineEnd(s, end+1)
		}
		if end > first {
			put(first, end, " "+blank)
		}
		return end
	case c == '[' || c == '{' || c == '(':
		return within(s, at, how, deep, put)
	}
	if sep == ">" {
		end := strings.IndexByte(s[at:min(len(s), at+4096)], '<')
		if end > 0 {
			put(at, at+end, blank)
			return at + end
		}
		return at
	}
	q := skip(s, at, 16, "\\")
	if q < len(s) && isQuote(s[q]) {
		end, whole := quoteEnd(s, q, q-at)
		if v := s[q+1 : end]; how != isSecret && !random(v) {
			return at // it may be a name itself
		} else if hide(v) != v {
			put(q+1, end, blank)
		}
		if whole {
			end += q - at + 1
		}
		// a shell's word goes on behind a quote
		for end = min(end, len(s)); sep == "=" && end < len(s) && strings.IndexByte(blanks+",;:)]}>&|\\", s[end]) < 0; {
			from := end
			if isQuote(s[end]) {
				if end, whole = quoteEnd(s, end, 0); whole {
					end++
				}
			} else {
				end = bareEnd(s, end+1)
			}
			put(from, end, "")
		}
		return end
	}
	far := len(s)
	if how != isSecret { // it may be a name itself: key=token=…
		far = min(far, at+4096)
		if n := strings.IndexAny(s[at:far], "=&"); n >= 0 {
			far = at + n
		}
	}
	end := bareEnd(s[:far], at)
	if end == at {
		return at
	}
	if how != isSecret {
		if !random(s[at:end]) {
			return at
		}
	}
	v := s[at:end]
	if v = strings.TrimRight(v, ":"); newLine && len(v) < end-at { // a name of its own, and what that is given
		if deep > 2 {
			return end
		}
		next := skip(s, end, 200, " \t")
		if next < len(s) && s[next] != '\n' {
			return blankAt(s, next, ":", how, deep+1, put)
		}
		return end
	}
	open := byte(0)
	if end < len(s) {
		open = s[end]
	}
	switch {
	case newLine && !random(v) && !strings.ContainsAny(v, "0123456789!#%&*+/^~?"):
		return end
	case strings.IndexByte("([{", open) >= 0 && open != 0 && ident.MatchString(v) && !random(v): // a call, a type
		return within(s, end, how, deep, put)
	case plain(v, sep):
		return end
	}
	for end < len(s) && strings.IndexByte("([{<>)", s[end]) >= 0 && strings.IndexByte(blanks, s[end]) < 0 { // of the secret itself
		if n := bareEnd(s, end+1); n > end+1 {
			end = n
			continue
		}
		break
	}
	put(at, end, blank)
	return end
}

func lineEnd(s string, at int) int {
	if n := strings.IndexByte(s[at:], '\n'); n >= 0 {
		return at + n
	}
	return len(s)
}

func bareEnd(s string, at int) int {
	for at < len(s) && strings.IndexByte(blanks+"\"'`,;(){}[]<>", s[at]) < 0 {
		if s[at] == '\\' && at+1 < len(s) && isQuote(s[at+1]) {
			break
		}
		at++
	}
	return at
}

// quoteEnd is where the text ends that s[q] opens, with esc backslashes before
// it: at the next such quote, or for want of one at the end of the line.
func quoteEnd(s string, q, esc int) (end int, whole bool) {
	n := 0
	for i := q + 1; i < len(s) && i < q+4096; i++ {
		switch {
		case s[i] == '\\':
			n++
			continue
		case s[i] == s[q] && (n <= esc || esc == 0 && n%2 == 0):
			return i - min(n, esc), true
		}
		n = 0
	}
	return max(q+1, lineEnd(s, q)), false
}

// within blanks every text in the brackets that open at at, but names.
func within(s string, at, how, deep int, put func(from, to int, with string)) int {
	far, depth, end := min(len(s), at+4096), 0, -1
	for i := at; i < far && end < 0; i++ {
		switch c := s[i]; {
		case isQuote(c):
			if e, whole := quoteEnd(s[:far], i, 0); whole {
				i = e
			}
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			if depth--; depth == 0 {
				end = i
			}
		}
	}
	if end < 0 {
		end = far
	}
	if deep > 2 {
		put(at+1, end, blank)
		return end
	}
	in := s[at+1 : end]
	var b strings.Builder
	last := 0
	for i := 0; i < len(in); {
		c := in[i]
		if strings.IndexByte(blanks+",;:()[]{}<>=\\", c) >= 0 {
			i++
			continue
		}
		from, to, next := i, bareEnd(in, i), 0
		if isQuote(c) {
			e, whole := quoteEnd(in, i, max(0, i-len(strings.TrimRight(in[:i], "\\"))))
			from, to, next = i+1, e, e
			if whole {
				next++
			}
		} else {
			next = max(to, i+1)
		}
		v := in[from:max(from, to)]
		key := strings.HasPrefix(strings.TrimLeft(in[min(next, len(in)):], " \t\\\"'"), ":")
		if key = key || !isQuote(c) && strings.HasSuffix(v, ":"); !key && v != "" && hide(v) != v &&
			(random(v) || how == isSecret && (isQuote(c) && sounds(v) != isSecret || !isQuote(c) && !plain(v, ":="))) {
			b.WriteString(in[last:from])
			b.WriteString(blank)
			last = to
		}
		i = next
	}
	put(at+1, end, given(b.String()+in[last:], deep+1))
	// []string{"…"}: the next bracket is its too
	if next := bareEnd(s, min(end+1, len(s))); end < len(s) && next < len(s) && s[next] == '{' && deep < 2 {
		return within(s, next, how, deep+1, put)
	}
	return end
}
