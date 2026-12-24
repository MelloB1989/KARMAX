package memory

import (
	"encoding/json"
	"slices"
	"time"
)

// Who may be told a fact: the people who were told it. A chat is only where
// they were told.

// looks are how long one look at who is in a chat speaks for the time before it.
const looks = 24 * time.Hour

// roomSeen is a chat's readers as a look found them.
type roomSeen struct {
	Channel string `json:"channel"`
	Account string `json:"account,omitempty"`
	Room
}

// saw notes who is in a chat.
func (f *facts) saw(s Source, r Room, at time.Time) error {
	if s.Conversation == "" {
		return nil
	}
	r.Members = slices.Clone(r.Members)
	slices.Sort(r.Members)
	b, err := json.Marshal(roomSeen{s.Channel, s.Account, r})
	if err != nil {
		return err
	}
	return f.db.SawRoom(shortHash("room", s.Conversation, string(b), at.String()), s.Conversation, string(b), at.UnixMilli())
}

// room is who was in a chat at a time: those the look before it and the look
// after it both found, as somebody who came or went between them may not have
// heard it. nil is not known.
func (f *facts) room(conversation string, at time.Time) (*roomSeen, error) {
	if conversation == "" {
		return nil, nil
	}
	rows, err := f.db.Rooms(conversation)
	if err != nil {
		return nil, err
	}
	var before, after *roomSeen
	for _, r := range rows {
		var x roomSeen
		if err := json.Unmarshal([]byte(r.Members), &x); err != nil {
			return nil, err
		}
		switch first, last := time.UnixMilli(r.FirstSeen), time.UnixMilli(r.LastSeen); {
		case !first.After(at) && !last.Before(at):
			return &x, nil
		case last.Before(at):
			before = &x
		case after == nil && (before != nil || first.Sub(at) <= looks):
			after = &x
		}
	}
	if before == nil || after == nil {
		if before == nil {
			return after, nil
		}
		return before, nil
	}
	before.Members = slices.DeleteFunc(before.Members, func(m string) bool { return !slices.Contains(after.Members, m) })
	if before.OpenTo != after.OpenTo {
		before.OpenTo = ""
	}
	return before, nil
}

// told is a source with who heard it.
func (f *facts) told(s Source, to *Room) (Source, error) {
	r := &roomSeen{}
	if to != nil {
		r.Room = *to
	} else {
		var err error
		if r, err = f.room(s.Conversation, s.At); err != nil || r == nil {
			return s, err
		}
	}
	s.OpenTo, s.Told = r.OpenTo, nil
	for _, h := range append([]string{s.Person}, r.Members...) {
		if p, _ := f.who(s.Channel, s.Account, h); p.ID != "" && !slices.Contains(s.Told, p.ID) {
			s.Told = append(s.Told, p.ID)
		}
	}
	slices.Sort(s.Told)
	return s, nil
}

// readers are the people an answer goes to.
type readers struct {
	who    Asker
	mode   FactsMode
	off    Rules
	people []Person
	known  bool   // people is all of them
	open   string // the company whose staff may read the answer too
	left   bool   // one of them has left: nobody is told anything
	now    time.Time
	query  string // what is asked, if anything
}

func (f *facts) readers(a Asker, now time.Time) (readers, error) {
	r := readers{who: a, mode: f.Mode, off: f.off, now: now}
	if a.Operator {
		return r, nil
	}
	add := func(channel, account, handle string) {
		if p, _ := f.who(channel, account, handle); p.ID != "" {
			r.people = append(r.people, p)
			r.left = r.left || r.gone(p)
		}
	}
	add(a.at.Channel, a.at.Account, a.at.Person)
	if a.at.Direct {
		r.known = len(r.people) == 1
		return r, nil
	}
	seen, err := f.room(a.Conversation, now)
	if err != nil || seen == nil {
		return r, err
	}
	r.known, r.open = true, seen.OpenTo
	for _, h := range seen.Members {
		add(seen.Channel, seen.Account, h)
	}
	return r, nil
}

func (r readers) gone(p Person) bool {
	return !p.Left.IsZero() && !r.now.Before(p.Left) && r.off&RuleLeaver == 0
}

// may reports whether these readers may be told what t says.
func (r readers) may(t telling) bool {
	if r.who.Operator || r.off&RuleAudience != 0 {
		return true
	}
	if r.left || t.Outsider && r.off&RuleOutsider == 0 {
		return false
	}
	if r.mode != FactsTold || !r.known || t.Source.Told == nil {
		return r.who.may(t.Source)
	}
	if r.open != "" && r.open != t.Source.OpenTo {
		return false
	}
	return !slices.ContainsFunc(r.people, func(p Person) bool {
		return !slices.Contains(t.Source.Told, p.ID) && (t.Source.OpenTo == "" || p.Company != t.Source.OpenTo || r.gone(p))
	})
}
