package memory

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"
)

// nearOrderBefore is how near ordered what it found before byNearness: the
// score taken inside the comparison.
func nearOrderBefore(out []held, text, asked string) {
	score := func(h held) float64 {
		words := h.fact.header + " " + h.fact.body
		return max(matchScore(text, words), matchScore(asked, words))
	}
	slices.SortStableFunc(out, func(a, b held) int {
		return cmp.Or(cmp.Compare(score(b), score(a)), newestFirst(a.at, b.at, a.path, b.path))
	})
}

// madeUpHeld is n made-up facts from a small vocabulary, so that many share a
// score, and from few documents and days, so that many share a date and a
// document too.
func madeUpHeld(n int) []held {
	r := rand.New(rand.NewSource(7))
	words := []string{"delivery", "contoso", "invoice", "monday", "office", "lead", "berlin", "pricing", "renewal", "laptop", "standup", "budget"}
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	out := make([]held, n)
	for i := range out {
		var body string
		for range 3 + r.Intn(8) {
			body += words[r.Intn(len(words))] + " "
		}
		out[i] = held{
			path: fmt.Sprintf("facts/work/doc-%d.md", r.Intn(40)),
			fact: docFact{header: words[r.Intn(len(words))], body: body},
			at:   base.Add(time.Duration(r.Intn(20)) * 24 * time.Hour),
		}
	}
	return out
}

func TestNearIsOrderedAsBeforeWithItsScoresTakenOnce(t *testing.T) {
	text, asked := "who leads delivery at contoso", "contoso renewal pricing"
	got, want := madeUpHeld(2000), madeUpHeld(2000)
	byNearness(got, text, asked)
	nearOrderBefore(want, text, asked)
	for i := range want {
		if got[i].path != want[i].path || got[i].fact != want[i].fact || !got[i].at.Equal(want[i].at) {
			t.Fatalf("at %d: %s %q, before %s %q", i, got[i].path, got[i].fact.text(), want[i].path, want[i].fact.text())
		}
	}
}

func BenchmarkNearOrder(b *testing.B) {
	text, asked := "who leads delivery at contoso", "contoso renewal pricing"
	all := madeUpHeld(2000)
	for _, c := range []struct {
		name string
		sort func([]held, string, string)
	}{{"before", nearOrderBefore}, {"after", byNearness}} {
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				b.StopTimer()
				out := slices.Clone(all)
				b.StartTimer()
				c.sort(out, text, asked)
			}
		})
	}
}
