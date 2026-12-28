package memory

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func texts(r Recalled) string {
	var b strings.Builder
	for _, x := range r.Results {
		b.WriteString(x.Entry.Content + "\n")
	}
	return b.String()
}

func TestRecallAppliesTheRule(t *testing.T) {
	ctx := context.Background()
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	add := func(subject, text string, s Source) {
		e := fact(subject, text)
		e.Source = s
		if err := r.m.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	a := chatSource("A")
	a.Boundary = "acme"
	add("one", "Kestrel ONE from chat A.", a)
	add("two", "Kestrel TWO for everyone at acme.", Source{Audience: AudienceBoundary, Boundary: "acme"})
	add("three", "Kestrel THREE for the operator.", Internal("review"))
	add("four", "Kestrel FOUR from nowhere known.", Source{})
	r.settle()
	r.st.files["facts/context/five.md"] = "Kestrel FIVE from before sources were kept."

	inB := chatSource("B").Asker()
	inB.Boundary = "acme"
	elsewhere := inB
	elsewhere.Boundary = "other"
	for name, c := range map[string]struct {
		who  Asker
		want string
	}{
		"the operator":            {Asker{Operator: true}, "ONE TWO THREE FOUR FIVE"},
		"the same chat":           {a.Asker(), "ONE TWO"},
		"another chat at acme":    {inB, "TWO"},
		"a chat somewhere else":   {elsewhere, ""},
		"nobody known":            {Asker{}, ""},
		"a boundary with no name": {Asker{Conversation: "x"}, ""},
	} {
		got, err := r.m.Recall(ctx, Query{Text: "Kestrel", TopK: 10}, c.who)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range strings.Fields("ONE TWO THREE FOUR FIVE") {
			if has, want := strings.Contains(texts(got), w), strings.Contains(c.want, w); has != want {
				t.Errorf("%s: %s told = %v, want %v", name, w, has, want)
			}
		}
	}
	got, _ := r.m.Recall(ctx, Query{Text: "Kestrel", TopK: 10}, Asker{Operator: true})
	for _, x := range got.Results {
		if strings.Contains(x.Entry.Content, "ONE") && x.Entry.Source.Conversation != a.Conversation {
			t.Errorf("the operator is not told where it came from: %+v", x.Entry.Source)
		}
	}
}

func TestRecallOffIsTheSearch(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", kestrel)
	r.settle()
	for _, scopes := range []Scoping{ScopesOff, ScopesShadow} {
		r.m.scopes = scopes
		want, err := r.m.SearchSemanticWith("Kestrel", 5, SearchOpts{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, Asker{})
		if err != nil || len(want) == 0 || !reflect.DeepEqual(got.Results, want) {
			t.Errorf("scopes %v: %+v, %v; the search gives %+v", scopes, got.Results, err, want)
		}
	}
}

func TestShadowLogsIdsAndNoText(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", kestrel)
	r.settle()
	core, logs := observer.New(zap.InfoLevel)
	r.m.log, r.m.scopes = zap.New(core), ScopesShadow
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel release", TopK: 5}, chatSource("A").Asker())
	if err != nil || len(got.Withheld) != 1 || got.Withheld[0] != kpath || len(got.Results) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
	if logs.Len() != 1 {
		t.Fatalf("%d log lines", logs.Len())
	}
	line := logs.All()[0].Message
	for _, v := range logs.All()[0].ContextMap() {
		if s, ok := v.(string); ok {
			line += s
		}
	}
	if strings.Contains(line, "Friday") || strings.Contains(line, "release") {
		t.Errorf("the log holds text: %q", line)
	}
}

// A long document reaches a search cut short.
func TestAFactCutShortIsStillKnown(t *testing.T) {
	r := newOutRig(t)
	long := "Kestrel " + strings.Repeat("keeps one more detail about billing ", 20) + "and that is all."
	e := fact("kestrel", long)
	e.Source = chatSource("A")
	if err := r.m.Write(e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	cut := []SearchResult{{Entry: MemoryEntry{ID: kpath, Content: long[:200]}}}
	if got, _, err := r.m.allowed(context.Background(), cut, e.Source.Asker()); err != nil || len(got) != 1 {
		t.Errorf("its own chat: %v, %v", got, err)
	}
	if got, _, _ := r.m.allowed(context.Background(), cut, chatSource("B").Asker()); len(got) != 0 {
		t.Errorf("another chat: %v", got)
	}
}

func TestLinesFromRelatedMemoriesAreTheOperators(t *testing.T) {
	r := newOutRig(t)
	e := fact("kestrel", kestrel)
	e.Source = chatSource("A")
	if err := r.m.Write(e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	hit := []SearchResult{{Entry: MemoryEntry{ID: kpath, Content: kestrel + relationMark + "owner: a private line"}}}
	got, _, err := r.m.allowed(context.Background(), hit, e.Source.Asker())
	if err != nil || len(got) != 1 || got[0].Entry.Content != kestrel {
		t.Errorf("%+v, %v", got, err)
	}
}

// The store's snippet can quote a part of the document its content leaves out.
func TestAnExcerptIsOnlyWhatIsTold(t *testing.T) {
	r := newOutRig(t)
	e := fact("kestrel", kestrel)
	e.Source = chatSource("A")
	if err := r.m.Write(e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	hit := []SearchResult{{Entry: MemoryEntry{ID: kpath, Content: kestrel}, Excerpt: "a private line"}}
	got, _, err := r.m.allowed(context.Background(), hit, e.Source.Asker())
	if err != nil || len(got) != 1 || got[0].Excerpt != kestrel {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestRecallOnTheLocalStore(t *testing.T) {
	m := localManager(t)
	m.scopes = ScopesOn
	for chat, text := range map[string]string{"A": "Kestrel ships on Friday.", "B": "Kestrel is over budget."} {
		e := fact("kestrel", "[context][medium] "+text)
		e.Source = chatSource(chat)
		if err := m.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, chatSource("A").Asker())
	if err != nil || !strings.Contains(texts(got), "Friday") || strings.Contains(texts(got), "budget") {
		t.Errorf("%q, %v", texts(got), err)
	}
}

func TestScopesFromEnv(t *testing.T) {
	for v, want := range map[string]Scoping{"": ScopesOff, "1": ScopesOn, "maybe": ScopesOff, "shadow": ScopesShadow, "count": ScopesCount, " On ": ScopesOn} {
		t.Setenv("KARMAX_MEMORY_SCOPES", v)
		if got := ScopesFromEnv(); got != want {
			t.Errorf("%q = %v, want %v", v, got, want)
		}
	}
}
