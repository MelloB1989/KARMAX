package memory

import (
	"context"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var recordMarkOff = flag.Bool("record-markoff", false, "write testdata/markoff.txt anew")

// askedJudge writes down every question put to the model, and says "new".
type askedJudge struct{ out *strings.Builder }

func (j askedJudge) Reconcile(_ context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	fmt.Fprintf(j.out, "asked %q", e.Content)
	for _, h := range held {
		fmt.Fprintf(j.out, " | %q", h.Text)
	}
	j.out.WriteString("\n")
	return Decision{Verdict: VerdictNew}, nil
}

// With the memory rules on and the marks off, what is asked, answered and
// stored is what it was before there were marks. testdata/markoff.txt was made
// at 23277bc0, the last commit without them.
func TestWithMarksOff(t *testing.T) {
	const depot = "The Kite depot opens its northern gate for every delivery van at seven in the morning"
	at := time.Now().Truncate(24 * time.Hour).Add(-20 * day)
	var got strings.Builder
	for _, mode := range []FactsMode{FactsHere, FactsTold} {
		for _, exact := range []string{"", "told"} {
			fmt.Fprintf(&got, "=== mode %v exact %q\n", mode, exact)
			t.Setenv("KARMAX_MEMORY_FACTS", exact) // which says how ends are kept
			r := newFactsRig(t)
			r.m.facts.Mode, r.m.reconcile = mode, askedJudge{&got}
			for i, text := range []string{
				depot + ".",
				depot + "!", // word for word
				strings.Replace(depot, "delivery ", "", 1) + ".", // one word less
				depot + " now.",                                   // one word more
				depot + ". The van is blue.",                      // another sentence
				strings.Replace(depot, "seven", "eight", 1) + ".", // another word
				strings.Replace(depot, "seven", "7", 1) + ".",     // another number
				"The van is blue.",                                // a part of one held
				"Kite is on alder.",
				"Kite is on birch.",
			} {
				e := MemoryEntry{Role: "system", Content: text, Category: "context", Importance: 3, OccurredAt: at.Add(time.Duration(i) * time.Hour),
					Source: ChatSource("chat", "acct", "team", "ana", fmt.Sprint("m", i), at.Add(time.Duration(i)*time.Hour))}
				s := r.keep(e)
				fmt.Fprintf(&got, "saved %s was %q\n", s.State, s.Was)
			}
			var docs map[string]string
			r.st.set(func() { docs = maps.Clone(r.st.files) })
			for _, p := range slices.Sorted(maps.Keys(docs)) {
				fmt.Fprintf(&got, "held %s %q\n", p, docs[p])
			}
			fmt.Fprintf(&got, "shown %q\n", r.recall("When does the Kite depot open?", TheOperator))
		}
	}
	all := strings.ReplaceAll(got.String(), at.Format(time.DateOnly), "<day>")
	file := filepath.Join("testdata", "markoff.txt")
	if *recordMarkOff {
		if err := os.WriteFile(file, []byte(all), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Split(all, "\n"), strings.Split(string(want), "\n")
	for i := range max(len(a), len(b)) {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			t.Fatalf("line %d differs from testdata/markoff.txt:\n got %q\nwant %q", i+1, a[min(i, len(a)-1)], b[min(i, len(b)-1)])
		}
	}
}
