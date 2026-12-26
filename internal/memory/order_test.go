package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// oneOrder asks the same thing 50 times and fails unless every answer is want.
func oneOrder(t *testing.T, want []string, ask func() []string) {
	t.Helper()
	for i := range 50 {
		if got := ask(); !slices.Equal(got, want) {
			t.Fatalf("run %d:\n got %v\nwant %v", i, got, want)
		}
	}
}

func storedRow(m *Manager, id, content string) store.StoredMemoryEntry {
	return store.StoredMemoryEntry{ID: id, AgentID: m.agentID, Namespace: m.namespace, Role: "system", Content: content, Category: "context"}
}

func ids(rs []SearchResult) (out []string) {
	for _, r := range rs {
		out = append(out, r.Entry.ID)
	}
	return
}

// equals puts eight rows in the local store that a search cannot tell apart by
// score: the first half older than the rest, and each half of one moment. The
// answer is the order they belong in.
func equals(t *testing.T, m *Manager) []string {
	t.Helper()
	var newer, older []string
	for i, id := range []string{"c", "a", "d", "b", "g", "e", "h", "f"} {
		if err := m.db.InsertMemoryEntry(storedRow(m, id, "Kestrel release note.")); err != nil {
			t.Fatal(err)
		}
		at := "2020-01-01 00:00:00"
		if i >= 4 {
			at = "2020-01-02 00:00:00"
			newer = append(newer, id)
		} else {
			older = append(older, id)
		}
		if _, err := m.db.DB().Exec(`UPDATE memory_entries SET created_at = ? WHERE id = ?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(newer)
	slices.Sort(older)
	return append(newer, older...)
}

func TestLocalTiesComeInOneOrder(t *testing.T) {
	m := localManager(t)
	want := equals(t, m)
	oneOrder(t, want, func() []string {
		res, err := m.SearchSemantic("Kestrel release", 20)
		if err != nil {
			t.Fatal(err)
		}
		return ids(res)
	})
	oneOrder(t, want, func() []string { // one word, as the plain search takes a phrase
		res, err := m.Search("Kestrel", 20)
		if err != nil {
			t.Fatal(err)
		}
		return ids(res)
	})
}

func TestTheFallbackAndWhatIsQueuedComeInOneOrder(t *testing.T) {
	r := newOutRig(t)
	want := equals(t, r.m)
	var queued []string
	for i := range 4 {
		queued = append(queued, r.save(fmt.Sprintf("subject%d", i), fmt.Sprintf("Kestrel release item %d.", i)).ID)
		r.clock.advance(time.Second)
	}
	slices.Reverse(queued)
	r.down(true)
	// What is queued fits no better than what is stored: it comes after it.
	oneOrder(t, append(want, queued...), func() []string {
		res, err := r.m.SearchSemantic("Kestrel release", 20)
		if err != nil {
			t.Fatal(err)
		}
		return ids(res)
	})
}

// The fake store lists what it finds in map order, all with one score.
func TestRemoteTiesMergedWithTheQueueComeInOneOrder(t *testing.T) {
	r := newOutRig(t)
	var stored []string
	for _, s := range []string{"d", "b", "f", "a", "e", "c"} {
		p := "facts/context/" + s + ".md"
		r.st.files[p] = "Kestrel release part " + s + "."
		stored = append(stored, p)
	}
	slices.Sort(stored)
	first := r.save("one", "Kestrel release item one.").ID
	r.clock.advance(time.Second)
	second := r.save("two", "Kestrel release item two.").ID
	want := append(stored, second, first) // the queued fit no better: after the stored
	for _, scopes := range []Scoping{ScopesOff, ScopesOn} {
		r.m.scopes = scopes
		oneOrder(t, want, func() []string { return ids(r.recall20("Kestrel release")) })
		oneOrder(t, want[:4], func() []string { return ids(r.recall20("Kestrel release")[:4]) })
	}
}

func (r *outRig) recall20(q string) []SearchResult {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: q, TopK: 20}, Asker{Operator: true})
	if err != nil {
		r.t.Fatal(err)
	}
	return got.Results
}

func TestTiesFollowTheStoresOrderOtherwise(t *testing.T) {
	at := time.Unix(1700000000, 0)
	hit := func(id string, score float64, age time.Duration) SearchResult {
		return SearchResult{Entry: MemoryEntry{ID: id, CreatedAt: at.Add(-age)}, Score: score}
	}
	got := []SearchResult{hit("low", 0.2, 0), hit("b", 0.5, time.Hour), hit("c", 0.5, 0), hit("a", 0.5, 0), hit("top", 0.9, 0)}
	settleTies(got)
	if want := []string{"low", "a", "c", "b", "top"}; !slices.Equal(ids(got), want) {
		t.Errorf("got %v, want %v: a store ranks by more than the score it reports", ids(got), want)
	}
	unscored := []SearchResult{hit("b", 0, time.Hour), hit("a", 0, 0)}
	settleTies(unscored)
	if ids(unscored)[0] != "b" {
		t.Error("a store that reports no scores is ranked by its order alone")
	}
}

func TestNotesComeInOneOrder(t *testing.T) {
	e, clock := worktest.New(t)
	m := localManager(t)
	m.notes = e
	var same []string
	for i := range 4 {
		src := chatSource(fmt.Sprintf("chat%d", i)) // each in its own boundary
		n, err := m.AddNote(context.Background(), expiring("Kestrel release is frozen.", clock.Now().Add(time.Hour), src))
		if err != nil {
			t.Fatal(err)
		}
		same = append(same, n.ID)
	}
	slices.Sort(same)
	clock.Add(time.Minute)
	n, err := m.AddNote(context.Background(), expiring("Kestrel release is thawed.", clock.Now().Add(time.Hour), chatSource("late")))
	if err != nil {
		t.Fatal(err)
	}
	oneOrder(t, append([]string{n.ID}, same...), func() []string {
		res, err := m.SearchSemantic("Kestrel release", 20)
		if err != nil {
			t.Fatal(err)
		}
		return ids(res)
	})
}

func TestCandidatesComeInOneOrder(t *testing.T) {
	r := newOutRig(t)
	for _, s := range []string{"d", "b", "f", "a", "e", "c"} {
		r.hold("facts/context/"+s+".md", "Kestrel release part "+s+".", Internal("test"))
	}
	r.save("one", "Kestrel release item one.")
	r.save("two", "Kestrel release item two.")
	ask := func() (out []string) {
		for _, h := range r.m.near(context.Background(), fact("kestrel", "Kestrel release"), 5, func([]Source) bool { return true }) {
			out = append(out, h.path)
		}
		return
	}
	want := ask()
	if len(want) != 5 || !strings.HasSuffix(want[0], "two.md") {
		t.Fatalf("candidates = %v, want five, the newest first", want)
	}
	oneOrder(t, want, ask)
}

func TestListsOfOneMomentComeInOneOrder(t *testing.T) {
	r := newOutRig(t)
	for _, s := range []string{"d", "b", "f", "a", "e", "c"} {
		r.st.files["facts/context/"+s+".md"] = "Kestrel release part " + s + "."
	}
	m := localManager(t)
	equals(t, m)
	for name, x := range map[string]*Manager{"remote": r.m, "local": m} {
		list := func() (out []string) {
			got, err := x.Older(context.Background(), time.Now().Add(time.Hour), 5)
			if err != nil {
				t.Fatal(name, err)
			}
			for _, e := range got {
				out = append(out, e.ID)
			}
			return
		}
		oneOrder(t, list(), list)
	}
}

var _ work.Notes = (*work.Engine)(nil)
