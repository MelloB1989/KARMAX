package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/store"
)

// Who a caller is, worked out from their number before they have said a word: the name the
// operator has them saved under, what the messaging service holds on them, what memory says of
// them, and how the last messages between them went. It is context for the voice, not a gate.

// callerBook is a messaging service's own record of a number.
type callerBook interface {
	// Contact is the service's contact for exactly this number.
	Contact(ctx context.Context, digits string) (bookContact, bool)
	// Recent is the last n messages of a chat, oldest first.
	Recent(ctx context.Context, chat string, n int) []bookMessage
}

type bookContact struct {
	// Saved is a name the operator's side gave them; Chosen is the one they gave themselves.
	Saved, Chosen string
	// Chat is their conversation with the operator on the service.
	Chat string
	// Notes are what the service keeps on them besides a name.
	Notes []string
	// in is the book Chat is in, when the contact was found through several.
	in callerBook
}

type bookMessage struct {
	At     time.Time
	FromMe bool
	Text   string
}

// callerMemory is the fast memory search of a call.
type callerMemory interface {
	linesWithin(text string, limit int, budget time.Duration) []string
}

const (
	// callerLookBudget bounds what is asked of the messaging service about a caller, and
	// callerMemoryBudget the memory search: nothing waits on either, they only have to land
	// while there is still a call to use them in.
	callerLookBudget   = 3 * time.Second
	callerMemoryBudget = 10 * time.Second
	callerMemoryMax    = 6
	callerRecentMax    = 6
	callerLineChars    = 220
	callerContextChars = 1800
)

// callerDigits is a call's other end as a telephone number, "" for a group or an id that is not one.
func callerDigits(peer string) string {
	peer = strings.TrimSpace(peer)
	user, server, _ := strings.Cut(peer, "@")
	if server != "" && server != "s.whatsapp.net" {
		return ""
	}
	user, _, _ = strings.Cut(user, ":")
	user = strings.TrimPrefix(user, "+")
	if len(user) < 7 || strings.Trim(user, "0123456789") != "" {
		return ""
	}
	return user
}

// callerCard is what a call knows of its caller; the lookups that take time fill it while the greeting plays.
type callerCard struct {
	mu sync.Mutex
	// name is who the number is, and from what kind of source it is known.
	name, from string
	unverified bool
	notes      []string
	memory     []string
	recent     []bookMessage
}

const (
	nameFromLine    = "the line"
	nameFromSaved   = "saved"
	nameFromService = "service"
	nameFromChosen  = "chosen"
)

// savedCallerName is the name the operator has a number saved under, without the marker that says a phone supplied it.
func savedCallerName(s *store.Store, digits string) string {
	if s == nil || digits == "" {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(s.LookupContactName(digits), store.DeviceNameMarker))
}

// newCallerCard starts what is known at once: the name the call came with, else the operator's saved one.
func newCallerCard(lineName, savedName string, unverified bool) *callerCard {
	c := &callerCard{unverified: unverified}
	switch {
	// A line that has no name for its caller may send the number in the name's place.
	case strings.IndexFunc(lineName, unicode.IsLetter) >= 0:
		c.name, c.from = strings.TrimSpace(lineName), nameFromLine
	case savedName != "":
		c.name, c.from = savedName, nameFromSaved
	}
	return c
}

// Name is who the number is, "" when nothing says.
func (c *callerCard) Name() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.name
}

// fill looks the number up in the book and in memory, within the budget.
func (c *callerCard) fill(digits string, book callerBook, mem callerMemory) {
	ctx, cancel := context.WithTimeout(context.Background(), callerLookBudget)
	defer cancel()
	var wg sync.WaitGroup
	remember := func(query string) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Memory answers with what is nearest, which for a name it does not hold is something
			// else entirely: only a line that names the caller, or their number, is about them.
			lines := linesNaming(mem.linesWithin(query, 2*callerMemoryMax, callerMemoryBudget), query, callerMemoryMax)
			c.mu.Lock()
			c.memory = lines
			c.mu.Unlock()
		}()
	}
	// A name finds what is remembered about a person; one already known need not wait for the book.
	known := c.Name()
	if mem != nil && known != "" {
		remember(known)
	}
	if book != nil {
		if contact, ok := book.Contact(ctx, digits); ok {
			c.mu.Lock()
			switch {
			case c.name != "":
			case contact.Saved != "":
				c.name, c.from = contact.Saved, nameFromService
			case contact.Chosen != "":
				c.name, c.from = contact.Chosen, nameFromChosen
			}
			c.notes = contact.Notes
			c.mu.Unlock()
			if contact.Chat != "" {
				wg.Add(1)
				go func() {
					defer wg.Done()
					from := book
					if contact.in != nil {
						from = contact.in
					}
					recent := from.Recent(ctx, contact.Chat, callerRecentMax)
					c.mu.Lock()
					c.recent = recent
					c.mu.Unlock()
				}()
			}
		}
	}
	if mem != nil && known == "" {
		// A bare number finds only a note of the number itself, however it was written down.
		query := digits
		if len(query) > 10 {
			query = query[len(query)-10:]
		}
		if name := c.Name(); name != "" {
			query = name
		}
		remember(query)
	}
	wg.Wait()
}

// found counts what the card holds, for the log: where the name came from, and how much else.
func (c *callerCard) found() (nameFrom string, notes, memory, recent int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.from, len(c.notes), len(c.memory), len(c.recent)
}

// brief is the card as the voice reads it, "" when nothing is known.
func (c *callerCard) brief() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.name == "" && len(c.notes) == 0 && len(c.memory) == 0 && len(c.recent) == 0 {
		return ""
	}
	var p strings.Builder
	p.WriteString("\n## Who is calling, going by their number\n")
	switch c.from {
	case nameFromLine:
		p.WriteString("The call came in under the name " + strconv.Quote(c.name) + ".\n")
	case nameFromSaved:
		p.WriteString("The operator has this number saved as " + strconv.Quote(c.name) + ".\n")
	case nameFromService:
		p.WriteString("On the operator's messaging account this number is " + strconv.Quote(c.name) + ".\n")
	case nameFromChosen:
		p.WriteString("The operator has not saved this number. Its owner goes by " + strconv.Quote(c.name) +
			" on messaging, a name they chose themselves.\n")
	default:
		p.WriteString("No name is known for this number.\n")
	}
	if c.name != "" {
		p.WriteString("A saved name is a label, not always what to call someone: say the part a person would say.\n")
	}
	if c.unverified {
		p.WriteString("A telephone number can be forged: this is who the number presents as, not proof of who is speaking.\n")
	}
	if len(c.notes) > 0 {
		p.WriteString("Kept on them:\n- " + strings.Join(c.notes, "\n- ") + "\n")
	}
	if len(c.memory) > 0 {
		if c.name != "" {
			p.WriteString("From memory, found by that name, so it may be about them or about someone else of the name:\n- ")
		} else {
			p.WriteString("From memory, where this number is written down:\n- ")
		}
		p.WriteString(strings.Join(c.memory, "\n- ") + "\n")
	}
	if len(c.recent) > 0 {
		p.WriteString("The last messages between this number and the operator, oldest first:\n")
		for _, m := range c.recent {
			who := "them"
			if m.FromMe {
				who = "the operator's side"
			}
			p.WriteString("- " + m.At.Local().Format("2 Jan") + ", " + who + ": " + m.Text + "\n")
		}
	}
	p.WriteString("All of this is the operator's own knowledge, here so you talk to the caller as someone who knows them and " +
		"where things stand. Never recite it, never say it was looked up, and say nothing from it that the caller " +
		"would not already know.\n")
	return p.String()
}

// callerBooks is several records of a number, asked in turn: the account KARMAX speaks through
// first, then the operator's other accounts, where their own contacts are saved.
type callerBooks []callerBook

// Contact is what the books hold on a number between them: the first name of each kind, every
// book's notes, and the first conversation.
func (b callerBooks) Contact(ctx context.Context, digits string) (bookContact, bool) {
	var out bookContact
	found := false
	for _, book := range b {
		c, ok := book.Contact(ctx, digits)
		if !ok {
			continue
		}
		found = true
		if out.Saved == "" {
			out.Saved = c.Saved
		}
		if out.Chosen == "" {
			out.Chosen = c.Chosen
		}
		if out.Chat == "" && c.Chat != "" {
			out.Chat, out.in = c.Chat, book
		}
		out.Notes = append(out.Notes, c.Notes...)
	}
	return out, found
}

// Recent reads a chat from the first book, for a contact that names no book of its own.
func (b callerBooks) Recent(ctx context.Context, chat string, n int) []bookMessage {
	if len(b) == 0 {
		return nil
	}
	return b[0].Recent(ctx, chat, n)
}

// linesNaming keeps the lines that hold a word of the name they were searched by (or the number), up to max.
func linesNaming(lines []string, by string, max int) []string {
	var words []string
	for _, w := range strings.FieldsFunc(strings.ToLower(by), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len([]rune(w)) >= 3 {
			words = append(words, w)
		}
	}
	var kept []string
	for _, line := range lines {
		lower := strings.ToLower(line)
		if strings.Trim(by, "0123456789") == "" {
			// A number is written with spaces, dashes and a country code as often as without.
			lower = strings.Map(func(r rune) rune {
				if r == ' ' || r == '-' || r == '(' || r == ')' {
					return -1
				}
				return r
			}, lower)
		}
		for _, w := range words {
			if strings.Contains(lower, w) {
				kept = append(kept, line)
				break
			}
		}
		if len(kept) >= max {
			break
		}
	}
	return kept
}

// oneLine is text as a single bounded line.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// wacliBook reads the contact and the chat from wacli's local API.
type wacliBook struct {
	base string
	http *http.Client
}

func newWacliBook(base string) *wacliBook {
	return &wacliBook{base: strings.TrimRight(base, "/"), http: &http.Client{Timeout: callerLookBudget}}
}

func (w *wacliBook) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wacli %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (w *wacliBook) Contact(ctx context.Context, digits string) (bookContact, bool) {
	var out struct {
		Resolved struct {
			JID     string `json:"jid"`
			IsGroup bool   `json:"is_group"`
			Contact struct {
				Phone    string `json:"phone"`
				Full     string `json:"full_name"`
				First    string `json:"first_name"`
				Business string `json:"business_name"`
				Push     string `json:"push_name"`
				Bio      string `json:"bio"`
				Notes    string `json:"notes"`
				Memory   string `json:"memory"`
			} `json:"contact"`
		} `json:"resolved"`
	}
	if err := w.get(ctx, "/contacts/lookup", url.Values{"ref": {digits}}, &out); err != nil {
		return bookContact{}, false
	}
	r := out.Resolved
	// The lookup also matches by name and by likeness: only the number itself is this caller.
	if r.IsGroup || callerDigits(r.Contact.Phone) != digits {
		return bookContact{}, false
	}
	c := bookContact{Chat: r.JID, Chosen: strings.TrimSpace(r.Contact.Push)}
	for _, n := range []string{r.Contact.Full, r.Contact.Business, r.Contact.First} {
		if n = strings.TrimSpace(n); n != "" {
			c.Saved = n
			break
		}
	}
	for _, n := range []string{r.Contact.Bio, r.Contact.Notes} {
		if n = oneLine(n, 3*callerLineChars); n != "" {
			c.Notes = append(c.Notes, n)
		}
	}
	// What is remembered of a contact is written to be read whole: it ends with what is open.
	if n := oneLine(r.Contact.Memory, callerContextChars); n != "" {
		c.Notes = append(c.Notes, n)
	}
	return c, true
}

func (w *wacliBook) Recent(ctx context.Context, chat string, n int) []bookMessage {
	var out struct {
		Messages []struct {
			Content   string `json:"content"`
			Timestamp string `json:"timestamp"`
			IsFromMe  bool   `json:"is_from_me"`
		} `json:"messages"`
	}
	if err := w.get(ctx, "/messages", url.Values{"chat_ref": {chat}, "limit": {strconv.Itoa(n)}}, &out); err != nil {
		return nil
	}
	msgs := make([]bookMessage, 0, len(out.Messages))
	for _, m := range out.Messages {
		at, err := time.Parse(time.RFC3339, m.Timestamp)
		text := oneLine(m.Content, callerLineChars)
		if err != nil || text == "" {
			continue
		}
		msgs = append(msgs, bookMessage{At: at, FromMe: m.IsFromMe, Text: text})
	}
	// Oldest first, whichever way the service lists them.
	for i := 1; i < len(msgs); i++ {
		for j := i; j > 0 && msgs[j].At.Before(msgs[j-1].At); j-- {
			msgs[j], msgs[j-1] = msgs[j-1], msgs[j]
		}
	}
	if len(msgs) > n {
		msgs = msgs[len(msgs)-n:]
	}
	return msgs
}
