package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/sources/gcal"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/voice"
	"go.uber.org/zap"
)

// After a meeting: the notes, and one email with them to everyone in it.
//
// The orchestrator (Claude Code) writes the notes from the transcript: a summary, decisions and
// action items with owners. It keeps them in memory and starts the assistant's own action items.
// It sends no email. The runtime then sends ONE email from the assistant's account to the meeting's
// participants: the organiser and the calendar guests, only those in meet.domain. Anyone outside
// it is left off and logged. The email carries the notes and the whole cleaned transcript. The
// audio recording stays on this machine and is never attached.

// meetingMeta is what the meet server wrote about a meeting (meta.json).
type meetingMeta struct {
	Organizer string   `json:"organizer"`
	Attendees []string `json:"attendees"`
	Title     string   `json:"title"`
	Code      string   `json:"code"`
	Event     string   `json:"event"`
	CreatedAt string   `json:"created_at"`
}

// notesDeps are what writing and sending the notes needs, so tests can stand in for them.
type notesDeps struct {
	// ask runs a request through the orchestrator and returns its reply.
	ask func(ctx context.Context, req string) (string, error)
	// send emails as account; nil when no Google account can send.
	send func(ctx context.Context, account string, o googleacct.Outgoing) error
	// account is the assistant's own address in the domain.
	account string
	// guests finds the meeting's organiser and guests on the calendar when the server had none.
	guests func(ctx context.Context, code string, around time.Time) (organizer string, attendees []string)
	loc    *time.Location
}

// meetingSummary has the orchestrator write a meeting's notes once it is over, saves them beside
// the transcript, and emails them with the transcript to the meeting's people in the domain.
func (rt *KarmaxRuntime) meetingSummary(a *agent.Agent, info *meetingInfo, call voice.Call) {
	domain := meetDomain(rt.cfg)
	d := notesDeps{
		ask: func(ctx context.Context, req string) (string, error) {
			out, _, err := a.ChatDetailed(ctx, req, nil)
			return out, err
		},
		loc: time.Local,
	}
	if info.who.name == "" {
		info.who = meetIdentity(rt.cfg)
	}
	if rt.google != nil && rt.google.client != nil {
		c := rt.google.client
		if rt.google.loc != nil {
			d.loc = rt.google.loc
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, e := range c.Host().Accounts(ctx).Emails() {
			if domain != "" && strings.HasSuffix(strings.ToLower(e), "@"+domain) {
				d.account = e
				break
			}
		}
		cancel()
		if rt.cfg != nil && strings.TrimSpace(rt.cfg.Meet.Account) != "" {
			d.account = strings.TrimSpace(rt.cfg.Meet.Account)
		}
		d.send = func(ctx context.Context, account string, o googleacct.Outgoing) error {
			_, err := c.SendMail(ctx, account, o)
			return err
		}
		d.guests = func(ctx context.Context, code string, around time.Time) (string, []string) {
			page, err := c.Events(ctx, d.account, gcal.Query{From: around.Add(-2 * time.Hour), To: around.Add(2 * time.Hour)})
			if err != nil {
				return "", nil
			}
			for _, ev := range page.Events {
				if code != "" && strings.Contains(ev.Meet, code) {
					var guests []string
					for _, g := range ev.Attendees {
						guests = append(guests, g.Email)
					}
					return ev.Organizer, guests
				}
			}
			return "", nil
		}
	}
	rt.meetingNotes(info, call, domain, d)
}

// meetingNotes is meetingSummary with what it needs passed in.
func (rt *KarmaxRuntime) meetingNotes(info *meetingInfo, call voice.Call, domain string, d notesDeps) {
	raw, err := os.ReadFile(filepath.Join(info.dir, "transcript.md"))
	if err != nil {
		rt.log.Info("meet: no transcript to summarise", zap.String("call_id", info.callID), zap.Error(err))
		return
	}
	if humanLines(string(raw)) < 2 {
		rt.log.Info("meet: too little was said to summarise", zap.String("call_id", info.callID))
		return
	}
	// One set of notes and one email per meeting, however many conversations it had (a daemon
	// restart mid-meeting reconnects it as a new one).
	marker := filepath.Join(info.dir, "notes-sent.json")
	if _, err := os.Stat(marker); err == nil {
		rt.log.Info("meet: notes already sent for this meeting", zap.String("call_id", info.callID))
		return
	}
	if d.loc == nil {
		d.loc = time.Local
	}
	// Begun: if the daemon dies before the email goes out, the sweep finishes
	// it after the restart (meetrecover.go).
	_ = os.WriteFile(filepath.Join(info.dir, notesStartedFile),
		[]byte(fmt.Sprintf("{\"at\":%q}\n", time.Now().UTC().Format(time.RFC3339))), 0o600)
	var meta meetingMeta
	if b, err := os.ReadFile(filepath.Join(info.dir, "meta.json")); err == nil {
		_ = json.Unmarshal(b, &meta)
	}
	started, _ := time.Parse(time.RFC3339Nano, meta.CreatedAt)
	if started.IsZero() {
		started = time.Now()
	}
	if strings.TrimSpace(meta.Organizer) == "" && len(meta.Attendees) == 0 && d.guests != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		meta.Organizer, meta.Attendees = d.guests(ctx, meta.Code, started)
		cancel()
	}
	transcript := cleanTranscript(info.dir, d.loc)
	if transcript == "" {
		transcript = string(raw)
	}
	to, outside := meetingRecipients(meta.Organizer, meta.Attendees, domain, d.account)
	if len(outside) > 0 {
		rt.log.Info("meet: not emailing the notes to participants outside the domain",
			zap.String("call_id", info.callID), zap.String("domain", domain), zap.Strings("outside", outside))
	}
	title := firstNonEmpty(meta.Title, info.title, "Meeting")
	req := meetingSummaryRequest(info, call, title, transcript)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	notes, err := d.ask(ctx, req)
	if err != nil {
		rt.log.Warn("meet: the meeting notes could not be written", zap.String("call_id", info.callID), zap.Error(err))
		return
	}
	notes = strings.TrimSpace(notes)
	if err := os.WriteFile(filepath.Join(info.dir, "summary.md"), []byte(notes+"\n"), 0o600); err != nil {
		rt.log.Warn("meet: could not save the meeting notes", zap.Error(err))
	}
	rt.log.Info("meet: meeting notes written", zap.String("call_id", info.callID), zap.String("dir", info.dir))
	if meetMemoryOn {
		go func() { _, _ = rt.RunLoopByName("meet-memory") }() // file them now, not at the next tick
	}
	if d.send == nil || d.account == "" {
		rt.log.Warn("meet: no Google account to email the notes from", zap.String("call_id", info.callID))
		return
	}
	if len(to) == 0 {
		rt.log.Info("meet: nobody to email the notes to (set meet.domain or org.domain)", zap.String("call_id", info.callID))
		return
	}
	subject := "Notes: " + title + " (" + started.In(d.loc).Format("2 Jan 2006") + ")"
	body := notesEmail(info.who, title, started.In(d.loc), notes, transcript, outside)
	sctx, scancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer scancel()
	if err := d.send(sctx, d.account, googleacct.Outgoing{To: to, Subject: subject, Body: body}); err != nil {
		rt.log.Warn("meet: could not email the meeting notes", zap.String("call_id", info.callID), zap.Error(err))
		return
	}
	sent, _ := json.Marshal(map[string]any{"to": to, "left_off_outside_domain": outside, "subject": subject,
		"at": time.Now().UTC().Format(time.RFC3339)})
	_ = os.WriteFile(marker, sent, 0o600)
	rt.log.Info("meet: meeting notes emailed", zap.String("call_id", info.callID), zap.Strings("to", to))
}

// meetingRecipients are the organiser and guests in the domain, without rooms, duplicates or the
// assistant itself; the assistant only when nobody else is (a meeting of its own). outside are
// the people left off because they are not in the domain.
func meetingRecipients(organizer string, attendees []string, domain, self string) (to, outside []string) {
	domain = "@" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(domain)), "@")
	self = strings.ToLower(strings.TrimSpace(self))
	seen := map[string]bool{}
	for _, a := range append([]string{organizer}, attendees...) {
		e := strings.ToLower(strings.TrimSpace(a))
		if e == "" || seen[e] || strings.HasSuffix(e, "resource.calendar.google.com") || !strings.Contains(e, "@") {
			continue
		}
		seen[e] = true
		switch {
		case e == self:
		case strings.HasSuffix(e, domain):
			to = append(to, e)
		default:
			outside = append(outside, e)
		}
	}
	sort.Strings(to)
	sort.Strings(outside)
	if len(to) == 0 && self != "" && strings.HasSuffix(self, domain) {
		to = []string{self}
	}
	return to, outside
}

// cleanTranscript is the transcript as people read it: one line per turn, a speaker's
// consecutive lines joined, local times.
func cleanTranscript(dir string, loc *time.Location) string {
	f, err := os.Open(filepath.Join(dir, "transcript.jsonl"))
	if err != nil {
		return ""
	}
	defer f.Close()
	type line struct {
		at      time.Time
		speaker string
		text    string
	}
	var out []line
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var e struct {
			TS      string `json:"ts"`
			Speaker string `json:"speaker"`
			Text    string `json:"text"`
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		text := strings.Join(strings.Fields(e.Text), " ")
		if text == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, e.TS)
		if n := len(out); n > 0 && out[n-1].speaker == e.Speaker && at.Sub(out[n-1].at) < 2*time.Minute {
			out[n-1].text += " " + text
			continue
		}
		out = append(out, line{at, e.Speaker, text})
	}
	var b strings.Builder
	for _, l := range out {
		fmt.Fprintf(&b, "[%s] %s: %s\n", l.at.In(loc).Format("15:04:05"), l.speaker, l.text)
	}
	return b.String()
}

// notesEmail is the one email the meeting's people get.
func notesEmail(who meetWho, title string, started time.Time, notes, transcript string, outside []string) string {
	if who.name == "" {
		who.name = defaultAssistantName
	}
	var b strings.Builder
	b.WriteString("Hi all,\n\nHere are my notes from \"" + title + "\" (" + started.Format("Monday 2 January 2006, 3:04 PM MST") +
		"), followed by the full transcript.\n\n")
	b.WriteString(notes)
	b.WriteString("\n\n---\nFull transcript (transcribed live, so names and words can be misheard; \"" + who.name + " (AI)\" lines are mine):\n\n")
	b.WriteString(transcript)
	b.WriteString("\n---\nI recorded the meeting's audio for these notes. The recording stays on my machine and is not attached or shared.")
	if len(outside) > 0 {
		b.WriteString(" Participants outside the organisation were not sent this email.")
	}
	b.WriteString("\n\n" + who.name + " (AI)")
	if who.org != "" {
		b.WriteString(", " + who.org)
	}
	b.WriteString("\n")
	return b.String()
}

// meetingSummaryRequest asks the orchestrator for the notes, and for nothing to be emailed.
func meetingSummaryRequest(info *meetingInfo, call voice.Call, title, transcript string) string {
	if title == "" {
		title = info.title
	}
	if title == "" {
		title = "an untitled meeting"
	}
	const maxTranscript = 60000
	if len(transcript) > maxTranscript {
		transcript = "[earlier part cut; the whole transcript is at " + filepath.Join(info.dir, "transcript.md") + "]\n" +
			transcript[len(transcript)-maxTranscript:]
	}
	name := firstNonEmpty(info.who.name, defaultAssistantName)
	var p strings.Builder
	p.WriteString("You (" + name + ") just left the Google Meet meeting \"" + title + "\". Below is its transcript, transcribed live: " +
		"speaker names are Meet's display names, words can be misheard (your own name too), " +
		"and \"" + name + " (AI)\" lines are what you said.\n\n")
	if call.Brief != "" {
		p.WriteString("About the meeting: " + call.Brief + "\n\n")
	}
	p.WriteString("Do this now:\n" +
		"1. Write the meeting notes in markdown with three sections: \"Summary\" (at most six short bullets), \"Decisions\", and " +
		"\"Action items\" as \"- Owner: what, by when\" (owner unknown is fine; \"None\" when a section is empty). Only what was said; nothing invented.\n" +
		saveStep() +
		"3. Do NOT email or message anyone about the notes: they are emailed with the transcript to the meeting's participants in the organisation automatically.\n" +
		"4. Action items assigned to you (" + name + "): start them, or hand them to Claude Code, as you would any request from a colleague.\n\n" +
		"Reply with the notes in markdown and nothing else.\n\n--- transcript ---\n" + transcript)
	return p.String()
}

// saveStep is step 2 of the meeting-notes turn: the meet-memory loop files
// the notes when it runs (memoryloops.go), so the turn need not.
func saveStep() string {
	if meetMemoryOn {
		return "2. Do not save the notes to memory yourself: the meet-memory loop files them in the meeting's memory file as soon as you reply.\n"
	}
	return "2. Save the notes to memory with memory.ingest, as one entry that names the meeting and its date.\n"
}
