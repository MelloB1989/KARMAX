package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Two sections of one document that the store gives one address: a forget of
// that address takes the one the store answers for it, and the other stays,
// in the store and in what KARMAX shows, with the outbox and without.
func TestASectionHandleTakesOneSection(t *testing.T) {
	for _, c := range []struct{ name, a, b string }{
		{"devanagari", "2026-11-05 — आशा", "2026-11-05 — बो"},
		{"telugu", "2026-11-05 — అమ్మ", "2026-11-05 — నాన్న"},
		{"equal headers", "Desk", "Desk"},
		{"emoji", "2026-11-05 🎉", "2026-11-05 🚀"},
	} {
		for _, outbox := range []bool{true, false} {
			r := newOutRig(t)
			if !outbox {
				r.restart(false)
			}
			r.st.set(func() {
				r.st.files[oldPath] = "Lead.\n\n## " + c.a + "\n\nAsha is in Pune.\n\n## " + c.b + "\n\nBo is in Goa."
			})
			h := oldPath + "#" + serverSlug(c.a)
			if ok, err := r.m.ForgetFact(WithEveryMemory(context.Background()), h); !ok || err != nil {
				t.Fatalf("%s outbox=%v: %v %v", c.name, outbox, ok, err)
			}
			if outbox {
				r.settle()
			}
			stored := r.files()[oldPath]
			e, _ := r.m.load(context.Background(), oldPath)
			if e == nil {
				t.Fatalf("%s outbox=%v: the document is gone: %q", c.name, outbox, stored)
			}
			asha, bo := strings.Contains(stored, "Pune"), strings.Contains(stored, "Goa")
			if asha == bo {
				t.Errorf("%s outbox=%v: store %q", c.name, outbox, stored)
			}
			if strings.Contains(e.Content, "Pune") != asha || strings.Contains(e.Content, "Goa") != bo {
				t.Errorf("%s outbox=%v: shown %q, stored %q", c.name, outbox, e.Content, stored)
			}
			if !strings.Contains(e.Content, "Lead.") {
				t.Errorf("%s outbox=%v: the lead went: %q", c.name, outbox, e.Content)
			}
		}
	}
}

// Equal header and equal words: to forget the fact is every copy of it.
func TestEqualSectionsGoTogether(t *testing.T) {
	r := newOutRig(t)
	r.st.set(func() {
		r.st.files[oldPath] = "Lead.\n\n## Desk\n\nIt opens at nine.\n\n## Desk\n\nIt opens at nine.\n\n## Other\n\nSomething else."
	})
	if ok, err := r.m.ForgetFact(WithEveryMemory(context.Background()), oldPath+"#desk"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	r.settle()
	if got := r.files()[oldPath]; strings.Contains(got, "nine") || !strings.Contains(got, "Something else") {
		t.Errorf("store %q", got)
	}
}

// The store answers a section with words that are no one section's: only the
// words the caller was shown say which, and without them nothing is taken.
func TestASectionTheStoreMergedNeedsTheShownWords(t *testing.T) {
	const doc = "## Desk\n\nIt opens at nine.\n\n## Desk\n\nIt opens at ten."
	merged := "It opens at nine.\n\nIt opens at ten."
	if _, _, err := section(context.Background(), oldPath+"#desk", doc, "Desk", merged); !errors.Is(err, ErrSeveralSections) {
		t.Errorf("err %v, want ErrSeveralSections", err)
	}
	body, cut, err := section(WithShown(context.Background(), "It opens at ten."), oldPath+"#desk", doc, "Desk", merged)
	if err != nil || body != "It opens at ten." || cut != cutOf("Desk", "It opens at ten.") {
		t.Errorf("%q %q %v", body, cut, err)
	}
	if cutSections(doc, []string{cut}) != "## Desk\n\nIt opens at nine." {
		t.Errorf("cut %q", cutSections(doc, []string{cut}))
	}
}

// What a forget by its section handle hid is not shown under that handle, as
// the store answers a section: with its title.
func TestAForgottenSectionIsNotShownByItsHandle(t *testing.T) {
	for _, outbox := range []bool{true, false} {
		r := newOutRig(t)
		if !outbox {
			r.restart(false)
		}
		r.st.set(func() { r.st.held = outbox })
		r.st.set(func() {
			r.st.files[oldPath] = "## Desk\n\nIt opens at nine.\n\n## Desk\n\nIt opens at ten."
		})
		r.m.ForgetFact(WithEveryMemory(context.Background()), oldPath+"#desk")
		g := r.m.remote
		got, ok := g.asKnownBut(oldPath+"#desk", "Desk", "It opens at nine.", g.now().Add(-1), false)
		if ok && strings.Contains(got, "nine") {
			t.Errorf("outbox=%v: the forgotten section is shown: %q", outbox, got)
		}
		if got, ok := g.asKnownBut(oldPath+"#desk", "Desk", "It opens at ten.", g.now().Add(-1), false); !ok || got == "" {
			t.Errorf("outbox=%v: the other section is hidden", outbox)
		}
		// A snippet or a definition comes with no title: known by its words.
		if got, ok := g.asKnown(oldPath+"#desk", "It opens at nine.", time.Time{}); ok && got != "" {
			t.Errorf("outbox=%v: the forgotten section's snippet is shown: %q", outbox, got)
		}
		if got, ok := g.asKnown(oldPath+"#desk", "It opens at ten.", time.Time{}); !ok || got == "" {
			t.Errorf("outbox=%v: the other section's snippet is hidden", outbox)
		}
	}
}
