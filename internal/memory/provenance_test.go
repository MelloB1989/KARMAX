package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

func chatSource(chat string) Source {
	return ChatSource("slack", "work", chat, "someone", "m1", time.Unix(1700000000, 0))
}

func TestSourceOfAnEvent(t *testing.T) {
	at := time.Unix(1700000000, 0)
	msg := bus.Event{Kind: bus.EventCommsMessage, Timestamp: at, Payload: map[string]any{
		"channel_type": "slack", "karmax_channel_id": "work", "channel_id": "C1", "sender_id": "U1", "message_id": "m1"}}
	got := SourceOf(msg)
	if got.Channel != "slack" || got.Account != "work" || got.Chat != "C1" || got.Person != "U1" || got.MessageID != "m1" || !got.At.Equal(at) {
		t.Errorf("source = %+v", got)
	}
	if got.Conversation == "" || got.Audience != got.Conversation {
		t.Errorf("the audience of a chat message is its chat: %+v", got)
	}
	other := msg
	other.Payload = map[string]any{"channel_type": "slack", "karmax_channel_id": "home", "channel_id": "C1", "sender_id": "U1"}
	if SourceOf(other).Conversation == got.Conversation {
		t.Error("one chat id on two accounts is one conversation")
	}
	if ChatSource("slack", "work", "C1", "", "", at).Conversation != got.Conversation {
		t.Error("ChatSource and SourceOf name one chat differently")
	}
	if tick := SourceOf(bus.Event{Kind: "cron", Timestamp: at}); tick.Audience != AudienceOperator || tick.Operator {
		t.Errorf("an event from no chat = %+v, want the operator's audience and no operator asking", tick)
	}
}

func TestNarrowest(t *testing.T) {
	a, b := chatSource("A"), chatSource("B")
	wide := Source{Channel: "slack", Audience: AudienceBoundary}
	inOther := wide
	inOther.Boundary = "other"
	for name, c := range map[string]struct {
		of   []Source
		want string
	}{
		"nothing":               {nil, AudienceOperator},
		"one chat":              {[]Source{a, a}, a.Audience},
		"two chats":             {[]Source{a, b}, AudienceOperator},
		"a chat and everyone":   {[]Source{wide, a}, a.Audience},
		"everyone and a chat":   {[]Source{a, wide}, a.Audience},
		"a chat and an unknown": {[]Source{a, {}}, AudienceOperator},
		"two boundaries":        {[]Source{wide, inOther}, AudienceOperator},
		"two chats, then one":   {[]Source{a, b, a}, AudienceOperator},
	} {
		if got := Narrowest(c.of...).Audience; got != c.want {
			t.Errorf("%s: audience = %q, want %q", name, got, c.want)
		}
	}
	if got := Narrowest(a, b); got.Chat != "" || got.Channel != "slack" {
		t.Errorf("it keeps what they agree on and nothing else: %+v", got)
	}
}

// Two chats write about one subject, so into one document.
func TestAFactKeepsItsOwnSourceInASharedDocument(t *testing.T) {
	for _, on := range []bool{false, true} {
		r := newOutRig(t)
		r.restart(on)
		r.m.scopes = ScopesOn
		inA, inB := fact("kestrel", "Kestrel ships on Friday, said chat A."), fact("kestrel", "Kestrel is over budget, said chat B.")
		inA.Source, inB.Source = chatSource("A"), chatSource("B")
		for _, e := range []MemoryEntry{inA, inB} {
			if err := r.m.Write(e); err != nil {
				t.Fatal(err)
			}
		}
		for _, sent := range []bool{false, true} {
			if sent {
				r.settle()
			}
			got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, inA.Source.Asker())
			if err != nil {
				t.Fatal(err)
			}
			var seen string
			for _, x := range got.Results {
				seen += x.Entry.Content + x.Excerpt
			}
			if !strings.Contains(seen, "Friday") || strings.Contains(seen, "budget") || len(got.Withheld) == 0 {
				t.Errorf("outbox %v, sent %v: chat A is told %q", on, sent, seen)
			}
		}
	}
}

func TestADocumentsTagIsTheOperatorsOnceItsFactsDiffer(t *testing.T) {
	a, b := chatSource("A"), chatSource("B")
	first := settleAudience([]string{"kestrel"}, nil, a)
	if len(first) != 2 || !strings.HasPrefix(first[1], audiencePrefix) || len(first[1]) > maxTagLen {
		t.Fatalf("tags = %v", first)
	}
	r := ToGitLoom(fact("kestrel", kestrel), kpath, nil)
	stored := asStored(r, time.Time{}, time.Now())
	stored.UserTags = first
	if got := settleAudience(first, &stored, a); strings.Join(got, ",") != strings.Join(first, ",") {
		t.Errorf("the same chat again: %v", got)
	}
	if got := settleAudience(first, &stored, b); got[len(got)-1] != "aud:operator" || len(got) != 2 {
		t.Errorf("another chat: %v", got)
	}
	stored.UserTags = []string{"kestrel"}
	if got := settleAudience([]string{"kestrel"}, &stored, a); len(got) != 1 {
		t.Errorf("a document with no tag is the operator's and stays so: %v", got)
	}
}

func TestAMergeIsForTheNarrowestAudience(t *testing.T) {
	r := newOutRig(t)
	write := func(subject, chat string) {
		e := fact(subject, "Fact about "+subject+".")
		e.Source = chatSource(chat)
		if err := r.m.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	write("one", "A")
	write("two", "A")
	write("three", "B")
	r.settle()
	r.st.files["facts/context/four.md"] = "From before sources were kept."
	p := func(s string) string { return "facts/context/" + s + ".md" }
	if got := r.m.SourceOfFacts([]string{p("one"), p("two")}).Audience; got != chatSource("A").Audience {
		t.Errorf("both from A: %q", got)
	}
	for _, with := range []string{p("three"), p("four"), p("missing")} {
		if got := r.m.SourceOfFacts([]string{p("one"), with}).Audience; got != AudienceOperator {
			t.Errorf("with %s: %q, want the operator's", with, got)
		}
	}
}

func TestReplacingFactsLeavesTheRest(t *testing.T) {
	doc := "Opening fact.\n\n## A\n\nFact A.\n\n## B\n\nFact B."
	if got, ok := removeFacts(doc, []string{"Fact  A."}); !ok || got != "Opening fact.\n\n## B\n\nFact B." {
		t.Errorf("remove: %v %q", ok, got)
	}
	if got, ok := removeFacts(doc, []string{"Fact"}); ok || got != doc {
		t.Errorf("part of a fact is not the fact: %q", got)
	}
	if got, ok := replaceFacts(doc, []string{"Fact A."}, "Fact C.", "C"); !ok || got != "Opening fact.\n\n## C\n\nFact C.\n\n## B\n\nFact B." {
		t.Errorf("replace: %v %q", ok, got)
	}
	if got, ok := replaceFacts(doc, []string{"Opening fact."}, "New opening.", "x"); !ok || !strings.HasPrefix(got, "New opening.\n\n## A") {
		t.Errorf("replace the opening: %v %q", ok, got)
	}
}
