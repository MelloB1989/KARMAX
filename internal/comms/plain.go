package comms

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Plain is text as it is read: letters of another width or style are the
// ordinary ones, whatever ends a line is a line feed, and what cannot be seen
// (zero-width characters, soft hyphens, marks of direction, fillers) is gone.
// Text that is compared with what a person reads or types goes through here.
func Plain(text string) string {
	return norm.NFKC.String(seen(norm.NFKC.String(text)))
}

func seen(text string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\t':
			return r
		case '\r', '\v', '\f', 0x85, 0x2028, 0x2029:
			return '\n'
		}
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, strings.ReplaceAll(text, "\r\n", "\n"))
}
