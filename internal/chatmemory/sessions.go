package chatmemory

import (
	"cmp"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/sessionconsult"
)

// SessionSource is the operator's Claude Code sessions as a Source: each
// session a chat, each turn of prose a message. Only a session that ended,
// or sat idle long enough, is listed: one still at work is read once it
// pauses. KARMAX's own sessions (the Exclude directories) and programmatic
// ones are never listed.
//
// A chat's ID is the session a transcript began as: a resumed session's file
// carries the earlier session's turns under that session's id, so its cursor
// continues where the earlier one stopped.
type SessionSource struct {
	Config sessionconsult.Config
	// Idle is how long a live session must sit idle before it is read (15m).
	Idle time.Duration
	// Files, when set, are the transcripts read instead of the listed
	// sessions, paused or not: a dry run over a directory.
	Files []string

	live map[string]bool // chat ID → the session is still open
	// read is the transcripts of a chat by path, from the last Chats: several
	// when a session was resumed, or went on in another directory.
	read map[string]map[string]*reading
	// at is every listed transcript as far as it was read, by path, so that
	// one nobody wrote to costs a stat.
	at map[string]*reading
	// kept is how far one was done with before a restart. Nil: nothing is.
	kept func(path string) (place, bool)
	// heard says of a turn that it was read, here or in another transcript.
	// Nil: nothing is known.
	heard func(Turn) bool
	// passed says of a turn that it is read already, or too old to be. Nil:
	// the cursor says it.
	passed func(t Turn, after Cursor) bool
}

// clockSlack is how far ahead of this clock a turn may be. One further ahead
// was written by a clock that is wrong, and counts as now.
const clockSlack = 5 * time.Minute

func (s *SessionSource) now() time.Time {
	if s.Config.Now != nil {
		return s.Config.Now()
	}
	return time.Now()
}

func (s *SessionSource) passes(after Cursor) func(Turn) bool {
	return func(t Turn) bool {
		if s.passed != nil {
			return s.passed(t, after)
		}
		return after.Passed(Message{ID: t.ID, At: t.At})
	}
}

// Capture defaults: sessionconsult.List raised for capture, and the pause.
const (
	captureListed = 10_000 // so that captureRecent is what bounds them
	captureRecent = 72 * time.Hour
	captureIdle   = 15 * time.Minute
)

func (s *SessionSource) config() (sessionconsult.Config, time.Duration) {
	c := s.Config
	if c.MaxListed <= 0 {
		c.MaxListed = captureListed
	}
	if c.Recent <= 0 {
		c.Recent = captureRecent
	}
	c.Copies = true
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Cache == nil {
		s.Config.Cache = &sessionconsult.Cache{}
		c.Cache = s.Config.Cache
	}
	idle := s.Idle
	if idle <= 0 {
		idle = captureIdle
	}
	return c, idle
}

// paused reports a session capture may read now. One last heard of in the
// future says nothing about how long it is idle.
func paused(ss sessionconsult.Session, now time.Time, idle time.Duration) bool {
	if !ss.Live {
		return true
	}
	return ss.Status == sessionconsult.StatusIdle && (!ss.Last.After(now.Add(-idle)) || ss.Last.After(now.Add(clockSlack)))
}

// Chats lists the paused sessions, one chat per first session.
func (s *SessionSource) Chats(ctx context.Context) ([]Chat, error) {
	c, idle := s.config()
	now := c.Now()
	s.read, s.live = map[string]map[string]*reading{}, map[string]bool{}
	was := s.at
	s.at = map[string]*reading{}
	var out []Chat
	for _, ss := range s.listed(c) {
		if ctx.Err() != nil {
			maps.Copy(s.at, was)
			return out, ctx.Err()
		}
		for _, path := range ss.Transcripts() {
			tr := was[path]
			if tr == nil {
				tr = &reading{tr: Transcript{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}}
				if s.kept != nil {
					if p, ok := s.kept(path); ok {
						tr.goOn(p)
					}
				}
			}
			s.at[path] = tr
			if s.Files == nil && !paused(ss, now, idle) {
				continue
			}
			info, err := os.Stat(path)
			if err == nil && !tr.asIs(info) {
				err = tr.more(path)
			}
			if err != nil || programmaticEntry(tr.tr.Entrypoint) {
				continue
			}
			id := tr.tr.ID
			if tr.tr.First != "" {
				id = tr.tr.First
			}
			if s.read[id] == nil {
				s.read[id] = map[string]*reading{}
				out = append(out, Chat{ID: id, Name: ss.Title, Kind: "coding session", LastMessageAt: ss.Last})
			}
			s.read[id][path] = tr
			s.live[id] = s.live[id] || ss.Live
		}
	}
	return out, nil
}

// places are how far a chat's transcripts are done with, those that are not
// stored yet, once after has passed.
func (s *SessionSource) places(chat string, after Cursor) (out []place) {
	for path, r := range s.read[chat] {
		if p, ok := r.place(path, chat, after, s.passes(after), s.heard); ok {
			out = append(out, p)
		}
	}
	return out
}

// stored notes that p is.
func (s *SessionSource) stored(p place) { s.at[p.Path].kept = p }

// listed are the sessions to read: Files as ended sessions, or List's.
func (s *SessionSource) listed(c sessionconsult.Config) []sessionconsult.Session {
	if s.Files == nil {
		return sessionconsult.List(c)
	}
	out := make([]sessionconsult.Session, 0, len(s.Files))
	for _, f := range s.Files {
		out = append(out, sessionconsult.Ended(f))
	}
	return out
}

// programmaticEntry is a session a program started, which is not the
// operator's own (sessionconsult lists by the first records; this is the
// whole file's word).
func programmaticEntry(e string) bool { return strings.HasPrefix(e, "sdk") }

// Turns are a chat's turns still to be read, oldest first, each once though
// several of its transcripts hold it. The others are not kept.
func (s *SessionSource) Turns(chat Chat, after Cursor) []Turn {
	var out []Turn
	for _, r := range s.read[chat.ID] {
		r.pass(s.passes(after), s.heard)
		out = append(out, r.tr.Turns...)
	}
	now := s.now()
	for i := range out {
		if out[i].At.After(now.Add(clockSlack)) {
			out[i].At = now
		}
	}
	slices.SortStableFunc(out, func(a, b Turn) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Text, b.Text))
	})
	had := make(map[string]bool, len(out))
	return slices.DeleteFunc(out, func(t Turn) bool {
		again := had[t.key]
		had[t.key] = true
		return again
	})
}

// Messages is Turns as messages.
func (s *SessionSource) Messages(_ context.Context, chat Chat, after Cursor, limit int) ([]Message, error) {
	var out []Message
	for _, t := range s.Turns(chat, after) {
		if limit > 0 && len(out) == limit {
			break
		}
		out = append(out, Message{ID: t.ID, Chat: chat.ID, Sender: t.Role, Content: t.Text, At: t.At, FromMe: t.Role == "user"})
	}
	return out, nil
}

// Name is the role: a session has the operator and an assistant.
func (s *SessionSource) Name(_ context.Context, sender string) string { return sender }

var _ Source = (*SessionSource)(nil)
