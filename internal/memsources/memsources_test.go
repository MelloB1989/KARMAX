package memsources

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/internal/sources/gmail"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

type fakeMail struct {
	mails   []googleacct.Mail // newest first, as Gmail lists
	queries []string
	reads   int
}

func (f *fakeMail) SearchMail(_ context.Context, _, q string, max int) ([]gmail.Ref, error) {
	f.queries = append(f.queries, q)
	var out []gmail.Ref
	for _, m := range f.mails {
		if len(out) == max {
			break
		}
		out = append(out, gmail.Ref{ID: m.ID})
	}
	return out, nil
}

func (f *fakeMail) Message(_ context.Context, _, id string) (gmail.Message, error) {
	for _, m := range f.mails {
		if m.ID == id {
			return gmail.Message{ID: id, At: m.At}, nil
		}
	}
	return gmail.Message{}, gmail.ErrGone
}

func (f *fakeMail) ReadMail(_ context.Context, _, id string) (googleacct.Mail, error) {
	f.reads++
	for _, m := range f.mails {
		if m.ID == id {
			return m, nil
		}
	}
	return googleacct.Mail{}, gmail.ErrGone
}

func TestGmailReadsHumanMailOldestFirstAndPassesAutomatedMailUnread(t *testing.T) {
	f := &fakeMail{mails: []googleacct.Mail{
		{ID: "c", From: "GitHub <noreply@github.com>", Subject: "ci", Body: "failed", At: t0.Add(2 * time.Hour)},
		{ID: "b", From: "Omar Haddad <omar@example.com>", To: "ada@example.com", Subject: "Pods",
			Body: "Here is the pod list.\n\nOn Sat, 13 Dec 2026 Ada wrote:\n> old text", At: t0.Add(time.Hour)},
	}}
	g := &Gmail{API: f, Accounts: func(context.Context) []string { return []string{"ada@example.com"} }}
	chats, err := g.Chats(context.Background())
	if err != nil || len(chats) != 1 || !chats[0].LastMessageAt.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("chats = %+v, %v", chats, err)
	}
	ms, err := g.Messages(context.Background(), chats[0], chatmemory.Cursor{At: t0}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[0].ID != "b" || ms[1].ID != "c" {
		t.Fatalf("messages = %+v", ms)
	}
	if !strings.Contains(ms[0].Content, "Subject: Pods") || strings.Contains(ms[0].Content, "old text") ||
		ms[0].SenderName != "Omar Haddad" {
		t.Errorf("mail rendered as %+v", ms[0])
	}
	if ms[1].Content != "" {
		t.Errorf("automated mail should carry no text, got %q", ms[1].Content)
	}
	last := f.queries[len(f.queries)-1]
	if !strings.Contains(last, "-category:promotions") || !strings.Contains(last, "after:") {
		t.Errorf("query %q", last)
	}
}

type fakeCal struct{ evs []gcal.Event }

func (f fakeCal) Events(context.Context, string, gcal.Query) (gcal.Page, error) {
	return gcal.Page{Events: f.evs, Complete: true}, nil
}

func TestCalendarTellsChangesAfterTheCursorOnly(t *testing.T) {
	c := &Calendar{API: fakeCal{evs: []gcal.Event{
		{ID: "old", Summary: "Standup", Created: t0.Add(-48 * time.Hour), Updated: t0.Add(-48 * time.Hour), Start: t0},
		{ID: "new", Summary: "Pod review", Organizer: "omar@example.com", Created: t0.Add(time.Hour), Updated: t0.Add(time.Hour),
			Start: t0.Add(24 * time.Hour), End: t0.Add(25 * time.Hour), Attendees: []gcal.Attendee{{Email: "ada@example.com", Response: "accepted"}}},
		{ID: "focus", Type: "focusTime", Updated: t0.Add(2 * time.Hour)},
	}}, Accounts: func(context.Context) []string { return []string{"ada@example.com"} }, Now: func() time.Time { return t0 }}
	chats, err := c.Chats(context.Background())
	if err != nil || !chats[0].LastMessageAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("chats %+v %v", chats, err)
	}
	ms, _ := c.Messages(context.Background(), chats[0], chatmemory.Cursor{At: t0}, 10)
	if len(ms) != 1 || !strings.Contains(ms[0].Content, `new event "Pod review"`) || !strings.Contains(ms[0].Content, "ada@example.com (accepted)") {
		t.Fatalf("messages %+v", ms)
	}
}

func TestGitHubWalksEmptyWindowsAndRendersWhoDidWhat(t *testing.T) {
	now := t0.Add(48 * time.Hour)
	var spans []string
	g := &GitHub{Orgs: []string{"example-org"}, Now: func() time.Time { return now },
		GH: func(_ context.Context, args ...string) ([]byte, error) {
			for _, a := range args {
				if strings.HasPrefix(a, "merged=") {
					spans = append(spans, a[strings.LastIndex(a, ":")-16:])
				}
			}
			var r ghResult
			// Only the second window holds a merge.
			if len(spans) == 2 {
				var p = struct {
					URL        string    `json:"url"`
					Number     int       `json:"number"`
					Title      string    `json:"title"`
					Body       string    `json:"body"`
					Author     login     `json:"author"`
					MergedAt   time.Time `json:"mergedAt"`
					MergedBy   login     `json:"mergedBy"`
					Repository struct {
						Name string `json:"nameWithOwner"`
					} `json:"repository"`
					Reviews struct {
						Nodes []struct {
							Author login  `json:"author"`
							State  string `json:"state"`
						} `json:"nodes"`
					} `json:"reviews"`
				}{URL: "https://github.com/example-org/atlas/pull/1", Number: 1, Title: "Fix CI", Author: login{"sai"},
					MergedAt: t0.Add(18 * time.Hour), MergedBy: login{"omar"}}
				p.Repository.Name = "example-org/atlas"
				p.Reviews.Nodes = append(p.Reviews.Nodes, struct {
					Author login  `json:"author"`
					State  string `json:"state"`
				}{login{"priya"}, "APPROVED"})
				r.Data.Merged.Nodes = append(r.Data.Merged.Nodes, p)
				r.Data.Merged.IssueCount = 1
			}
			return json.Marshal(r)
		}}
	chats, _ := g.Chats(context.Background())
	ms, err := g.Messages(context.Background(), chats[0], chatmemory.Cursor{At: t0}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(spans) != 2 {
		t.Errorf("windows queried: %v", spans)
	}
	if len(ms) != 1 || !strings.Contains(ms[0].Content, `[PR merged] example-org/atlas#1 "Fix CI" by sai, merged by omar; reviews: priya approved`) {
		t.Fatalf("messages %+v", ms)
	}
}

func TestMeetReadsNotesWrittenAfterTheCursor(t *testing.T) {
	dir := t.TempDir()
	write := func(id, title, notes string, at time.Time) {
		d := filepath.Join(dir, id)
		_ = os.MkdirAll(d, 0o700)
		b, _ := json.Marshal(map[string]any{"title": title, "organizer": "ada@example.com", "created_at": at.Format(time.RFC3339)})
		_ = os.WriteFile(filepath.Join(d, "meta.json"), b, 0o600)
		_ = os.WriteFile(filepath.Join(d, "summary.md"), []byte(notes), 0o600)
		_ = os.Chtimes(filepath.Join(d, "summary.md"), at, at)
	}
	write("2026-12-13_1230_a", "Omar <> Lena", "## Summary\n- workspace topic", t0)
	write("2026-12-13_1500_b", "Pod review", "## Decisions\n- one team per pod", t0.Add(3*time.Hour))
	if err := os.MkdirAll(filepath.Join(dir, "no-notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	m := &Meet{Dir: dir, Location: time.UTC}
	chats, _ := m.Chats(context.Background())
	if !chats[0].LastMessageAt.Equal(t0.Add(3 * time.Hour)) {
		t.Fatalf("last %v", chats[0].LastMessageAt)
	}
	ms, _ := m.Messages(context.Background(), chats[0], chatmemory.Cursor{At: t0.Add(time.Hour)}, 10)
	if len(ms) != 1 || !strings.Contains(ms[0].Content, `[meeting] "Pod review"`) || !strings.Contains(ms[0].Content, "one team per pod") {
		t.Fatalf("messages %+v", ms)
	}
}

func TestMailTextDropsQuotes(t *testing.T) {
	got := MailText("Thanks, approved.\n\nOn Fri, 12 Dec 2026 at 10:00, Ada AI <ada@example.com> wrote:\n> please approve")
	if got != "Thanks, approved." {
		t.Errorf("MailText = %q", got)
	}
}

func TestGmailLeavesIraOwnMeetingNotesToMeetMemory(t *testing.T) {
	g := &Gmail{}
	c := chatmemory.Chat{ID: "mailbox", Account: "ada@example.com"}
	notes := g.message(c, googleacct.Mail{ID: "n", From: "Ada AI <ada@example.com>", Subject: "Notes: Omar <> Lena", Body: "x", At: t0})
	reply := g.message(c, googleacct.Mail{ID: "r", From: "Ada AI <ada@example.com>", Subject: "Re: pods", Body: "I will send the list", At: t0})
	other := g.message(c, googleacct.Mail{ID: "o", From: "Omar <omar@example.com>", Subject: "Notes: from me", Body: "y", At: t0})
	if notes.Content != "" || reply.Content == "" || other.Content == "" {
		t.Errorf("notes %q, reply %q, other %q", notes.Content, reply.Content, other.Content)
	}
}
