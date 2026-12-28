package check

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	// offJS switches a test off, or all the others; offPy too. No reason counts for them.
	offJS = regexp.MustCompile(`\b(?:it|test|describe|context|suite|specify)(?:\s*\.\s*[A-Za-z]+)*\s*(?:\.\s*(?:skip|only)\b|\[\s*['"` + "`" + `](?:skip|only)['"` + "`" + `]\s*\])|\b(?:xit|xtest|xdescribe|fit|fdescribe)\s*\(`)
	offPy = regexp.MustCompile(`\bpytest\.mark\.skip\b|\bunittest\.skip\b`)
	// mayGo and mayPy are a test that can skip itself, as one that needs a database does: a reason counts.
	mayGo = regexp.MustCompile(`\b(?:t|b|tb)\.Skip(?:f|Now)?\s*\(`)
	mayPy = regexp.MustCompile(`\bpytest\.mark\.skipif\b|\bpytest\.skip\s*\(|\bunittest\.skip(?:If|Unless)\b|\.skipTest\s*\(`)
)

// skipWords is what a changed line must have for its file to be read for skips, as git diff -G takes it.
const skipWords = `[sS]kip|only|xit|xtest|xdescribe|fit|fdescribe`

// skips are the lines of a test file that switch a test off, and those by which one may skip itself. What a string or
// a comment says is neither.
func skips(name, text string) (off, may []string) {
	never, reason := offJS, (*regexp.Regexp)(nil)
	switch strings.ToLower(path.Ext(name)) {
	case ".go":
		never, reason = nil, mayGo
	case ".py":
		never, reason = offPy, mayPy
	}
	code := codeOnly(name, text)
	find := func(re *regexp.Regexp) (out []string) {
		if re == nil {
			return nil
		}
		for _, m := range re.FindAllStringIndex(code, -1) {
			from := strings.LastIndexByte(text[:m[0]], '\n') + 1
			line, _, _ := strings.Cut(text[from:], "\n")
			out = append(out, strings.TrimSpace(line))
		}
		return out
	}
	return find(never), find(reason)
}

// codeOnly is text with what its strings and comments hold blanked, byte for byte, so that places stay the same. A
// string that is an index of its own (it['skip']) is kept. It knows as much of the languages as that needs.
func codeOnly(name, text string) string {
	ext := strings.ToLower(path.Ext(name))
	hash := ext == ".py" || ext == ".rb"
	out := []byte(text)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] != '\n' {
				out[i] = ' '
			}
		}
	}
	last := byte('\n') // the last byte of code that is no space
	for i := 0; i < len(text); {
		rest, c := text[i:], text[i]
		end := -1 // of a string or comment that starts here
		switch {
		case hash && c == '#', !hash && strings.HasPrefix(rest, "//"):
			end = i + lineEnd(rest)
			blank(i, end)
		case !hash && strings.HasPrefix(rest, "/*"):
			end = len(text)
			if n := strings.Index(rest[2:], "*/"); n >= 0 {
				end = i + n + 4
			}
			blank(i, end)
		case ext == ".py" && (strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''")):
			if n := strings.Index(rest[3:], rest[:3]); n >= 0 {
				end = i + n + 6
				blank(i, end)
			}
		case c == '"' || c == '\'' || c == '`' && !hash:
			// A quote that nothing closes is no string: an apostrophe in a text, not the start of the rest of the file.
			if n := closing(rest, ext == ".go" && c == '`'); n > 0 {
				end = i + n
				if last != '[' || !strings.HasPrefix(strings.TrimLeft(text[end:], " \t\r\n"), "]") {
					blank(i+1, end-1)
				}
			}
		case !hash && ext != ".go" && c == '/' && strings.IndexByte("(,=:[!&|?{};\n>", last) >= 0:
			if n := regexEnd(rest); n > 0 {
				end = i + n
				blank(i+1, end-1)
			}
		}
		if end > i {
			if c != '#' && c != '/' {
				last = '"'
			}
			i = end
			continue
		}
		if c != ' ' && c != '\t' && c != '\r' && c != '\n' || c == '\n' && last != ',' {
			last = c
		}
		i++
	}
	return string(out)
}

func lineEnd(s string) int {
	if n := strings.IndexByte(s, '\n'); n >= 0 {
		return n
	}
	return len(s)
}

// closing is the length of the string s starts with, 0 when nothing closes it: on its line, unless it is a backtick's.
func closing(s string, raw bool) int {
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && !raw:
			i++
		case s[i] == s[0]:
			return i + 1
		case s[i] == '\n' && s[0] != '`':
			return 0
		}
	}
	return 0
}

// regexEnd is the length of the regular expression literal s starts with, 0 when it is none.
func regexEnd(s string) int {
	class := false
	for i := 1; i < len(s) && s[i] != '\n'; i++ {
		switch {
		case s[i] == '\\':
			i++
		case s[i] == '[':
			class = true
		case s[i] == ']':
			class = false
		case s[i] == '/' && !class:
			return i + 1
		}
	}
	return 0
}

// added are the lines of now that were not there before, each as often as it is new.
func added(now, before []string) []string {
	had := map[string]int{}
	for _, l := range before {
		had[l]++
	}
	return slices.DeleteFunc(slices.Clone(now), func(l string) bool {
		had[l]--
		return had[l] >= 0
	})
}
