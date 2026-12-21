package tui

import (
	"reflect"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// What fleetd sends the project view is agents' text: it is cleaned as it
// arrives, so no escape or control byte reaches the terminal and a field
// drawn on one line never holds a newline.

// multiLine are the fields drawn wrapped; every other string is one line.
var multiLine = map[string]bool{"Text": true, "Brief": true, "Reason": true}

// scrub cleans every exported string under v, a pointer or a slice.
func scrub(v any) { scrubValue(reflect.ValueOf(v), "") }

func scrubValue(v reflect.Value, field string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			scrubValue(v.Elem(), field)
		}
	case reflect.Struct:
		t := v.Type()
		for i := range v.NumField() {
			if f := t.Field(i); f.IsExported() {
				scrubValue(v.Field(i), f.Name)
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return
		}
		for i := range v.Len() {
			scrubValue(v.Index(i), field)
		}
	case reflect.String:
		if v.CanSet() {
			v.SetString(cleanText(v.String(), multiLine[field]))
		}
	}
}

// cleanText is s with every escape sequence and control byte gone, a tab
// as spaces; multi keeps its newlines, else it is s's first line.
func cleanText(s string, multi bool) string {
	s = sanitize(s, false)
	if !multi {
		return oneLine(s)
	}
	return s
}

// cleanLog is a job's log, safe to draw: SGR colour is all it keeps.
func cleanLog(s string) string { return sanitize(s, true) }

func sanitize(s string, sgr bool) string {
	if s == "" {
		return s
	}
	var b strings.Builder
	var state byte
	for len(s) > 0 {
		seq, width, n, next := ansi.DecodeSequence(s, state, nil)
		state = next
		if n <= 0 {
			break
		}
		s = s[n:]
		switch {
		case width > 0:
			b.WriteString(seq)
		case seq == "\n":
			b.WriteByte('\n')
		case seq == "\t":
			b.WriteString("    ")
		case sgr && isSGR(seq):
			b.WriteString(seq)
		}
	}
	return b.String()
}

// isSGR: seq is ESC [ params m, a colour or style and nothing else.
func isSGR(seq string) bool {
	if len(seq) < 3 || !strings.HasPrefix(seq, "\x1b[") || seq[len(seq)-1] != 'm' {
		return false
	}
	return strings.Trim(seq[2:len(seq)-1], "0123456789;:") == ""
}
