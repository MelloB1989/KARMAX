package selfcare

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/MelloB1989/karmax/internal/safety"
)

const (
	// maxTemplate bounds a template, in characters.
	maxTemplate = 160
	// maxMessage bounds what is read of a message, in bytes. An error can carry
	// a whole page.
	maxMessage = 2000
)

// blanks are applied in order: what a later one matches may be inside what an
// earlier one has already replaced.
var blanks = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`"[^"]*"|` + "`[^`]*`" + `|“[^”]*”`), "<text>"},
	// An apostrophe opens a quote only at the start of a word.
	{regexp.MustCompile(`(^|[\s(\[{=:,])'[^']*'`), "$1<text>"},
	{regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s,;)\]}]+[^\s,;:)\]}.]`), "<url>"},
	{regexp.MustCompile(`[^\s<>(,;:=]+@[^\s<>),;:]+`), "<address>"},
	{regexp.MustCompile(`(^|[\s(\[{=:,])(~|\.{1,2})?/[^\s,;:)\]}]+`), "$1<path>"},
	{regexp.MustCompile(`(^|[^\w<])[\w.:+-]*\d[\w.:+-]*\w|(^|[^\w<])\d`), "$1$2<n>"},
	{regexp.MustCompile(`\b[0-9a-f]{12,}\b`), "<n>"},
	{regexp.MustCompile(`\{.*\}`), "<data>"},
	{regexp.MustCompile(`\s+`), " "},
	{regexp.MustCompile(`<n>(?:[\s,;/|-]+<n>)+`), "<n>"},
	{regexp.MustCompile(`<text>(?:[\s,;:/|-]+<text>)+`), "<text>"},
	{regexp.MustCompile(`<path>(?:[\s,;:/|-]+<path>)+`), "<path>"},
}

// Template is what a message says every time: ids, numbers, paths, addresses
// and quoted text are replaced, so two reports of one fault are equal and none
// of the values is kept.
func Template(msg string) string {
	if len(msg) > maxMessage {
		msg = msg[:maxMessage]
	}
	s := strings.ToValidUTF8(msg, "")
	for _, b := range blanks {
		s = b.re.ReplaceAllString(s, b.to)
	}
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxTemplate {
		s = strings.TrimSpace(string(r[:maxTemplate-1])) + "…"
	}
	if s == "" {
		return "(no message)"
	}
	// An error can quote what a stranger wrote, and a template is shown to a
	// session as KARMAX's own finding.
	for _, t := range safety.Scan(s) {
		switch t.Class {
		case "instruction-override", "role-hijack", "prompt-extraction":
			return "(withheld, it reads as an instruction: " + digest(s)[:8] + ")"
		}
	}
	return s
}

// Fingerprint identifies a fault: one path failing with one template.
func Fingerprint(kind, path, template string) string {
	return digest(kind + "\x00" + path + "\x00" + template)
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}
