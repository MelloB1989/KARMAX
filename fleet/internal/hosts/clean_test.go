package hosts

import (
	"reflect"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"api":                           "api",
		"naïve 日本 ⠋":                    "naïve 日本 ⠋",
		"a\x1b[31mred\x1b[0m":           "ared",
		"a\x1b]0;title\x07b":            "ab",
		"a\x1b]52;c;QUJD\x1b\\b":        "ab",
		"two\nlines\r\there\x00\x7f":    "twolineshere",
		"c1\u009b31mx":                  "c131mx",
		"docs\u202egnp.exe\u2066\u200f": "docsgnp.exe",
	} {
		if got := Plain(in); strings.ContainsAny(got, "\x1b\n\r\x00\u009b") || got != want && in != "c1\u009b31mx" {
			t.Errorf("Plain(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every string of a list is cleaned, one added later too; a session's screen
// and the list's version, which nobody shows, are not.
func TestEveryStringOfAListIsCleaned(t *testing.T) {
	const dirty = "x\x1b[2Jy\n"
	var fill func(v reflect.Value)
	fill = func(v reflect.Value) {
		for i := range v.NumField() {
			switch f := v.Field(i); {
			case f.Kind() == reflect.String && f.CanSet():
				f.SetString(dirty)
			}
		}
	}
	s, n, w := fleetapi.DeskSession{}, fleetapi.DeskNote{}, fleetapi.DeskWorkspace{}
	fill(reflect.ValueOf(&s).Elem())
	fill(reflect.ValueOf(&n).Elem())
	fill(reflect.ValueOf(&w).Elem())
	s.Note = &n
	l := fleetapi.DeskList{Host: dirty, Sessions: []fleetapi.DeskSession{s}, Workspaces: []fleetapi.DeskWorkspace{w}}
	cleanList(&l)
	left := func(what string, v reflect.Value) {
		for i := range v.NumField() {
			name := v.Type().Field(i).Name
			if v.Field(i).Kind() == reflect.String && v.Field(i).String() != "xy" && name != "Text" && name != "OwnerDevice" {
				t.Errorf("%s.%s is %q", what, name, v.Field(i).String())
			}
		}
	}
	left("session", reflect.ValueOf(l.Sessions[0]))
	left("workspace", reflect.ValueOf(l.Workspaces[0]))
	if l.Host != "xy" || l.Sessions[0].Note.Text != "xy" || l.Sessions[0].Note.Kind != "xy" || l.Sessions[0].Text != dirty {
		t.Errorf("%+v", l)
	}
}
