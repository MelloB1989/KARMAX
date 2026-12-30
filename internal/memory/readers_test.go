package memory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Every way to read memory says what is outdated of it. A new method of Reader
// or Manager that hands out memory fails TestEveryReaderIsListed until it is
// here: under a probe, or in unmarkedReads with the reason it needs none.

// unmarkedReads are the methods that hand out something of a memory without the marks.
var unmarkedReads = map[string]string{
	"Reader.AsStored":             "word for word, for comparing notes; the scan test lists its callers",
	"Reader.History":              "what a memory used to say, which is its whole point; the scan test lists its callers",
	"Manager.Marks":               "the marks themselves, both sentences with their days",
	"Manager.FactsFrom":           "the facts of one source, to be forgotten",
	"Manager.FindDuplicates":      "compares notes; nothing outside this package calls it",
	"Manager.Save":                "what became of a write",
	"Manager.SaveAsSaid":          "what became of a write",
	"Manager.ReplaceFact":         "what became of a write",
	"Manager.SaveInPlaceOf":       "what became of a write",
	"Reader.Sees":                 "yes or no, without a word of the memory",
	"Reader.Filed":                "when rows the caller already read were told, and the tag they are filed under",
	"Manager.AddNote":             "the note just written, for the work record",
	"Manager.SourceOfFacts":       "where facts came from, not what they say",
	"Manager.SourceOfFactsIn":     "the same",
	"Manager.ReadProfile":         "the profile, which is no note and is never marked",
	"Manager.ProfileSections":     "the same",
	"Manager.ProfileSectionNamed": "the same",
	"Manager.ProfilePath":         "a path",
	"Manager.Namespace":           "a name",
	"Manager.RemoteStatus":        "the state of the store",
	"Reader.Closed":               "yes or no, whether this reader is kept from anything",
	"Manager.SaveHowto":           "what became of a write",
	"Manager.HeldHowtos":          "what waits for the operator's yes and is no memory yet, word for word",
	"Manager.Move":                "the operator's own command (karmax memory people move): it moves facts word for word, and hands back the facts it moved for the undo file",
	"Manager.Holds":               "the same command: the facts a Move would take, word for word, for the undo file written before it",
	"Manager.MoveBack":            "the same command, for an undo: the facts it took back, word for word",
	"Manager.Finds":               "the same command: where the facts stood, by hash, with the headers, tags and sources an undo must put back as they were; it goes into the operator's undo file only, and a mark in it would be written into the memory. The scan test lists its callers, and those of the other three",
	"Manager.HowtoNote":           "a how-to has no marks: a changed step takes the old one's place (TestAReplacedStepIsNotShown), and what only a fact contradicts is shown under a line that says to check it (TestAFactDoesNotMarkAHowto)",
	"Manager.ShowHowto":           "the same document for the operator, who asked for it by its name; without that line",
	"Manager.MergeNotes":          "word for word, for the merge, which compares them; a note that a mark speaks of is held (TestAMarkedOrUncomparedNoteIsHeld)",
	"Manager.UndoMerges":          "the operator's own command (karmax memory merge undo): the notes it put back, word for word, of which their paths are shown",
	"Manager.Export":              "a copy of the local rows for the operator, word for word",
}

// asNobody are the methods of Manager that are the Reader's of another name.
var asNobody = map[string]string{"Search": "Search", "SearchWith": "Search", "SearchSemantic": "Search", "SearchSemanticWith": "Search",
	"Answer": "Ask", "Recent": "Recent", "Survey": "Survey", "Older": "Older", "Load": "Load", "Graph": "Graph", "History": "History"}

type probe func(ctx context.Context, m *Manager, handles []string) (string, error)

func shownOf[T any](all []T, err error, of func(T) string) (string, error) {
	var out []string
	for _, x := range all {
		out = append(out, of(x))
	}
	return strings.Join(out, "\n"), err
}

func entryText(e MemoryEntry) string           { return e.Content }
func hitText(r SearchResult) string            { return r.Entry.Content + "\n" + r.Excerpt }
func rowText(e store.StoredMemoryEntry) string { return e.Content }
func nodeText(n store.PageIndexNode) string    { return n.Title + "\n" + n.Summary + "\n" + n.SearchText }
func plainOf(m *Manager) Reader                { return m.As(TheOperator) }

// remoteReads are the probes with GitLoom as the store, and localReads those
// of the local rows.
var remoteReads = map[string]probe{
	"Manager.Recall": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := m.Recall(ctx, Query{Text: kiteAsk, TopK: 5}, TheOperator)
		return shownOf(got.Results, err, hitText)
	},
	"Reader.Search": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Search(ctx, Query{Text: "Kite stages", TopK: 5, Exact: true})
		return shownOf(got, err, hitText)
	},
	"Reader.Ask": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Ask(ctx, kiteAsk, 5)
		if errors.Is(err, ErrNoAgent) { // the caller searches instead
			return "", nil
		}
		return got.Answer, err
	},
	"Reader.Recent": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Recent(ctx, 5)
		return shownOf(got, err, entryText)
	},
	"Reader.Survey": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Survey(ctx, 5)
		return shownOf(got, err, entryText)
	},
	"Reader.Older": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Older(ctx, time.Now().Add(1000*time.Hour), 5)
		return shownOf(got, err, entryText)
	},
	"Reader.Load": func(ctx context.Context, m *Manager, handles []string) (string, error) {
		var all []MemoryEntry
		for _, h := range handles {
			e, err := plainOf(m).Load(ctx, h)
			if err != nil {
				return "", err
			}
			if e != nil {
				all = append(all, *e)
			}
		}
		return shownOf(all, nil, entryText)
	},
	"Reader.PersonPages": func(ctx context.Context, m *Manager, handles []string) (string, error) {
		// What PersonPages reads once it knows whose folders: the pages
		// themselves, as the operator may see them.
		return shownOf(plainOf(m).pages(ctx, handles), nil, hitText)
	},
	"Reader.Graph": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		g, err := plainOf(m).Graph(ctx, 5)
		if err != nil || g == nil {
			return "", err
		}
		out := ""
		for _, n := range g.Nodes {
			out += n.Title + "\n" + n.Content + "\n"
		}
		return out, nil
	},
}

var localReads = map[string]probe{
	"Reader.Rows": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Rows(ctx, 5)
		return shownOf(got, err, rowText)
	},
	"Reader.FindRows": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).FindRows(ctx, "alder", 5)
		return shownOf(got, err, rowText)
	},
	"Reader.Nodes": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		got, err := plainOf(m).Nodes(ctx, "alder", 5)
		return shownOf(got, err, nodeText)
	},
	"Reader.NodesUnder": func(ctx context.Context, m *Manager, _ []string) (string, error) {
		var out string
		seen := map[string]bool{}
		var walk func(id string) error
		walk = func(id string) error {
			if seen[id] {
				return nil
			}
			seen[id] = true
			got, err := plainOf(m).NodesUnder(ctx, id)
			for _, n := range got {
				out += nodeText(n) + "\n"
				if err := walk(n.NodeID); err != nil {
					return err
				}
			}
			return err
		}
		err := walk("root")
		return out, err
	},
	"Reader.Node": func(ctx context.Context, m *Manager, handles []string) (string, error) {
		out := ""
		for _, h := range handles {
			n, _, err := plainOf(m).Node(ctx, h)
			if err != nil {
				return "", err
			}
			out += nodeText(n) + "\n"
		}
		return out, nil
	},
	"Reader.Tree": func(_ context.Context, m *Manager, _ []string) (string, error) {
		tree, err := plainOf(m).Tree()
		return strings.ReplaceAll(tree, `","`, "\n"), err
	},
}

func TestEveryReaderIsListed(t *testing.T) {
	have := map[string]bool{}
	for _, typ := range []reflect.Type{reflect.TypeFor[Reader](), reflect.TypeFor[*Manager]()} {
		for i := range typ.NumMethod() {
			fn := typ.Method(i)
			name := strings.TrimPrefix(typ.String(), "*")
			name = strings.TrimPrefix(name, "memory.") + "." + fn.Name
			hands := typ == reflect.TypeFor[Reader]() || fn.Name == "Export"
			for j := range fn.Type.NumOut() {
				hands = hands || handsText(fn.Type.Out(j), nil)
			}
			if !hands || fn.Name == "As" {
				continue
			}
			have[name] = true
			_, remote := remoteReads[name]
			_, local := localReads[name]
			same := typ != reflect.TypeFor[Reader]() && asNobody[fn.Name] != ""
			if !remote && !local && !same && unmarkedReads[name] == "" {
				t.Errorf("%s hands out memory and is not known here: go through markEntries and give it a probe, or say in unmarkedReads why it needs neither", name)
			}
		}
	}
	for name := range unmarkedReads {
		if !have[name] {
			t.Errorf("unmarkedReads lists %s, which is no reader any more", name)
		}
	}
}

// handsText reports a type that can carry the text of a memory.
func handsText(t reflect.Type, seen []reflect.Type) bool {
	if t == reflect.TypeFor[error]() || t == reflect.TypeFor[time.Time]() || slices.Contains(seen, t) {
		return false
	}
	seen = append(seen, t)
	switch t.Kind() {
	case reflect.String, reflect.Interface:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
		return handsText(t.Elem(), seen)
	case reflect.Struct:
		for i := range t.NumField() {
			if t.Field(i).IsExported() && handsText(t.Field(i).Type, seen) {
				return true
			}
		}
	}
	return false
}

// leaks are the lines that tell the outdated sentence as if it were so.
func leaks(text string) (out []string) {
	for _, l := range strings.Split(text, "\n") {
		if i := strings.Index(l, "on alder"); i >= 0 && !strings.Contains(l[:i], earlierUntil) {
			out = append(out, l)
		}
	}
	return out
}

func TestEveryReaderTellsWhatIsOutdated(t *testing.T) {
	ctx := context.Background()
	b := newMarks(t)
	b.say("m1", onAlder, b.clock.now().Add(-48*time.Hour))
	b.settle()
	b.say("m2", onBirch, b.clock.now())
	b.settle()
	var handles []string
	older := ""
	b.st.set(func() {
		for p, doc := range b.st.files {
			handles = append(handles, p)
			if strings.Contains(doc, onAlder) {
				older = p
			}
		}
	})
	b.st.extra = func(w http.ResponseWriter, r *http.Request) bool {
		q := r.URL.Query()
		var nodes, hits []any
		for p, doc := range b.st.files {
			title := "Kite"
			if p == older {
				title = onAlder
			}
			nodes = append(nodes, map[string]any{"path": p, "tier": "facts", "kind": "context", "title": title})
			hits = append(hits, map[string]any{"path": p, "content": doc, "score": 0.5,
				"related": []any{map[string]any{"path": older, "label": "about", "snippet": onAlder}}})
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/graph"):
			writeJSON(w, map[string]any{"nodes": nodes})
		case q.Get("mode") == "agentic":
			writeJSON(w, map[string]any{"answer": onAlder, "memories": hits})
		case strings.HasPrefix(r.URL.Path, "/v1/retrieve") && q.Get("q") != "":
			writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
		default:
			return false
		}
		return true
	}
	run := func(m *Manager, probes map[string]probe, handles []string) {
		for name, read := range probes {
			got, err := read(ctx, m, handles)
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if name != "Reader.Ask" && !strings.Contains(got, "alder") {
				t.Errorf("%s does not show the outdated sentence at all, so this proves nothing:\n%s", name, got)
			}
			if l := leaks(got); len(l) > 0 {
				t.Errorf("%s tells what is outdated as if it were so: %q", name, l)
			}
		}
	}
	run(b.m, remoteReads, handles)

	m := localManager(t)
	m.facts = &facts{FactsConfig: FactsConfig{Mode: FactsMark, People: newOffice(), Now: b.clock.now}, db: m.db, log: zap.NewNop(), spaces: map[string]*space{}}
	m.reconcile = &slotJudge{}
	handles = nil
	for i, text := range []string{onAlder, onBirch} {
		if _, err := m.Save(ctx, b.note(fmt.Sprint("l", i), text, b.clock.now().Add(time.Duration(i-2)*time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := m.db.ListMemoryEntries(m.namespace, 5)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		handles = append(handles, r.ID)
	}
	m.rebuildTree()
	run(m, localReads, handles)
}

// What a reader was shown and writes back is the note again, without what was
// said about it.
func TestAMarkIsNotWrittenBack(t *testing.T) {
	b := newMarks(t)
	b.say("m1", onAlder, b.clock.now().Add(-48*time.Hour))
	b.say("m2", onBirch, b.clock.now())
	b.settle()
	var shown string
	for _, r := range b.outRig.recall(kiteAsk, TheOperator).Results {
		if strings.Contains(r.Entry.Content, earlierUntil) {
			shown = r.Entry.Content
		}
	}
	if shown == "" {
		t.Fatal("nothing is shown as outdated")
	}
	if got := b.m.masked(shown); strings.Contains(got, earlierUntil) || strings.Contains(got, "now:") || !strings.Contains(got, onAlder) {
		t.Errorf("written back as %q, from %q", got, shown)
	}
}

// A step that was changed is not shown again, also while the change is still
// on its way to GitLoom.
func TestAReplacedStepIsNotShown(t *testing.T) {
	a, b := deployHowto(), deployHowto()
	b.Steps = []string{"Run make image", "Push the image to the registry", "Run kestrelctl deploy --env staging"}
	r := howtoRig(t, recordedJudge{a.Name: {a.Name: VerdictUpdates}})
	r.howto(a, Internal("test"))
	r.settle()
	if got := r.howto(b, Internal("test")); got.State != SaveReplaced {
		t.Fatalf("%+v", got)
	}
	for _, when := range []string{"on its way", "delivered"} {
		if there := strings.Contains(r.st.doc(deployPath), "rollout staging"); there != (when == "on its way") {
			t.Fatalf("%s: the old step in GitLoom: %v", when, there)
		}
		shown, err := r.m.ShowHowto(context.Background(), deployPath, TheOperator)
		if err != nil {
			t.Fatal(err)
		}
		note := r.m.HowtoNote(context.Background(), "read: put kestrel on staging", TheOperator)
		for name, got := range map[string]string{"ShowHowto": shown, "HowtoNote": note} {
			if !strings.Contains(got, "kestrelctl deploy --env staging") || strings.Contains(got, "rollout staging") {
				t.Errorf("%s, %s:\n%s", when, name, got)
			}
		}
		r.settle()
	}
}

// What a fact says later does not mark a how-to that says otherwise: both
// readers show the old sentence, and the note says to check it.
func TestAFactDoesNotMarkAHowto(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	b := newMarks(t)
	b.m.howtos = recordedJudge{}
	h := Howto{Name: "Stage Kite", When: "a Kite release candidate is ready", Steps: []string{"Build it", onAlder}, Examples: []string{kiteAsk, "put a Kite candidate on its stage", "try the next Kite release"}}
	b.howto(h, Internal("test"))
	b.say("m1", onAlder, b.clock.now().Add(-48*time.Hour))
	b.settle()
	b.say("m2", onBirch, b.clock.now())
	b.settle()
	if marks, err := b.m.Marks(time.Time{}, 10); err != nil || len(marks) != 1 {
		t.Fatalf("the fact itself is not marked, so this proves nothing: %+v %v", marks, err)
	}
	shown, err := b.m.ShowHowto(context.Background(), h.Path(), TheOperator)
	if err != nil || !strings.Contains(shown, onAlder) || strings.Contains(shown, earlierUntil) {
		t.Errorf("shown as %q, %v", shown, err)
	}
	if note := b.m.HowtoNote(context.Background(), "read: "+kiteAsk, TheOperator); !strings.Contains(note, onAlder) || !strings.Contains(note, "check it still fits") {
		t.Errorf("noted as %q", note)
	}
}

// rules.md read by the person it is about, by every way but PersonPages, with
// scopes as they are live.
func TestR10RulesInShadowScopes(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.f.UseScopes(ScopesOn) // else no rules.md is written
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	rule := about("Omar Haddad", "Never promise Omar Haddad a date without asking first.")
	rule.Part, rule.Source = KindRule, Internal("t")
	at := r.save(rule)
	r.f.UseScopes(ScopesShadow)
	if !isRulesPath(at) {
		t.Fatalf("filed at %s", at)
	}
	h := "15550001111@s.whatsapp.net"
	omar := ChatSource("whatsapp", "", h, h, "m9", time.Now()).Asker()
	if e, _ := r.m.As(omar).Load(context.Background(), at); e != nil {
		t.Fatalf("the person reads %s", at)
	}
}

// A rule of the operator's is in no list, search or history of another's.
func TestRulesAreTheOperatorsOnEveryRead(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.f.UseScopes(ScopesOn) // else no rules.md is written
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	rule := about("Omar Haddad", "Never promise Omar Haddad a date without asking first.")
	rule.Part, rule.Source = KindRule, Internal("t")
	at := r.save(rule)
	r.f.UseScopes(ScopesShadow)
	if !isRulesPath(at) {
		t.Fatalf("filed at %s", at)
	}
	h := "15550001111@s.whatsapp.net"
	ctx, omar := context.Background(), r.m.As(ChatSource("whatsapp", "", h, h, "m9", time.Now()).Asker())
	q := Query{Text: "promise Omar Haddad a date", TopK: 5}
	if got, err := r.m.As(TheOperator).Search(ctx, q); err != nil || len(got) == 0 {
		t.Fatalf("the operator finds %v %v", got, err)
	}
	for what, read := range map[string]func() (int, error){
		"search": func() (int, error) { got, err := omar.Search(ctx, q); return len(got), err },
		"exact":  func() (int, error) { q := q; q.Exact = true; got, err := omar.Search(ctx, q); return len(got), err },
		"recent": func() (int, error) { got, err := omar.Recent(ctx, 10); return len(got), err },
		"survey": func() (int, error) { got, err := omar.Survey(ctx, 10); return len(got), err },
	} {
		if n, err := read(); err != nil || n != 0 {
			t.Errorf("%s: %d results, %v", what, n, err)
		}
	}
	if _, err := omar.History(at); !errors.Is(err, ErrOperatorsOnly) {
		t.Errorf("history: %v", err)
	}
	if _, err := omar.Ask(ctx, "what about Omar Haddad?", 3); !errors.Is(err, ErrNoAgent) {
		t.Errorf("ask: %v", err)
	}
}
