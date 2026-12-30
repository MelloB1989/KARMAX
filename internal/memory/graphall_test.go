package memory

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

// wholeLoom is a store whose own graph holds a part of the memory only: the
// facts of one folder and a tie or two, while its tree holds every folder.
func wholeLoom(t *testing.T, graph http.HandlerFunc) *Manager {
	t.Helper()
	l := &datedLoom{docs: []loomDoc{
		{path: PersonPath("ada-example", PartProfile), summary: "Ada keeps bees.", created: may(1), updated: may(1)},
		{path: PersonPath("ada-example", PartRules), summary: "Ask Ada before sharing.", created: may(1), updated: may(1)},
		{path: "facts/projects/atlas.md", summary: "Atlas ships in June.", created: may(2), updated: may(2)},
		{path: "facts/context/greenhouse.md", summary: "The greenhouse needs a new door.", created: may(3), updated: may(3), tags: []string{"Greenhouse"}},
		{path: "facts/context/1a2b3c4d.md", summary: "Rain is due on Friday.", created: may(4), updated: may(4)},
		{path: "notes/2026-05/plans.md", summary: "Plans for the summer.", created: may(5), updated: may(5)},
	}}
	srv := fakeGitLoom(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/v1/graph" {
			graph(w, r)
			return true
		}
		return l.handle(w, r)
	})
	m, _ := managerWithGitLoom(t, srv.URL)
	return m
}

// partOfTheGraph is what the live store answers: the nodes of one folder, and
// ties among them and to a document the tree does not hold.
func partOfTheGraph(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"nodes": []any{
			map[string]any{"path": "facts", "kind": "dir"},
			map[string]any{"path": "facts/context/greenhouse.md", "kind": "file", "tier": "facts", "title": "Greenhouse"},
			map[string]any{"path": "facts/context/1a2b3c4d.md", "kind": "file", "tier": "facts"},
		},
		"edges": []any{
			map[string]any{"src": PersonPath("ada-example", PartProfile), "dst": "facts/projects/atlas.md", "label": "works on"},
			map[string]any{"src": PersonPath("ada-example", PartRules), "dst": "facts/projects/atlas.md", "label": "about"},
			map[string]any{"src": "facts/context/greenhouse.md", "dst": "facts/context/1a2b3c4d.md"},
			map[string]any{"src": "facts/context/greenhouse.md", "dst": "facts/gone.md", "label": "mentions"},
		},
	})
}

func graphOf(t *testing.T, m *Manager, who Asker, limit int) *Graph {
	t.Helper()
	g, err := m.As(who).Graph(context.Background(), limit)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func linksOf(g *Graph) []string {
	var out []string
	for _, l := range g.Links {
		out = append(out, l.FromID+" "+l.Relation+" "+l.ToID)
	}
	slices.Sort(out)
	return out
}

func TestTheGraphHoldsEveryFolder(t *testing.T) {
	waitFor(t, time.Second)
	g := graphOf(t, wholeLoom(t, partOfTheGraph), TheOperator, 1200)
	subjects := map[string]string{}
	for _, n := range g.Nodes {
		subjects[n.ID] = n.Subject
		_, _, inFolder := PersonOfPath(n.ID) // undated there, see graphDates.list
		if n.Title == "" || n.Content == "" || n.Category == "" || n.At == "" && !inFolder {
			t.Errorf("a node without its fields: %+v", n)
		}
	}
	want := map[string]string{
		PersonPath("ada-example", PartProfile): "ada example",
		PersonPath("ada-example", PartRules):   "ada example",
		"facts/projects/atlas.md":              "atlas",
		"facts/context/greenhouse.md":          "greenhouse",
		"facts/context/1a2b3c4d.md":            "context",
		"notes/2026-05/plans.md":               "notes",
	}
	if !sameMap(subjects, want) {
		t.Errorf("nodes and subjects %v, want %v", subjects, want)
	}
	if g.Total != len(want) || g.LeftOut != 0 || g.Truncated {
		t.Errorf("total %d, left out %d, truncated %v", g.Total, g.LeftOut, g.Truncated)
	}
	wantLinks := []string{
		PersonPath("ada-example", PartProfile) + " works on facts/projects/atlas.md",
		PersonPath("ada-example", PartRules) + " about facts/projects/atlas.md",
		"facts/context/greenhouse.md related facts/context/1a2b3c4d.md",
	}
	slices.Sort(wantLinks)
	if got := linksOf(g); !slices.Equal(got, wantLinks) {
		t.Errorf("links %v, want %v", got, wantLinks)
	}
	for _, n := range g.Nodes {
		if n.ID == "facts/context/greenhouse.md" && (n.Title != "Greenhouse" || !slices.Equal(n.Tags, []string{"Greenhouse"})) {
			t.Errorf("the store's title and the memory's own tags: %+v", n)
		}
	}
}

func sameMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// A note only the operator may read does not become a node, nor a tie, for
// anybody else; a reader the scopes close is not answered at all.
func TestTheGraphShowsOthersNoMoreThanTheList(t *testing.T) {
	waitFor(t, 50*time.Millisecond)
	m := wholeLoom(t, partOfTheGraph)
	rules := PersonPath("ada-example", PartRules)
	for _, n := range graphOf(t, m, Asker{}, 1200).Nodes {
		if n.ID == rules {
			t.Errorf("the rules are shown: %+v", n)
		}
	}
	for _, l := range graphOf(t, m, Asker{}, 1200).Links {
		if l.FromID == rules || l.ToID == rules {
			t.Errorf("a tie to the rules is shown: %+v", l)
		}
	}
	if g := graphOf(t, m, TheOperator, 1200); !slices.ContainsFunc(g.Nodes, func(n GraphNode) bool { return n.ID == rules }) {
		t.Error("the operator does not see the rules")
	}
	if _, err := m.As(Asker{Strict: true}).Graph(context.Background(), 1200); !errors.Is(err, ErrOperatorsOnly) {
		t.Errorf("a strict reader is answered: %v", err)
	}
}

// The limit keeps the most tied, then the newest; it says how many it left out,
// and the ties to those go with them.
func TestTheGraphsLimitKeepsTheMostTiedThenTheNewest(t *testing.T) {
	waitFor(t, time.Second)
	g := graphOf(t, wholeLoom(t, partOfTheGraph), TheOperator, 4)
	var ids []string
	for _, n := range g.Nodes {
		ids = append(ids, n.ID)
	}
	// atlas has two ties; of the four with one, 1a2b3c4d is told May 4 and the
	// greenhouse May 3, and Ada's folder is undated.
	want := []string{"facts/projects/atlas.md", "facts/context/1a2b3c4d.md", "facts/context/greenhouse.md", PersonPath("ada-example", PartProfile)}
	if !slices.Equal(ids, want) {
		t.Errorf("kept %v, want %v", ids, want)
	}
	if g.Total != 6 || g.LeftOut != 2 || !g.Truncated {
		t.Errorf("total %d, left out %d, truncated %v", g.Total, g.LeftOut, g.Truncated)
	}
	if got := linksOf(g); len(got) != 2 {
		t.Errorf("links %v, want the two between kept nodes", got)
	}
}

// Without the store's graph, in time or at all, the nodes come without ties.
func TestTheGraphWithoutTheStoresGraph(t *testing.T) {
	was := graphTiesWait
	graphTiesWait = 100 * time.Millisecond
	t.Cleanup(func() { graphTiesWait = was })
	waitFor(t, 50*time.Millisecond)
	for name, graph := range map[string]http.HandlerFunc{
		"failing": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
		},
		"slow": func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			partOfTheGraph(w, r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			began := time.Now()
			g := graphOf(t, wholeLoom(t, graph), TheOperator, 1200)
			if took := time.Since(began); took > 3*time.Second {
				t.Errorf("held up for %v", took)
			}
			if len(g.Nodes) != 6 || len(g.Links) != 0 {
				t.Errorf("%d nodes and %d links, want 6 and none", len(g.Nodes), len(g.Links))
			}
		})
	}
}
