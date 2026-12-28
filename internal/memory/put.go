package memory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/MelloB1989/karmax/internal/store"
)

// For says whom a note is put for. Exactly one is set: a boundary, whose
// shared section it goes to, members of the directory, or the operators.
type For struct {
	Shared    string
	Members   []string
	Operators bool
}

// Trail says how a note came to be put. ID takes it back again. Origin is the
// handle of the note of the global namespace it is a copy of, List the list it
// came by, and By who or what decided it: "person:<login>" for a person. Basis
// is that of the copy's row. Fact is set when the copy is of that one fact of
// Origin (factHash) and not of all of it.
type Trail struct{ ID, Origin, List, By, Basis, Fact string }

var (
	// ErrNoShared: the boundary has no shared section in the config.
	ErrNoShared = errors.New("memory: this boundary has no shared section (memory.shared)")
	// ErrNoPlace: a member is not known, or has no namespace of their own.
	ErrNoPlace = errors.New("memory: this member has no memory of their own")
	// ErrDirect: it was said where not known to be several people, so only a
	// person may share it.
	ErrDirect = errors.New("memory: this was not said before several people; only a person may share it")
	// ErrBadPut is a For that is none or several, or a Trail without an ID.
	ErrBadPut = errors.New("memory: a note is put for one boundary, for members or for operators, with a trail")
)

// The audiences of what was put. Only Put writes them, and a read for a person
// goes by them.
func sharedAudience(boundary string) string { return "shared:" + boundary }
func memberAudience(member string) string   { return "member:" + member }

// byPerson reports a decision of a person.
func (t Trail) byPerson() bool {
	who, ok := strings.CutPrefix(t.By, "person:")
	return ok && strings.TrimSpace(who) != ""
}

// apart reports what was said in a chat that is not known to be of several people.
func (s Source) apart() bool {
	return s.Apart || s.Direct || (s.Chat != "" || s.Conversation != "" || s.Channel == FleetChannel) && !s.several() && s.OpenTo == ""
}

type place struct {
	ns, audience string
}

// places are the namespaces a note goes to, or why it cannot.
func (s *Scopes) places(to For) (out []place, err error) {
	switch {
	case to.Shared != "" && len(to.Members) == 0 && !to.Operators:
		ns, ok := s.shared[to.Shared]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrNoShared, to.Shared)
		}
		return []place{{ns, sharedAudience(to.Shared)}}, nil
	case to.Shared == "" && len(to.Members) == 0 && to.Operators:
		return []place{{s.global, AudienceOperator}}, nil
	case to.Shared != "" || len(to.Members) == 0 || to.Operators:
		return nil, ErrBadPut
	}
	known, err := s.store.MemberKeys()
	if err != nil {
		return nil, err
	}
	for _, m := range to.Members {
		if !slices.Contains(known, m) {
			return nil, fmt.Errorf("%w: %q is nobody the directory knows", ErrNoPlace, m)
		}
		ns, why, err := s.ownNamespace(m)
		if err != nil {
			return nil, err
		} else if why != "" {
			return nil, fmt.Errorf("%w: %s: %s", ErrNoPlace, m, why)
		}
		if p := (place{ns, memberAudience(m)}); !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// Put files a note for whom it is meant, each copy in a document of its own,
// so that taking it back takes nothing else. It looks at every place before it
// writes to any. The same trail again writes nothing twice.
func (s *Scopes) Put(ctx context.Context, e MemoryEntry, to For, t Trail) ([]Saved, error) {
	if strings.TrimSpace(t.ID) == "" || strings.TrimSpace(e.Content) == "" || IsLoopLog(e) {
		return nil, ErrBadPut
	}
	if s.store == nil {
		return nil, errors.New("memory: there is no store to note the copy in")
	}
	if to.Shared != "" && e.Source.apart() && !t.byPerson() {
		return nil, ErrDirect
	}
	at, err := s.places(to)
	if err != nil {
		return nil, err
	}
	s.factory.putting.Lock()
	defer s.factory.putting.Unlock()
	had, err := s.store.MemoryCopies(t.ID)
	if err != nil {
		return nil, err
	}
	facts := cmp.Or(t.Fact, strings.Join(factsUnder(e.Content), " "))
	var out []Saved
	for _, p := range at {
		sum := sha256.Sum256([]byte(t.ID + "\x00" + p.ns))
		id := hex.EncodeToString(sum[:16])
		i := slices.IndexFunc(had, func(c store.MemoryCopy) bool { return c.ID == id })
		if i >= 0 && had[i].State == store.CopyThere {
			out = append(out, Saved{State: SaveSame, Of: had[i].Handle})
			continue
		}
		m := s.factory.For(s.agentID, p.ns)
		if i >= 0 && had[i].State == store.CopyPutting { // a KARMAX that stopped here may have written it
			if err := m.takeCopy(ctx, had[i].Handle); err != nil {
				return out, err
			}
		}
		saved, err := m.putCopy(e, p.audience, "put-"+id, func(handle string, state string) error {
			return s.store.SaveMemoryCopy(store.MemoryCopy{ID: id, Trail: t.ID, Namespace: p.ns, Handle: handle, Origin: t.Origin, From: s.global, Facts: facts,
				Said: factHash(e.Content), List: t.List, By: t.By, Basis: t.Basis, State: state, At: time.Now().UnixMilli()})
		})
		if err != nil {
			return out, err
		}
		out = append(out, saved)
	}
	return out, nil
}

// putCopy writes one copy under a name of its own. It is compared with nothing:
// where it goes was decided, and it must not end up in another note.
func (m *Manager) putCopy(e MemoryEntry, audience, name string, note func(handle, state string) error) (Saved, error) {
	if err := m.checkText(&e); err != nil {
		return Saved{}, err
	}
	e.ID, e.Namespace, e.AgentID, e.CreatedAt = uuid.New().String(), m.namespace, m.agentID, time.Now()
	e.Person, e.Part, e.Supersedes, e.Outdates, e.path = "", "", "", "", ""
	e.Related = nil // a link would quote another note
	e.Tags = append([]string{name}, e.Tags...)
	e.Source.Audience, e.Source.Operator = audience, false
	handle := e.ID
	if m.HasRemote() {
		handle = PathFor(e, nil)
	}
	if err := note(handle, store.CopyPutting); err != nil {
		return Saved{}, err
	}
	saved, err := m.add(e)
	if err != nil {
		return Saved{}, err
	}
	return saved, note(handle, store.CopyThere)
}

// takeCopy removes a copy; one that is not there is gone already.
func (m *Manager) takeCopy(ctx context.Context, handle string) error {
	e, err := m.Load(WithAsker(ctx, TheOperator), handle)
	if err == nil && e == nil || errors.Is(err, ErrNotStored) {
		return nil
	}
	return m.forget(ctx, handle)
}

// TakeBack removes every copy that was put under a trail, and says how many.
// It touches no note that Put did not write.
func (s *Scopes) TakeBack(ctx context.Context, trail string) (n int, err error) {
	if strings.TrimSpace(trail) == "" {
		return 0, ErrBadPut
	}
	return s.factory.takeBack(ctx, s.agentID, trail)
}

func (f *ManagerFactory) takeBack(ctx context.Context, agentID, trail string) (n int, err error) {
	f.putting.Lock()
	defer f.putting.Unlock()
	all, err := f.db.MemoryCopies(trail)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, c := range all {
		if c.State == store.CopyTaken {
			continue
		}
		if err := f.For(agentID, c.Namespace).takeCopy(ctx, c.Handle); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.Namespace, err))
			continue
		}
		c.State, c.At = store.CopyTaken, time.Now().UnixMilli()
		if err := f.db.SaveMemoryCopy(c); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// OrgSource is a place whose facts are a boundary's to share: a repo, or a
// chat of several people, by its channel and its id.
type OrgSource struct{ Boundary, Repo, Channel, Chat string }

// SharedBy is the boundary whose place a fact came from, "" for none. A source
// that is not known to be before several people is never one.
func SharedBy(places []OrgSource, s Source) string {
	if s.apart() || s.Unsure {
		return ""
	}
	for _, p := range places {
		switch {
		case p.Boundary == "" || s.Boundary != "" && s.Boundary != p.Boundary:
		case p.Repo != "":
			if s.Chat == "" && slices.ContainsFunc(s.Refs, func(ref string) bool {
				_, at, ok := strings.Cut(ref, ":")
				repo, _, _ := strings.Cut(at, "#")
				return ok && strings.EqualFold(repo, p.Repo)
			}) {
				return p.Boundary
			}
		case p.Channel != "" && p.Chat != "" && strings.EqualFold(s.Channel, p.Channel) && s.Chat == p.Chat:
			return p.Boundary
		}
	}
	return ""
}
