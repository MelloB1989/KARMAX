// Package gitdiff runs git to read what a branch or a worktree changed, and
// parses git's unified diffs into fleetapi's diff types.
package gitdiff

import (
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Parse reads git's unified diff text (diff --git, with a/ and b/ prefixes)
// into its files. A hunk cut short (a truncated diff) keeps what it has.
// Lines keep their \r, and git's "\ No newline at end of file" is a line of
// Kind '\\' after the line it is about. Paths are git's bytes, unquoted:
// they may hold control bytes, so a terminal must escape them.
func Parse(text string) []fleetapi.FileDiff {
	var files []fleetapi.FileDiff
	var f *fleetapi.FileDiff
	var h *fleetapi.Hunk
	var oldLeft, newLeft, oldNo, newNo int
	var binary, added, deleted, renamed bool
	done := func() {
		if f == nil {
			return
		}
		switch {
		case binary:
			f.Status = fleetapi.DiffBinary
		case renamed:
			f.Status = fleetapi.DiffRenamed
		case added:
			f.Status = fleetapi.DiffAdded
		case deleted:
			f.Status = fleetapi.DiffDeleted
		default:
			f.Status = fleetapi.DiffModified
		}
		if f.OldPath == f.Path && !renamed {
			f.OldPath = ""
		}
		files = append(files, *f)
		f, h = nil, nil
	}
	lines := strings.Split(text, "\n")
	if n := len(lines); n > 0 && lines[n-1] == "" {
		lines = lines[:n-1]
	}
	for _, l := range lines {
		if h != nil && len(h.Lines) > 0 && strings.HasPrefix(l, `\`) {
			// "\ No newline at end of file", after the line it is about.
			h.Lines = append(h.Lines, fleetapi.DiffLine{Kind: '\\', Text: strings.TrimPrefix(l[1:], " ")})
			continue
		}
		if h != nil && (oldLeft > 0 || newLeft > 0) {
			kind := byte(' ')
			if l != "" {
				kind = l[0]
			}
			switch kind {
			case ' ', '+', '-':
				text := ""
				if l != "" {
					text = l[1:]
				}
				dl := fleetapi.DiffLine{Kind: kind, Text: text}
				switch kind {
				case ' ':
					dl.Old, dl.New = oldNo, newNo
					oldNo, newNo, oldLeft, newLeft = oldNo+1, newNo+1, oldLeft-1, newLeft-1
				case '-':
					dl.Old = oldNo
					oldNo, oldLeft = oldNo+1, oldLeft-1
					f.Deleted++
				case '+':
					dl.New = newNo
					newNo, newLeft = newNo+1, newLeft-1
					f.Added++
				}
				h.Lines = append(h.Lines, dl)
				continue
			}
			oldLeft, newLeft = 0, 0 // not a hunk line: the hunk ended early
		}
		switch {
		case strings.HasPrefix(l, "diff --git "):
			done()
			f = &fleetapi.FileDiff{}
			binary, added, deleted, renamed = false, false, false, false
			f.OldPath, f.Path = gitHeaderPaths(l[len("diff --git "):])
		case f == nil:
		case strings.HasPrefix(l, `\`):
		case strings.HasPrefix(l, "@@ "):
			hk, ok := hunkHeader(l)
			if !ok {
				continue
			}
			f.Hunks = append(f.Hunks, hk)
			h = &f.Hunks[len(f.Hunks)-1]
			oldLeft, newLeft, oldNo, newNo = hk.OldLines, hk.NewLines, hk.OldStart, hk.NewStart
		case h != nil:
		case strings.HasPrefix(l, "new file mode"):
			added = true
		case strings.HasPrefix(l, "deleted file mode"):
			deleted = true
		case strings.HasPrefix(l, "rename from "):
			renamed, f.OldPath = true, unquote(l[len("rename from "):])
		case strings.HasPrefix(l, "rename to "):
			renamed, f.Path = true, unquote(l[len("rename to "):])
		case strings.HasPrefix(l, "copy from "):
			f.OldPath = unquote(l[len("copy from "):])
		case strings.HasPrefix(l, "copy to "):
			f.Path = unquote(l[len("copy to "):])
		case strings.HasPrefix(l, "Binary files ") || l == "GIT binary patch":
			binary = true
		case strings.HasPrefix(l, "--- "):
			if p := sidePath(l[4:], "a/"); p != "" {
				f.OldPath = p
			}
		case strings.HasPrefix(l, "+++ "):
			if p := sidePath(l[4:], "b/"); p != "" {
				f.Path = p
			}
		}
	}
	done()
	return files
}

// hunkHeader reads "@@ -a,b +c,d @@ text".
func hunkHeader(l string) (fleetapi.Hunk, bool) {
	rest := strings.TrimPrefix(l, "@@ ")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return fleetapi.Hunk{}, false
	}
	var hk fleetapi.Hunk
	hk.Header = strings.TrimSuffix(strings.TrimPrefix(rest[end+3:], " "), "\r")
	r := strings.Fields(rest[:end])
	if len(r) != 2 || !strings.HasPrefix(r[0], "-") || !strings.HasPrefix(r[1], "+") {
		return fleetapi.Hunk{}, false
	}
	var ok1, ok2 bool
	hk.OldStart, hk.OldLines, ok1 = hunkRange(r[0][1:])
	hk.NewStart, hk.NewLines, ok2 = hunkRange(r[1][1:])
	return hk, ok1 && ok2
}

// hunkRange reads "a,b" or "a" (b is then 1).
func hunkRange(s string) (start, n int, ok bool) {
	a, b, comma := strings.Cut(s, ",")
	start, err := strconv.Atoi(a)
	if err != nil {
		return 0, 0, false
	}
	n = 1
	if comma {
		if n, err = strconv.Atoi(b); err != nil {
			return 0, 0, false
		}
	}
	return start, n, true
}

// sidePath is the path of a ---/+++ line, or "" for /dev/null.
func sidePath(s, prefix string) string {
	s = unquote(strings.TrimSuffix(s, "\t"))
	if s == "/dev/null" {
		return ""
	}
	return strings.TrimPrefix(s, prefix)
}

// gitHeaderPaths reads the two paths of "a/x b/y", either quoted.
func gitHeaderPaths(s string) (string, string) {
	if strings.HasPrefix(s, `"`) {
		a, rest := cutQuoted(s)
		return strings.TrimPrefix(a, "a/"), strings.TrimPrefix(unquote(strings.TrimSpace(rest)), "b/")
	}
	if strings.HasSuffix(s, `"`) {
		if i := strings.LastIndex(s[:len(s)-1], ` "`); i >= 0 {
			return strings.TrimPrefix(s[:i], "a/"), strings.TrimPrefix(unquote(s[i+1:]), "b/")
		}
	}
	// Unquoted, the two halves are the same path but for a rename (which
	// names its paths again below): split in the middle when they match.
	if n := len(s); n%2 == 1 && s[n/2] == ' ' && s[2:n/2] == s[n/2+3:] {
		return s[2 : n/2], s[n/2+3:]
	}
	if i := strings.Index(s, " b/"); i >= 0 {
		return strings.TrimPrefix(s[:i], "a/"), s[i+3:]
	}
	return s, s
}

// cutQuoted splits off a leading C-quoted string.
func cutQuoted(s string) (string, string) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return unquote(s[:i+1]), s[i+1:]
		}
	}
	return unquote(s), ""
}

// unquote undoes git's C-style quoting of a path ("a\tb", octal bytes).
func unquote(s string) string {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return s
	}
	s = s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch e := s[i]; e {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		default:
			if e >= '0' && e <= '7' && i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i:i+3], 8, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
					continue
				}
			}
			b.WriteByte(e)
		}
	}
	return b.String()
}
