package desk

import (
	"context"
	"encoding/json"
	"errors"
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
		paste := ""
		if pasteAlone.MatchString(loose(box)) {
			paste = loose(box)
		}
		if !isOf(box, k.Text) || !wholeOf(box, k.Text, paste) || !holdsText(box, k.Text) || besides(box, k.Text) {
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
			if box, _, err := readBox(other); err == nil && (wholeOf(box, k.Text, "") || box == "") {
				t.Errorf("%d: %s, and Enter would send it:\n%s", i, name, other)
			}
		}
		if wholeOf(box, k.Text+" at once", "") || wholeOf(box, "short", "") {
			t.Errorf("%d: it is taken for another text", i)
		}
	}
	if tall < 20 {
		t.Errorf("only %d are taller than their box", tall)
	}
}

// Only the very placeholder that stood for this message is it, not another as long.
func TestAPasteOfOurs(t *testing.T) {
	const ours = "[Pastedtext#4+1line]"
	for box, want := range map[string]bool{
		"[Pasted text #4 +1 line]":           true,
		"[Pasted text #7 +1 line]":           false,
		"[Pasted text #4 +1 line] or not":    false,
		"[Pasted text #4 +1 line][Image #1]": false,
	} {
		if got := wholeOf(box, "one\ntwo", ours); got != want {
			t.Errorf("%q: %v", box, got)
		}
		if wholeOf(box, "one\ntwo", "") {
			t.Errorf("%q: nobody knows which it was", box)
		}
	}
}

// Of a message taller than the box only the end shows: it is sent all the same,
// also when Claude Code does not take the first Enter, and by Enter alone when it was left there.
func TestALongMessageInASmallBox(t *testing.T) {
	t.Parallel()
	text := "From: Ada Example <ada@example.com> (operator, app)\n" + strings.Repeat("many words to be read ", 25) + "end"
	ctx := context.Background()
	d, got, refuse := leftDesk(t)
	set := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sent := func() int { return strings.Count(typed(got), "\n") }
	set(got + ".small")
	set(got + ".misses")
	if err := d.Say(ctx, "chat-1", text, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the message", func() bool { return sent() == 1 })

	set(refuse) // it is pasted, and Enter is not pressed
	if err := d.Say(ctx, "chat-1", text+" too", nil); err == nil || errors.Is(err, ErrUnsure) {
		t.Fatalf("%v", err)
	}
	if is, err := d.Typed(ctx, "chat-1", text+" too"); err != nil || is != TypedStands {
		t.Fatalf("%v %v", is, err)
	}
	os.Remove(refuse)
	set(got + ".misses")
	if err := d.Enter(ctx, "chat-1", text+" too", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second", func() bool { return sent() == 2 })
	if b := typed(got); strings.Count(b, "many words to be read") != 50 || !strings.HasSuffix(strings.TrimSpace(b), `end too "`) {
		t.Errorf("%s", b)
	}
	if mark, _ := d.marks(ctx, "chat-1"); mark != "" {
		t.Error("its mark is left")
	}
}
