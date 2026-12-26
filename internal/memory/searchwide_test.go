package memory

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const fillerText = "The canteen serves lunch from noon and the lift is slow in the morning. "

func TestShownForAShortTextIsAsItIs(t *testing.T) {
	text := " ## 2026-11-01 — note\n\nMeera is in Pune. "
	if got, cut := ShownFor("a.md", text, "Where is Meera?", 260); cut || got != "## 2026-11-01 — note  Meera is in Pune." {
		t.Errorf("%v %q", cut, got)
	}
}

// The answer is late in the text, in one paragraph or in one of many.
func TestShownForChoosesTheAnswer(t *testing.T) {
	many := "## 2026-11-01 — Building\n\n" + strings.Repeat(fillerText, 8) + "\n\n## 2026-11-04 — Kite launch\n\nThe Kite launch is set for 14 March 2027 with Omar.\n\n## 2026-11-05 — Lift\n\n" + strings.Repeat(fillerText, 8)
	for name, c := range map[string]struct {
		text, q string
		want    []string
	}{
		"one paragraph":           {"## 2026-11-01 — Building\n\n" + strings.Repeat(fillerText, 20) + "The Kite launch is set for 14 March 2027 with Omar. " + fillerText, "When does Kite launch?", []string{"2026-11-01", "14 March 2027", "…"}},
		"one of many":             {many, "When does Kite launch?", []string{"2026-11-04 — Kite launch", "14 March 2027", "…"}},
		"by a name":               {many, "What does Omar do?", []string{"with Omar"}},
		"by a number":             {strings.Repeat("PR #41 is open and PR #43 too. ", 40) + "PR #42 is merged.", "Is PR #42 done?", []string{"PR #42 is merged"}},
		"in one endless sentence": {strings.Repeat("the canteen serves lunch and ", 60) + "the Kite launch is on 14 March 2027 and " + strings.Repeat("the lift is slow and ", 60), "When does Kite launch?", []string{"Kite launch is on 14 March 2027"}},
	} {
		for _, most := range []int{260, 900} {
			got, cut := ShownFor("a.md", c.text, c.q, most)
			if !cut || len(got) > most {
				t.Errorf("%s: cut %v, %d bytes of %d", name, cut, len(got), most)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%s, %d: no %q in %q", name, most, w, got)
				}
			}
		}
	}
	// Nothing of the question in it: how it begins.
	if got, _ := ShownFor("a.md", many, "zebra", 260); !strings.HasPrefix(got, "## 2026-11-01 — Building The canteen") {
		t.Errorf("%q", got)
	}
}

func TestShownForNowTakesTheNewest(t *testing.T) {
	text := "## 2026-11-01 — note\n\nMeera is in the Pune office, at the desk of Meera by the window. " + strings.Repeat(fillerText, 4) +
		"\n\n## 2026-11-07 — note\n\nMeera moved to Goa.\n\n## 2026-11-09 — other\n\nThe printer needs toner. " + strings.Repeat(fillerText, 4) +
		"\n\n## 2026-11-08 — over\n\n" + noLonger + "2026-11-10: Meera is at the Delhi office."
	got, _ := ShownFor("a.md", text, "Where is Meera in the office at the moment?", 260)
	if !strings.Contains(got, "2026-11-07") || !strings.Contains(got, "moved to Goa") {
		t.Errorf("now: %q", got)
	}
	got, _ = ShownFor("a.md", text, "Which desk did Meera have at the window?", 260)
	if !strings.Contains(got, "by the window") {
		t.Errorf("the past: %q", got)
	}
	// What is over keeps the words that say so, however it is found.
	for _, most := range []int{260, 900} {
		got, _ = ShownFor("a.md", text, "Delhi", most)
		if !strings.Contains(got, noLonger+"2026-11-10: Meera is at the Delhi office.") {
			t.Errorf("over: %q", got)
		}
	}
	marked := strings.Repeat(fillerText, 5) + "\n" + earlierUntil + "2026-11-07" + earlierNow + "She moved to Goa. By train." + earlierWas + "Meera is in the Delhi office."
	if got, _ = ShownFor("a.md", marked, "Delhi", 260); !strings.Contains(got, marked[strings.Index(marked, earlierUntil):]) {
		t.Errorf("outdated: %q", got)
	}
	if got, _ = ShownFor("a.md", "[as of 2h0m ago; memory is degraded and this may have changed] "+text, "Meera Goa", 260); !strings.HasPrefix(got, "[as of 2h0m ago; ") || !strings.Contains(got, "Goa") {
		t.Errorf("degraded: %q", got)
	}
}

// Break: at every size, no number, date or "not" is cut, and nothing is longer
// than it may be.
func TestShownForNeverCutsWhatHoldsTogether(t *testing.T) {
	text := "The Kite budget is 12 500 000 rupees and it is not final until 14 March 2027 because Omar did not sign it. " +
		"See PR No. 412 of 3 Nov 2026 for it. Kite is approved. Not for Goa. It costs 5 lakh a month and we don't pay 20 percent more for the Kite é team"
	for _, text := range []string{text, "## 2026-11-01 — Kite\n\n" + strings.Repeat(text+" ", 3), strings.ReplaceAll(text, ". ", ", ")} {
		broken := regexp.MustCompile(`(?i)\b(not|don't)( ?…|$)|\b(it is|did)( ?…|$)|\b12 ?…|12 500 ?…|… ?500|… ?000|\b14 ?…|March ?…|… ?March|… ?2027|No\. ?…|… ?412|\b3 ?…|Nov ?…|… ?Nov|… ?2026 for|approved\. ?…|\b5 ?…|… ?lakh|\b20 ?…|… ?percent`)
		for most := 60; most < len(text); most++ {
			for _, q := range []string{"Kite budget", "Omar sign", "March", "412", "Goa", "percent", "zebra"} {
				got, _ := ShownFor("a.md", text, q, most)
				if m := broken.FindString(got); m != "" || len(got) > most || strings.ContainsRune(got, '\uFFFD') {
					t.Fatalf("%q in %d (%d) breaks at %q: %q", q, most, len(got), m, got)
				}
			}
		}
	}
	if got, _ := ShownFor("a.md", "https://example.com/"+strings.Repeat("x", 30)+"/12345678901234567890", "zebra", 60); strings.ContainsAny(got, "0123456789") {
		t.Errorf("a number is cut in %q", got)
	}
}

func BenchmarkShownFor(b *testing.B) {
	var t strings.Builder
	for i := range 100 {
		fmt.Fprintf(&t, "## 2026-11-%02d — note %d\n\nMeera and team %d moved to desk %d. %s\n\n", i%28+1, i, i, i, fillerText+fillerText)
	}
	for range b.N {
		ShownFor("a.md", t.String(), askMeera, 900)
	}
}
