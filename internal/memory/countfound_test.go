package memory

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A fact the store cut is judged by what its document holds, without asking the
// store: told when all it can be would be told, and held back when that is not sure.
func TestACutFactIsCountedByItsDocument(t *testing.T) {
	own, other := ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now()), ChatSource("whatsapp", "work", "2@g.us", "U1", "m", time.Now())
	long := strings.Repeat("a long word or two ", 4)
	cut, first := docFact{body: long + "…"}, docFact{body: "Another fact."}
	for _, c := range []struct {
		name    string
		f       docFact
		sources map[string][]Source
		told    bool
	}{
		{"its own", cut, map[string][]Source{"x": {own}}, true},
		{"another's", cut, map[string][]Source{"x": {other}}, false},
		{"either", cut, map[string][]Source{"x": {own}, "y": {other}}, false},
		{"the other's is a fact that is there", cut, map[string][]Source{"x": {own}, factHash(first.text()): {other}}, true},
		{"not cut", docFact{body: long}, map[string][]Source{"x": {own}}, false},
	} {
		if got := own.Asker().cutFrom(c.f, []docFact{first, c.f}, c.sources); (len(got) > 0) != c.told {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// What is saved while the rule only counts has its own words and its source.
func TestSaveAsSaid(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	own := ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	if _, err := r.m.SaveAsSaid(context.Background(), MemoryEntry{Content: "The zebra pump is blue.", Category: "context", Source: own}); err != nil {
		t.Fatal(err)
	}
	got, err := r.m.As(own.Asker()).Search(context.Background(), Query{Text: "zebra", TopK: 5})
	if err != nil || len(got) != 1 || !strings.HasSuffix(strings.TrimSpace(got[0].Entry.Content), "The zebra pump is blue.") {
		t.Fatalf("%v %+v", err, got)
	}
	r.f.UseScopes(ScopesOn)
	if got, _ := r.m.As(own.Asker()).Search(context.Background(), Query{Text: "zebra", TopK: 5}); len(got) != 1 {
		t.Error("its own chat is not told it once the rule is on")
	}
}
