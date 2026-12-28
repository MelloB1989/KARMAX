package desk

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
)

// testdata/boxes.json has messages pasted into a real Claude Code (2.1.356) on
// screens of 41 to 100 columns and 14 to 24 rows, and what its input box showed.
func TestTheBoxOfALongMessage(t *testing.T) {
	b, err := os.ReadFile("testdata/boxes.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []struct{ Text, Screen string }
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	tall := 0
	for i, k := range all {
		box, _, err := readBox(k.Screen)
		if err != nil {
			t.Errorf("%d: %v\n%s", i, err, k.Screen)
			continue
		}
		if !isOf(box, k.Text) || !wholeOf(box, k.Text) || !holdsText(box, k.Text) || besides(box, k.Text) {
			hidden, cols, shown, _ := scrolled(box)
			t.Errorf("%d: it is not known as its own (%d hidden, %d columns):\n%q\n%q", i, hidden, cols, shown, k.Text)
		}
		if _, _, _, is := scrolled(box); !is {
			continue
		}
		tall++
		rows := strings.Split(k.Screen, "\n")
		for name, other := range map[string]string{
			"words after it":    strings.Replace(k.Screen, rows[2], rows[2]+" or not", 1),
			"much before it":    regexp.MustCompile(`↑ \d+ more`).ReplaceAllString(k.Screen, "↑ 60 more"),
			"its end is hidden": strings.Replace(k.Screen, rows[0], strings.Replace(rows[0], "↑", "↓", 1), 1),
		} {
			if box, _, err := readBox(other); err == nil && (wholeOf(box, k.Text) || box == "") {
				t.Errorf("%d: %s, and Enter would send it:\n%s", i, name, other)
			}
		}
		if wholeOf(box, k.Text+" at once") || wholeOf(box, "short") {
			t.Errorf("%d: it is taken for another text", i)
		}
	}
	if tall < 20 {
		t.Errorf("only %d are taller than their box", tall)
	}
}

func TestAPasteOfOurs(t *testing.T) {
	for box, want := range map[string]bool{
		"[Pasted text #1 +1 line]":           true,
		"[Pasted text #7 +1 line]":           true,
		"[Pasted text #1 +2 lines]":          false,
		"[Pasted text #1]":                   false,
		"[Pasted text #1 +1 line] or not":    false,
		"[Pasted text #1 +1 line][Image #1]": false,
	} {
		if got := wholeOf(box, "one\ntwo"); got != want {
			t.Errorf("%q: %v", box, got)
		}
	}
	if !wholeOf("[Pasted text #1]", "one") {
		t.Error("one line")
	}
}
