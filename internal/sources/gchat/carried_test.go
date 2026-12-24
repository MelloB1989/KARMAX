package gchat

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// What a message carries beside its text is added as new keys only. Without
// them an event is byte for byte what it was; with them, text, title,
// summary and every other key are still byte for byte the same.
func TestCarriedWordsAreNewKeysOnly(t *testing.T) {
	w := New(Config{}, newFake(), memStore{}, newSeen())
	sp := Space{Name: team, DisplayName: "Launch crew", Type: "SPACE"}
	p := Person{Name: "Rahul Verma", Email: "rahul@example.com"}
	plain := msg(team, "m1", "users/300", "", t0)
	before := w.event(acct, me, sp, plain, p)

	rich := plain
	rich.FormattedText = "*deploy* tonight"
	rich.CardText = "Release 4.2\nApproved by QA"
	rich.Attachments = []Attachment{{Name: "plan.pdf", Type: "application/pdf"}, {Name: " "}}
	rich.QuotedMessage = team + "/messages/m0"
	rich.QuotedText = strings.Repeat("é", 3000)
	rich.QuotedAuthor = "users/400"
	after := w.event(acct, me, sp, rich, p)

	if before.Title != after.Title || before.Summary != after.Summary || before.Key != after.Key || before.Type != after.Type {
		t.Fatalf("the carried words changed the event:\n%q\n%q", before.Summary, after.Summary)
	}
	added := map[string]bool{"formatted_text": true, "card_text": true, "attachments": true, "quoted_message": true, "quoted_text": true, "quoted_author": true}
	for k, v := range before.Data {
		if added[k] {
			t.Errorf("a message without %s has the key", k)
		}
		a, _ := json.Marshal(v)
		b, _ := json.Marshal(after.Data[k])
		if string(a) != string(b) {
			t.Errorf("%s: %s became %s", k, a, b)
		}
	}
	for k := range after.Data {
		if _, was := before.Data[k]; !was && !added[k] {
			t.Errorf("unexpected new key %s", k)
		}
	}
	for k := range added {
		if _, ok := after.Data[k]; !ok {
			t.Errorf("%s is missing", k)
		}
	}
	q := after.Data["quoted_text"].(string)
	if !utf8.ValidString(q) || utf8.RuneCountInString(q) > carriedMax {
		t.Errorf("quoted_text is %d runes, valid %v; want at most %d, cut between letters", utf8.RuneCountInString(q), utf8.ValidString(q), carriedMax)
	}
	files, _ := json.Marshal(after.Data["attachments"])
	if string(files) != `[{"name":"plan.pdf","type":"application/pdf"}]` {
		t.Errorf("attachments %s, want the one with a name, as name and type", files)
	}
}
