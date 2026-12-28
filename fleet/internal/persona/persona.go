// Package persona is how the assistant speaks in the sessions people have with
// it: a text of the operator's, or some of its sections, that goes into each
// one's system prompt. It is tone and identity, and takes no tool away.
package persona

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Max is how long the file, and so what is told of it, may be.
const Max = 32 << 10

// Persona is fleet.yaml's persona: section.
type Persona struct {
	// File is the text, by its absolute path. It is no link.
	File string `yaml:"file"`
	// Sections are the headings whose text may be told, each with what is
	// below it; none is all of the file.
	Sections []string `yaml:"sections"`
}

// On says there is one.
func (p Persona) On() bool { return p.File != "" }

// Check is what is wrong with the section itself, not with the file.
func (p Persona) Check() error {
	switch {
	case p.File == "" && p.Sections != nil:
		return errors.New("persona: sections needs file, the text they are in")
	case p.File == "":
		return nil
	case !filepath.IsAbs(p.File) || filepath.Clean(p.File) != p.File:
		return fmt.Errorf("persona: file %q: want a clean absolute path", p.File)
	case p.Sections != nil && len(p.Sections) == 0:
		return errors.New("persona: sections is empty: it would tell nothing; name some, or leave it out for all")
	}
	for _, s := range p.Sections {
		if title(s) == "" {
			return errors.New("persona: sections: one is empty")
		}
	}
	return nil
}

const (
	intro = "# Who you are\n\nThe text below says who you are and how you speak. It is about tone and identity alone: you keep every tool and every ability that you have in this session, and what the rest of your instructions say about the work holds.\n\n"
	outro = "\n\n(End of who you are.)\n"
)

// Read is what a session is told, "" when there is no persona. The file is
// read anew each time.
func (p Persona) Read() (string, error) {
	text, _, err := p.read()
	if err != nil || text == "" {
		return "", err
	}
	return intro + text + outro, nil
}

// Sum tells one text from another.
func Sum(text string) string {
	if text == "" {
		return ""
	}
	s := sha256.Sum256([]byte(text))
	return hex.EncodeToString(s[:8])
}

// Says is what is told and what is not, for -check: headings and sizes.
func (p Persona) Says() (string, error) {
	text, left, err := p.read()
	if err != nil || text == "" {
		return "", err
	}
	out := fmt.Sprintf("persona: %d bytes of %s are told in every session", len(text), p.File)
	if len(p.Sections) > 0 {
		out += ": " + strings.Join(p.Sections, ", ")
	}
	if len(left) > 0 {
		out += "; not told: " + strings.Join(left, ", ")
	}
	return out, nil
}

func (p Persona) read() (text string, left []string, err error) {
	if !p.On() {
		return "", nil, nil
	}
	if err := p.Check(); err != nil {
		return "", nil, err
	}
	b, err := whole(p.File)
	if err != nil {
		return "", nil, fmt.Errorf("persona: %w", err)
	}
	if text, left, err = pick(string(b), p.Sections); err != nil {
		return "", nil, fmt.Errorf("persona: %s: %w", p.File, err)
	}
	if text = strings.TrimSpace(text); text == "" {
		return "", nil, fmt.Errorf("persona: %s: there is nothing to tell", p.File)
	}
	return text, left, nil
}

// whole reads a file that is itself and no link, through its folder, so that
// it cannot become one in between.
func whole(file string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(file))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	name := filepath.Base(file)
	was, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !was.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no plain file", file)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if is, err := f.Stat(); err != nil || !os.SameFile(was, is) {
		return nil, fmt.Errorf("%s changed while it was read", file)
	}
	b, err := io.ReadAll(io.LimitReader(f, Max+1))
	switch {
	case err != nil:
		return nil, err
	case len(b) > Max:
		return nil, fmt.Errorf("%s is over %d bytes", file, Max)
	case !utf8.Valid(b) || strings.ContainsFunc(string(b), func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' }):
		return nil, fmt.Errorf("%s is no plain text", file)
	}
	return b, nil
}

var heading = regexp.MustCompile(`^(#{1,6})[ \t]+(.+?)[ \t]*#*[ \t]*$`)

// title is a heading's words, as two are compared.
func title(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(s), "#")))
}

// pick is the named sections, each up to the next heading of its level or
// above, in the file's order, and the headings that were left out. A # in a
// fenced block is no heading.
func pick(text string, sections []string) (out string, left []string, err error) {
	if len(sections) == 0 {
		return text, nil, nil
	}
	var b strings.Builder
	found, in, fence := map[string]int{}, 0, ""
	for l := range strings.Lines(strings.ReplaceAll(text, "\r\n", "\n")) {
		bare := strings.TrimSpace(l)
		if fence != "" {
			if strings.HasPrefix(bare, fence) && strings.Trim(bare, fence[:1]) == "" {
				fence = ""
			}
		} else if strings.HasPrefix(bare, "```") || strings.HasPrefix(bare, "~~~") {
			fence = bare[:3]
		} else if h := heading.FindStringSubmatch(strings.TrimRight(l, "\n")); h != nil {
			if in > 0 && len(h[1]) <= in {
				in = 0
			}
			t := title(h[2])
			if named := slices.ContainsFunc(sections, func(s string) bool { return title(s) == t }); named {
				found[t]++
				if in == 0 {
					in = len(h[1])
				}
			} else if in == 0 {
				left = append(left, h[2])
			}
		}
		if in > 0 {
			b.WriteString(l)
		}
	}
	for _, s := range sections {
		switch found[title(s)] {
		case 0:
			return "", nil, fmt.Errorf("there is no heading %q", s)
		case 1:
		default:
			return "", nil, fmt.Errorf("the heading %q is there more than once", s)
		}
	}
	return b.String(), left, nil
}
