package tui

import (
	"reflect"
	"strconv"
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
			b.WriteString(colourOnly(seq))
		}
	}
	return b.String()
}

// isSGR: seq is ESC [ params m, a colour or style and nothing else.
func isSGR(seq string) bool {
	if len(seq) < 3 || !strings.HasPrefix(seq, "\x1b[") || seq[len(seq)-1] != 'm' {
		return false
	}
	return strings.Trim(seq[2:len(seq)-1], "0123456789;") == ""
}

// colourOnly is an SGR with what is not colour, bold, faint, italic or
// underline taken out (concealed, blinking, reversed text), "" if nothing is left.
func colourOnly(seq string) string {
	ps := strings.Split(seq[2:len(seq)-1], ";")
	var keep []string
	for i := 0; i < len(ps); i++ {
		n, err := strconv.Atoi(cmpStr(ps[i], "0"))
		if err != nil {
			return ""
		}
		switch {
		case n == 38 || n == 48 || n == 58: // 5;n or 2;r;g;b follow
			k := 3
			if i+1 < len(ps) && ps[i+1] == "2" {
				k = 5
			}
			if i+k > len(ps) {
				i = len(ps)
				break
			}
			if n != 58 {
				keep = append(keep, ps[i:i+k]...)
			}
			i += k - 1
		case n <= 4, n >= 22 && n <= 24, n >= 30 && n <= 39, n >= 40 && n <= 49, n >= 90 && n <= 97, n >= 100 && n <= 107:
			keep = append(keep, ps[i])
		}
	}
	if len(keep) == 0 {
		return ""
	}
	return "\x1b[" + strings.Join(keep, ";") + "m"
}
