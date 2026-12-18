package memsources

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
)

// CalendarAPI lists one account's primary calendar.
type CalendarAPI interface {
	Events(ctx context.Context, account string, q gcal.Query) (gcal.Page, error)
}

// Calendar reads each account's calendar: events created, changed or
// cancelled since the cursor, in a window around now. One listing per account
// per tick, whatever changed.
type Calendar struct {
	API      CalendarAPI
	Accounts func(ctx context.Context) []string
	// Back and Ahead bound the window listed (2 days back, 45 days ahead).
	Back, Ahead time.Duration
	Location    *time.Location
	Now         func() time.Time

	mu     sync.Mutex
	listed map[string][]gcal.Event
}

func (c *Calendar) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Calendar) list(ctx context.Context, account string) ([]gcal.Event, error) {
	back, ahead := c.Back, c.Ahead
	if back <= 0 {
		back = 48 * time.Hour
	}
	if ahead <= 0 {
		ahead = 45 * 24 * time.Hour
	}
	now := c.now()
	page, err := c.API.Events(ctx, account, gcal.Query{From: now.Add(-back), To: now.Add(ahead)})
	if err != nil {
		return nil, err
	}
	var out []gcal.Event
	for _, e := range page.Events {
		switch e.Type {
		case "focusTime", "workingLocation", "birthday":
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Updated.Equal(out[j].Updated) {
			return out[i].Updated.Before(out[j].Updated)
		}
		return msgID(out[i]) < msgID(out[j])
	})
	return out, nil
}

// Chats is one calendar per account, last active at its latest change.
func (c *Calendar) Chats(ctx context.Context) ([]chatmemory.Chat, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listed = map[string][]gcal.Event{}
	var out []chatmemory.Chat
	for _, acct := range c.Accounts(ctx) {
		evs, err := c.list(ctx, acct)
		if err != nil {
			return nil, fmt.Errorf("calendar %s: %w", acct, err)
		}
		c.listed[acct] = evs
		ch := chatmemory.Chat{ID: "calendar", Name: "calendar " + acct, Kind: "calendar", IsGroup: true, Account: acct}
		if n := len(evs); n > 0 {
			ch.LastMessageAt = evs[n-1].Updated
		}
		out = append(out, ch)
	}
	return out, nil
}

// Messages are the events changed after the cursor, oldest change first,
// from the listing Chats took.
func (c *Calendar) Messages(ctx context.Context, chat chatmemory.Chat, after chatmemory.Cursor, limit int) ([]chatmemory.Message, error) {
	c.mu.Lock()
	evs, ok := c.listed[chat.Account]
	c.mu.Unlock()
	if !ok {
		var err error
		if evs, err = c.list(ctx, chat.Account); err != nil {
			return nil, err
		}
	}
	var out []chatmemory.Message
	for _, e := range evs {
		m := chatmemory.Message{ID: msgID(e), Chat: chat.ID, At: e.Updated, Sender: e.Organizer,
			FromMe: e.OrganizerSelf, Content: c.describe(e)}
		if after.Passed(m) {
			continue
		}
		out = append(out, m)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func msgID(e gcal.Event) string { return e.ID + "@" + e.Updated.UTC().Format(time.RFC3339) }

// describe is one event as the model reads it.
func (c *Calendar) describe(e gcal.Event) string {
	var b strings.Builder
	status := "event"
	switch {
	case e.Status == "cancelled":
		status = "CANCELLED event"
	case !e.Created.IsZero() && e.Updated.Sub(e.Created) < time.Minute:
		status = "new event"
	default:
		status = "changed event"
	}
	when := local(e.Start, c.Location)
	if e.AllDay {
		when = e.Start.Format("2006-01-02") + " (all day)"
	} else if !e.End.IsZero() {
		when += " to " + e.End.In(loc(c.Location)).Format("15:04")
	}
	fmt.Fprintf(&b, "[calendar] %s %q on %s", status, oneLine(e.Summary), when)
	if e.Organizer != "" {
		fmt.Fprintf(&b, "; organiser %s", e.Organizer)
	}
	if len(e.Attendees) > 0 {
		var who []string
		for _, a := range e.Attendees {
			n := a.Email
			if a.Name != "" {
				n = a.Name + " <" + a.Email + ">"
			}
			if a.Response != "" {
				n += " (" + a.Response + ")"
			}
			who = append(who, n)
		}
		fmt.Fprintf(&b, "; guests: %s", strings.Join(who, ", "))
	}
	if e.Meet != "" {
		fmt.Fprintf(&b, "; Meet %s", e.Meet)
	}
	if e.Type == "outOfOffice" {
		b.WriteString("; out of office")
	}
	if d := oneLine(e.Description); d != "" {
		if len(d) > 400 {
			d = d[:400] + "…"
		}
		b.WriteString("; description: " + d)
	}
	return b.String()
}

// Name: an event names its organiser by address.
func (c *Calendar) Name(context.Context, string) string { return "" }

func loc(l *time.Location) *time.Location {
	if l == nil {
		return time.Local
	}
	return l
}
