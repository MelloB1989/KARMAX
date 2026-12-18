// Package memsources reads Gmail, Google Calendar, GitHub and Google Meet
// notes as chatmemory.Sources, so the same syncer that keeps memory in step
// with Google Chat (internal/chatmemory: per-source cursors, batching, one
// Claude Code extraction per batch, add / correct / forget against what
// memory already holds, secrets refused) keeps it in step with them too.
//
// Each source is one or a few "chats" (a mailbox, a calendar, an org, the
// meetings directory) whose "messages" are the items that source produces,
// oldest first, after a cursor. A source that has nothing new costs one
// listing and no model call.
package memsources

import (
	"context"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/sources/gmail"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
)

// GmailAPI is the part of the Google client the Gmail source reads with.
type GmailAPI interface {
	SearchMail(ctx context.Context, account, query string, max int) ([]gmail.Ref, error)
	Message(ctx context.Context, account, id string) (gmail.Message, error)
	ReadMail(ctx context.Context, account, id string) (googleacct.Mail, error)
}

// DefaultGmailQuery is human mail: no promotions, social, updates or forums
// tabs, no spam, trash or Chat transcripts, and no GitHub notifications
// (github-memory reads GitHub itself).
const DefaultGmailQuery = "-in:spam -in:trash -in:chats -category:promotions -category:social " +
	"-category:updates -category:forums -from:notifications@github.com"

// DefaultAutomated are words in a sender's address that mark mail no person wrote.
var DefaultAutomated = []string{"noreply", "no-reply", "donotreply", "do-not-reply", "mailer-daemon",
	"notifications@", "notification@", "calendar-notification", "bounce"}

// Gmail reads each account's human mail.
type Gmail struct {
	API      GmailAPI
	Accounts func(ctx context.Context) []string
	// Query is the Gmail search every listing is narrowed by (DefaultGmailQuery).
	Query string
	// Automated are sender-address words that mark mail skipped (DefaultAutomated).
	Automated []string
	// MaxBody bounds one mail's text (2500 characters).
	MaxBody int
	// Page is how many ids one listing reads (100).
	Page int
	// OwnSkip are subject prefixes of the account's own mail that another
	// loop files already (DefaultOwnSkip: the meeting notes the assistant emails,
	// which meet-memory reads from the notes themselves).
	OwnSkip []string
}

// DefaultOwnSkip are the subjects of the meeting-notes emails (meetnotes.go).
var DefaultOwnSkip = []string{"Notes: ", "Fwd: Notes: "}

func (g *Gmail) query() string {
	if strings.TrimSpace(g.Query) == "" {
		return DefaultGmailQuery
	}
	return g.Query
}

// Chats is one mailbox per account, last active at its newest matching mail.
func (g *Gmail) Chats(ctx context.Context) ([]chatmemory.Chat, error) {
	var out []chatmemory.Chat
	for _, acct := range g.Accounts(ctx) {
		refs, err := g.API.SearchMail(ctx, acct, g.query(), 1)
		if err != nil {
			return nil, fmt.Errorf("gmail %s: %w", acct, err)
		}
		c := chatmemory.Chat{ID: "mailbox", Name: "mailbox " + acct, Kind: "mailbox", IsGroup: true, Account: acct}
		if len(refs) > 0 {
			m, err := g.API.Message(ctx, acct, refs[0].ID)
			if err != nil {
				return nil, fmt.Errorf("gmail %s: %w", acct, err)
			}
			c.LastMessageAt = m.At
		}
		out = append(out, c)
	}
	return out, nil
}

// Messages are the mails after the cursor, oldest first. Gmail's after: is
// to the second, so the second the cursor stands in is listed again and the
// syncer drops what it has passed.
func (g *Gmail) Messages(ctx context.Context, chat chatmemory.Chat, after chatmemory.Cursor, limit int) ([]chatmemory.Message, error) {
	page := g.Page
	if page <= 0 {
		page = 100
	}
	q := g.query()
	if !after.At.IsZero() {
		q += fmt.Sprintf(" after:%d", after.At.Unix()-1)
	}
	refs, err := g.API.SearchMail(ctx, chat.Account, q, page)
	if err != nil {
		return nil, err
	}
	// Listed newest first: read the oldest ones. More than a page since the
	// cursor (a first look at a busy mailbox) reads the newest page only.
	var out []chatmemory.Message
	for i := len(refs) - 1; i >= 0 && len(out) < limit; i-- {
		m, err := g.API.ReadMail(ctx, chat.Account, refs[i].ID)
		if err != nil {
			return nil, err
		}
		if !after.At.IsZero() && m.At.Before(after.At) {
			continue
		}
		out = append(out, g.message(chat, m))
	}
	return out, nil
}

// message renders one mail. Automated mail is kept with no text, so the
// cursor passes it without a model reading it.
func (g *Gmail) message(chat chatmemory.Chat, m googleacct.Mail) chatmemory.Message {
	from, name := address(m.From)
	msg := chatmemory.Message{ID: m.ID, Chat: chat.ID, Sender: from, SenderName: name, At: m.At,
		FromMe: strings.EqualFold(from, chat.Account)}
	if g.automated(from) || (msg.FromMe && g.ownSkip(m.Subject)) {
		return msg
	}
	maxBody := g.MaxBody
	if maxBody <= 0 {
		maxBody = 2500
	}
	body := MailText(m.Body)
	if len(body) > maxBody {
		body = body[:maxBody] + "…"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[email] Subject: %s | To: %s", oneLine(m.Subject), oneLine(m.To))
	if m.Cc != "" {
		fmt.Fprintf(&b, " | Cc: %s", oneLine(m.Cc))
	}
	if len(m.Attachments) > 0 {
		fmt.Fprintf(&b, " | Attachments: %s", strings.Join(m.Attachments, ", "))
	}
	b.WriteString(" | " + body)
	msg.Content = b.String()
	return msg
}

func (g *Gmail) ownSkip(subject string) bool {
	prefixes := g.OwnSkip
	if prefixes == nil {
		prefixes = DefaultOwnSkip
	}
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(subject, p) {
			return true
		}
	}
	return false
}

func (g *Gmail) automated(from string) bool {
	words := g.Automated
	if words == nil {
		words = DefaultAutomated
	}
	from = strings.ToLower(from)
	for _, w := range words {
		if w != "" && strings.Contains(from, strings.ToLower(w)) {
			return true
		}
	}
	return false
}

// Name: a mail carries its sender's name itself.
func (g *Gmail) Name(context.Context, string) string { return "" }

// address splits "Name <a@b>" into the address and the name.
func address(s string) (addr, name string) {
	if a, err := mail.ParseAddress(s); err == nil {
		return strings.ToLower(a.Address), a.Name
	}
	return strings.ToLower(strings.TrimSpace(s)), ""
}

var (
	quotedHeader = regexp.MustCompile(`(?m)^\s*(On .{5,200}wrote:|-----Original Message-----|From: .+\n(Sent|Date): ).*`)
	spaces       = regexp.MustCompile(`\s+`)
)

// MailText is a mail body without what it quotes: the reply above the first
// "On … wrote:" and no "> " lines, whitespace folded.
func MailText(body string) string {
	if loc := quotedHeader.FindStringIndex(body); loc != nil && loc[0] > 0 {
		body = body[:loc[0]]
	}
	var keep []string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), ">") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.TrimSpace(spaces.ReplaceAllString(strings.Join(keep, " "), " "))
}

func oneLine(s string) string { return strings.TrimSpace(spaces.ReplaceAllString(s, " ")) }

// local renders a time in loc as "2006-01-02 15:04".
func local(t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return t.In(loc).Format("2006-01-02 15:04 MST")
}
