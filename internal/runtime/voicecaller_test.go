package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeBook struct {
	contact bookContact
	found   bool
	// contacts, when set, are the numbers the book holds.
	contacts map[string]bookContact
	recent   []bookMessage
	asked    string
}

func (f *fakeBook) Contact(_ context.Context, digits string) (bookContact, bool) {
	f.asked = digits
	if f.contacts != nil {
		c, ok := f.contacts[digits]
		return c, ok
	}
	return f.contact, f.found
}

func (f *fakeBook) Recent(context.Context, string, int) []bookMessage { return f.recent }

type fakeCallerMemory struct{ asked string }

func (f *fakeCallerMemory) linesWithin(text string, _ int, _ time.Duration) []string {
	f.asked = text
	return []string{"The office lease ends in June.", "Asha runs the bakery on Mill Road.", "Call the bakery on 555 010-0123 before nine."}
}

func TestOnlyATelephoneNumberIsLookedUp(t *testing.T) {
	for peer, want := range map[string]string{
		"15550100123@s.whatsapp.net": "15550100123", "+15550100123": "15550100123", "15550100123:4@s.whatsapp.net": "15550100123",
		"120363000000000001@g.us": "", "99887766554433@lid": "", "anonymous": "", "": "", "12345": "",
	} {
		if got := callerDigits(peer); got != want {
			t.Errorf("callerDigits(%q) = %q, want %q", peer, got, want)
		}
	}
}

func TestACallerIsKnownByTheirNumber(t *testing.T) {
	book := &fakeBook{found: true, contact: bookContact{Saved: "Asha Bakery", Chosen: "asha ✨", Chat: "15550100123@s.whatsapp.net",
		Notes: []string{"Supplies the office on Fridays."}},
		recent: []bookMessage{{At: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC), Text: "Can you do forty loaves?"},
			{At: time.Date(2026, 3, 2, 9, 5, 0, 0, time.UTC), FromMe: true, Text: "Yes, by Friday."}}}
	mem := &fakeCallerMemory{}
	c := newCallerCard("", "", true)
	c.fill("15550100123", book, mem)
	got := c.brief()
	for _, want := range []string{`this number is "Asha Bakery"`, "can be forged", "Supplies the office on Fridays.",
		"Asha runs the bakery on Mill Road.", "them: Can you do forty loaves?", "the operator's side: Yes, by Friday.", "Never recite it"} {
		if !strings.Contains(got, want) {
			t.Errorf("the card lacks %q:\n%s", want, got)
		}
	}
	if book.asked != "15550100123" || mem.asked != "Asha Bakery" {
		t.Errorf("looked up %q in the book and %q in memory", book.asked, mem.asked)
	}
	if c.Name() != "Asha Bakery" {
		t.Errorf("name %q", c.Name())
	}
	if strings.Contains(got, "office lease") {
		t.Errorf("a memory that does not name the caller was put on their card:\n%s", got)
	}
}

func TestTheOperatorsSavedNameComesBeforeTheServices(t *testing.T) {
	book := &fakeBook{found: true, contact: bookContact{Saved: "A. Rao", Chosen: "asha"}}
	c := newCallerCard("", "Asha Rao", false)
	c.fill("15550100123", book, nil)
	if got := c.brief(); !strings.Contains(got, `saved as "Asha Rao"`) || strings.Contains(got, "A. Rao") || strings.Contains(got, "forged") {
		t.Errorf("card:\n%s", got)
	}
	c = newCallerCard("Asha on the line", "Asha Rao", false)
	if got := c.brief(); !strings.Contains(got, `under the name "Asha on the line"`) {
		t.Errorf("the name a call came with was not kept:\n%s", got)
	}
}

func TestANameTheCallerChoseIsSaidToBeTheirs(t *testing.T) {
	c := newCallerCard("", "", false)
	c.fill("15550100123", &fakeBook{found: true, contact: bookContact{Chosen: "asha ✨"}}, nil)
	if got := c.brief(); !strings.Contains(got, "has not saved this number") || !strings.Contains(got, "chose themselves") {
		t.Errorf("card:\n%s", got)
	}
}

func TestAnUnknownNumberSaysNothing(t *testing.T) {
	mem := &fakeCallerMemory{}
	c := newCallerCard("", "", true)
	c.fill("15550100199", &fakeBook{}, nil)
	if got := c.brief(); got != "" {
		t.Errorf("a card about nobody:\n%s", got)
	}
	c.fill("15550100199", &fakeBook{}, mem)
	if mem.asked != "5550100199" {
		t.Errorf("without a name memory is asked for the number as it is dialled at home, got %q", mem.asked)
	}
	if got := c.brief(); strings.Contains(got, "by that name") || strings.Contains(got, "bakery") {
		t.Errorf("a number nobody wrote down, and no name to find anything by:\n%s", got)
	}
	c = newCallerCard("", "", false)
	c.fill("15550100123", &fakeBook{}, mem)
	if got := c.brief(); !strings.Contains(got, "where this number is written down") || !strings.Contains(got, "before nine") || strings.Contains(got, "Mill Road") {
		t.Errorf("only the memory that holds the number is about it:\n%s", got)
	}
	if c := newCallerCard("+1 555 010 0123", "Asha Rao", false); c.Name() != "Asha Rao" {
		t.Errorf("a number sent in the name's place was taken for a name: %q", c.Name())
	}
	if got := (*callerCard)(nil).brief(); got != "" || (*callerCard)(nil).Name() != "" {
		t.Error("the operator's own call has no card and must say nothing")
	}
}

func TestTheBookTakesOnlyTheNumberItself(t *testing.T) {
	var hit map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/contacts/lookup":
			_ = json.NewEncoder(w).Encode(hit)
		case "/messages":
			if r.URL.Query().Get("chat_ref") != "15550100123@s.whatsapp.net" || r.URL.Query().Get("limit") != "2" {
				t.Errorf("asked for %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]any{
				{"content": "second\nline", "timestamp": "2026-03-02T09:05:00Z", "is_from_me": true},
				{"content": "first", "timestamp": "2026-03-02T09:00:00Z"},
				{"content": "", "timestamp": "2026-03-02T09:06:00Z"},
			}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	book := newWacliBook(srv.URL + "/")
	contact := func(phone string, group bool) map[string]any {
		return map[string]any{"resolved": map[string]any{"jid": "15550100123@s.whatsapp.net", "is_group": group,
			"contact": map[string]any{"phone": phone, "first_name": "Asha", "push_name": " asha ", "notes": "Pays  on\ntime."}}}
	}
	hit = contact("15550100123", false)
	c, ok := book.Contact(context.Background(), "15550100123")
	if !ok || c.Saved != "Asha" || c.Chosen != "asha" || c.Chat != "15550100123@s.whatsapp.net" || len(c.Notes) != 1 || c.Notes[0] != "Pays on time." {
		t.Fatalf("contact %+v, %v", c, ok)
	}
	// What is remembered of a contact is read whole: its end is what is open with them.
	remembered := strings.Repeat("Asha is a college friend. ", 50) + "She is owed the camera back by 2026-03-09."
	hit = contact("15550100123", false)
	hit["resolved"].(map[string]any)["contact"].(map[string]any)["memory"] = remembered
	if c, _ := book.Contact(context.Background(), "15550100123"); len(c.Notes) != 2 || !strings.HasSuffix(c.Notes[1], "by 2026-03-09.") {
		t.Fatalf("what is remembered of a contact was cut short: %d notes", len(c.Notes))
	}
	// A likeness is not the caller: another number, or a group of that name.
	hit = contact("15550100124", false)
	if _, ok := book.Contact(context.Background(), "15550100123"); ok {
		t.Error("another number's contact was taken for the caller")
	}
	hit = contact("15550100123", true)
	if _, ok := book.Contact(context.Background(), "15550100123"); ok {
		t.Error("a group was taken for the caller")
	}
	msgs := book.Recent(context.Background(), "15550100123@s.whatsapp.net", 2)
	if len(msgs) != 2 || msgs[0].Text != "first" || msgs[1].Text != "second line" || !msgs[1].FromMe {
		t.Errorf("messages %+v", msgs)
	}
	if _, ok := newWacliBook("http://127.0.0.1:1").Contact(context.Background(), "15550100123"); ok {
		t.Error("a book that cannot be reached found someone")
	}
}

func TestEveryCallerHearsTheSameName(t *testing.T) {
	if got := plainGreeting("Juno", false); got != "Hello, this is Juno. How can I help?" {
		t.Errorf("a stranger hears %q", got)
	}
	if got := plainGreeting("Juno", true); got != "Hey, it's Juno. What do you need?" {
		t.Errorf("the operator hears %q", got)
	}
	if got := plainGreeting("", false); !strings.Contains(got, "KARMAX") {
		t.Errorf("with no name configured: %q", got)
	}
}

func TestTheOrchestratorIsToldWhoTheNumberIs(t *testing.T) {
	b := &voiceBrain{peer: "15550100123@s.whatsapp.net", caller: newCallerCard("", "Asha Rao", true)}
	if got := b.handoff("when is the delivery"); !strings.Contains(got, "Asha Rao, going by the number, (15550100123@s.whatsapp.net)") || !strings.Contains(got, "NOT the operator") {
		t.Errorf("handoff:\n%s", got)
	}
}

// A number is looked up in every account's book: the name the operator saved it under on their own
// account is found although the account KARMAX speaks through has never heard of it.
func TestACallerIsLookedUpInEveryAccountsBook(t *testing.T) {
	spoken := &fakeBook{contacts: map[string]bookContact{
		"15550100001": {Chosen: "ash", Chat: "15550100001@s.whatsapp.net", Notes: []string{"asked about the invoice"}},
	}, recent: []bookMessage{{Text: "from the spoken account"}}}
	own := &fakeBook{contacts: map[string]bookContact{
		"15550100001": {Saved: "Asha Rao", Chat: "99900000000001@lid", Notes: []string{"a college friend"}},
		"15550100002": {Saved: "Dev Mehta", Chat: "99900000000002@lid"},
	}, recent: []bookMessage{{Text: "from the operator's own account"}}}
	books := callerBooks{spoken, own}

	both, ok := books.Contact(context.Background(), "15550100001")
	if !ok || both.Saved != "Asha Rao" || both.Chosen != "ash" || len(both.Notes) != 2 {
		t.Fatalf("a number both books hold: %+v, found %v; want both books' names and notes", both, ok)
	}
	if both.Chat != "15550100001@s.whatsapp.net" || both.in != callerBook(spoken) {
		t.Fatalf("its conversation is %q; want the spoken account's, which comes first", both.Chat)
	}
	only, ok := books.Contact(context.Background(), "15550100002")
	if !ok || only.Saved != "Dev Mehta" || only.in != callerBook(own) {
		t.Fatalf("a number only the operator's own account holds: %+v, found %v", only, ok)
	}
	if _, ok := books.Contact(context.Background(), "15550100003"); ok {
		t.Fatal("a number no book holds was found")
	}

	card := newCallerCard("", "", false)
	card.fill("15550100002", books, nil)
	if card.Name() != "Dev Mehta" || len(card.recent) != 1 || card.recent[0].Text != "from the operator's own account" {
		t.Fatalf("card: name %q, recent %v; want the saved name and that account's messages", card.Name(), card.recent)
	}
}
