package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Without Merge no fact takes another's place: both stay, and the older one's
// document is superseded when it holds nothing else.
func TestAnUpdateSupersedesAndKeepsBoth(t *testing.T) {
	const old = "facts/decisions/kestrel.md"
	for name, c := range map[string]struct {
		path, doc           string
		d                   decider
		supersedes, related string
	}{
		"a document of its own": {old, kestrel, decider{verdict: VerdictUpdates, of: "Friday", p: 1}, old, ""},
		"it was wrong":          {old, kestrel, decider{verdict: VerdictContradicts, of: "Friday", p: 1}, old, ""},
		"with other facts":      {old, "Kestrel is ours.\n\n## Kestrel moved\n\n" + kestrel, decider{verdict: VerdictUpdates, of: "Friday", p: 1}, "", old},
		"not sure":              {old, kestrel, decider{verdict: VerdictUpdates, of: "Friday", p: 0.5}, "", old},
		"nobody to ask":         {old, kestrel, decider{err: ErrNoJudgement}, "", old},
		"in one document":       {kpath, kestrel, decider{verdict: VerdictUpdates, of: "Friday", p: 1}, "", ""},
	} {
		for _, on := range []bool{true, false} {
			t.Run(name, func(t *testing.T) {
				r := newOutRig(t)
				r.restart(on)
				r.hold(c.path, c.doc, Internal("test"))
				d := c.d
				r.m.reconcile = &d
				if _, err := r.m.Save(context.Background(), fact("kestrel", monday)); err != nil {
					t.Fatal(err)
				}
				r.restart(on)
				r.settle()
				// A later fact in the new document leaves the mark standing.
				if _, err := r.m.Save(context.Background(), fact("kestrel", "Asha signs the Kestrel notes.")); err != nil {
					t.Fatal(err)
				}
				r.settle()
				if !strings.Contains(r.st.doc(c.path), "Friday") || !strings.Contains(r.st.doc(kpath), "Monday") {
					t.Errorf("outbox %v: a fact is gone: %q and %q", on, r.st.doc(c.path), r.st.doc(kpath))
				}
				if got := r.st.supersedes[kpath]; got != c.supersedes {
					t.Errorf("outbox %v: supersedes %q, want %q", on, got, c.supersedes)
				}
				if got := strings.Join(r.st.related[kpath], " "); got != c.related {
					t.Errorf("outbox %v: related %q, want %q", on, got, c.related)
				}
			})
		}
	}
}

// The same words are not kept twice, wherever they are filed and without
// asking a model, unless this time they say how long they hold.
func TestARepeatIsSkippedWithoutAsking(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newOutRig(t)
		r.restart(on)
		r.hold("facts/decisions/kestrel.md", kestrel, Internal("test"))
		d := &decider{err: errors.New("no model")}
		r.m.reconcile = d
		got, err := r.m.Save(context.Background(), fact("kestrel", "[context][high]  "+strings.ReplaceAll(kestrel, " ", "  ")))
		if err != nil || got.State != SaveSame || d.calls != 0 || r.st.doc(kpath) != "" {
			t.Errorf("outbox %v: %+v, %v, asked %d times, doc %q", on, got, err, d.calls, r.st.doc(kpath))
		}
		until := time.Now().Add(48 * time.Hour)
		e := fact("kestrel", kestrel)
		e.ExpiresAt, e.EndsApart = &until, true
		if got, err := r.m.Save(context.Background(), e); err != nil || got.State == SaveSame || got.ExpiryLost {
			t.Errorf("outbox %v: with an end: %+v, %v", on, got, err)
		}
	}
}
