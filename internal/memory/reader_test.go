package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
)

// Every way to read memory, as an asker may.
func TestEveryReadAppliesTheRule(t *testing.T) {
	ctx := context.Background()
	for _, local := range []bool{false, true} {
		r := newOutRig(t)
		m := r.m
		if local {
			m = localManager(t)
		}
		e := fact("kestrel", kestrel)
		if err := m.Write(e); err != nil {
			t.Fatal(err)
		}
		e = fact("heron", "Heron moved to Friday too.")
		e.Source = chatSource("A")
		if err := m.Write(e); err != nil {
			t.Fatal(err)
		}
		if !local {
			r.settle()
		}
		handles, err := m.As(TheOperator).Search(ctx, Query{Text: "Friday", TopK: 5})
		if err != nil || len(handles) != 2 {
			t.Fatalf("local %v: %+v, %v", local, handles, err)
		}
		texts := func(in []MemoryEntry, err error) string {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
			out := ""
			for _, e := range in {
				out += e.Content + "\n"
			}
			return out
		}
		reads := map[string]func(Reader) string{
			"search": func(r Reader) string {
				got, err := r.Search(ctx, Query{Text: "Friday", TopK: 5})
				var in []MemoryEntry
				for _, x := range got {
					in = append(in, x.Entry)
				}
				return texts(in, err)
			},
			"the exact search": func(r Reader) string {
				got, err := r.Search(ctx, Query{Text: "Friday", TopK: 5, Exact: true})
				var in []MemoryEntry
				for _, x := range got {
					in = append(in, x.Entry)
				}
				return texts(in, err)
			},
			"recent": func(r Reader) string { return texts(r.Recent(ctx, 5)) },
			"load": func(r Reader) string {
				var in []MemoryEntry
				for _, h := range handles {
					e, err := r.Load(ctx, h.Entry.ID)
					if err != nil {
						t.Fatal(err)
					}
					if e != nil {
						in = append(in, *e)
					}
				}
				return texts(in, nil)
			},
		}
		if local {
			reads["survey"] = func(r Reader) string { return texts(r.Survey(ctx, 5)) }
			reads["older"] = func(r Reader) string { return texts(r.Older(ctx, time.Now().Add(time.Hour), 5)) }
			reads["rows"] = func(r Reader) string {
				rows, err := r.Rows(ctx, 5)
				if err != nil {
					t.Fatal(err)
				}
				out := ""
				for _, e := range rows {
					out += e.Content + "\n"
				}
				return out
			}
		}
		for name, read := range reads {
			for _, c := range []struct {
				scopes       Scoping
				who          string
				asker        Asker
				kestrel, her bool
			}{
				{ScopesOff, "nobody", Asker{}, true, true},
				{ScopesShadow, "nobody", Asker{}, true, true},
				{ScopesOn, "the operator", TheOperator, true, true},
				{ScopesOn, "nobody", Asker{}, false, false},
				// The rows are what no chat is ever shown.
				{ScopesOn, "the chat", chatSource("A").Asker(), false, name != "rows"},
				{ScopesOn, "another chat", chatSource("B").Asker(), false, false},
			} {
				m.scopes = c.scopes
				got := read(m.As(c.asker))
				if strings.Contains(got, "Kestrel") != c.kestrel || strings.Contains(got, "Heron") != c.her {
					t.Errorf("local %v, scopes %v: %s tells %s %q", local, c.scopes, name, c.who, got)
				}
			}
		}
		m.scopes = ScopesOn
		if _, err := m.As(chatSource("A").Asker()).History(kpath); !errors.Is(err, ErrOperatorsOnly) {
			t.Errorf("a chat reads the history: %v", err)
		}
		if _, err := m.As(chatSource("A").Asker()).Graph(ctx, 5); !errors.Is(err, ErrOperatorsOnly) {
			t.Errorf("a chat reads the graph: %v", err)
		}
		if _, err := m.As(chatSource("A").Asker()).Ask(ctx, "what moved?", 5); !errors.Is(err, ErrNoAgent) {
			t.Errorf("a chat asks the store's agent: %v", err)
		}
		// Whoever forgets to say who asks is told nothing.
		if got, _ := m.SearchSemanticWith("Friday", 5, SearchOpts{}); len(got) != 0 {
			t.Errorf("a plain search tells %+v", got)
		}
		if got, _ := m.Recent(5); len(got) != 0 {
			t.Errorf("a plain listing tells %+v", got)
		}
	}
}

func TestTheRuleIsNotSwitchedOnWhileAReaderIsNotConverted(t *testing.T) {
	was := Unconverted
	defer func() { Unconverted = was }()
	t.Setenv("KARMAX_MEMORY_SCOPES", "on")
	for _, c := range []struct {
		list []string
		want Scoping
	}{{nil, ScopesOn}, {[]string{"internal/x.go read"}, ScopesShadow}} {
		Unconverted = c.list
		r := newOutRig(t)
		f := NewFactory(t.TempDir(), r.db, zap.NewNop())
		t.Cleanup(f.StopAll)
		m := f.For("a", "a")
		if m.scopes != c.want {
			t.Errorf("%v: scopes = %v from the environment", c.list, m.scopes)
		}
		f.UseScopes(ScopesOn)
		if m.scopes != c.want {
			t.Errorf("%v: scopes = %v once set", c.list, m.scopes)
		}
	}
}

// Some readers of a chat know the account it is read through and some do not.
func TestAChatIsItselfWhateverAccountItIsReadThrough(t *testing.T) {
	filed := ChatSource("whatsapp", "", "room-1", "", "", time.Now())
	live := func(account, chat string) Asker {
		return SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
			"channel_type": "whatsapp", "karmax_channel_id": account, "channel_id": chat}}).Asker()
	}
	if !live("main", "room-1").may(filed) {
		t.Error("a chat is not told what it said")
	}
	if live("main", "room-2").may(filed) {
		t.Error("another chat is told it")
	}
	work := ChatSource("whatsapp", "work", "room-1", "", "", time.Now())
	if live("main", "room-1").may(work) {
		t.Error("the same id in another account is another chat")
	}
	if got := Narrowest(filed, ChatSource("whatsapp", "main", "room-1", "", "", time.Now())); got.audience() == AudienceOperator {
		t.Errorf("two facts of one chat are the operator's: %+v", got)
	}
}

func TestAChatIsToldWhatItSaidThoughALongerFactHoldsIt(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", "Kestrel moved to Friday because Acme pays more.")
	r.settle()
	e := fact("kestrel", "Kestrel moved to Friday")
	e.Source = chatSource("A")
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.m.scopes = ScopesOn
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, e.Source.Asker())
	if err != nil || len(got.Results) != 1 || strings.Contains(got.Results[0].Entry.Content, "Acme") {
		t.Errorf("%+v, %v", got, err)
	}
}

func TestAChatIsToldEverySectionItSaid(t *testing.T) {
	r := newOutRig(t)
	e := fact("kestrel", kestrel+"\n\n## On call\n\nKestrel is on call.")
	e.Source = chatSource("A")
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.m.scopes = ScopesOn
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, e.Source.Asker())
	if err != nil || len(got.Results) != 1 || !strings.Contains(got.Results[0].Entry.Content, "on call") || !strings.Contains(got.Results[0].Entry.Content, "Friday") {
		t.Errorf("%+v, %v", got, err)
	}
}
