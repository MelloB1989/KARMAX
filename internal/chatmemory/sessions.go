package chatmemory

import (
	"context"
	"maps"
	"os"
	"path/filepath"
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

	live map[string]bool     // chat ID → the session is still open
	read map[string]*reading // chat ID → its transcript, from the last Chats
	// at is every listed transcript as far as it was read, by path, so that
	// one nobody wrote to costs a stat.
	at map[string]*reading
}

// Capture defaults: sessionconsult.List raised for capture, and the pause.
const (
	captureListed = 200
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

// paused reports a session capture may read now.
func paused(ss sessionconsult.Session, now time.Time, idle time.Duration) bool {
	if !ss.Live {
		return true
	}
	return ss.Status == sessionconsult.StatusIdle && !ss.Last.After(now.Add(-idle))
}

// Chats lists the paused sessions, one chat per first session.
func (s *SessionSource) Chats(ctx context.Context) ([]Chat, error) {
	c, idle := s.config()
	now := c.Now()
	s.read, s.live = map[string]*reading{}, map[string]bool{}
	was := s.at
	s.at = map[string]*reading{}
	var out []Chat
	for _, ss := range s.listed(c) {
		if ctx.Err() != nil {
			maps.Copy(s.at, was)
			return out, ctx.Err()
		}
		path := ss.Transcript()
		if path == "" {
			continue
		}
		tr := was[path]
		if tr == nil {
			tr = &reading{tr: Transcript{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}}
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
		if had, seen := s.read[id]; seen {
			// The same first session twice: read the longer file, which
			// holds the other's turns.
			if had.seen >= tr.seen {
				continue
			}
		} else {
			out = append(out, Chat{ID: id, Name: ss.Title, Kind: "coding session", LastMessageAt: ss.Last})
		}
		s.read[id], s.live[id] = tr, ss.Live
	}
	return out, nil
}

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

// Turns are a chat's turns the cursor has not passed, oldest first. Those it
// has passed are not kept.
func (s *SessionSource) Turns(chat Chat, after Cursor) []Turn {
	r := s.read[chat.ID]
	if r == nil {
		return nil
	}
	var out []Turn
	for _, t := range r.tr.Turns {
		if !after.Passed(Message{ID: t.ID, At: t.At}) {
			out = append(out, t)
		}
	}
	r.tr.Turns = out
	return out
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
