package memory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// Memory for one person who asks from outside KARMAX's own chats: a session of
// the fleet, which says who writes in it. The rule is always the strict one,
// whatever KARMAX_MEMORY_SCOPES says.

// Reach is how much of memory a person's session may read.
type Reach string

const (
	// ReachShared: a shared section and nothing else, whatever else the asker
	// says. With a Boundary it is that one's; without, those of the companies
	// that the asker and all Readers belong to.
	ReachShared Reach = "shared"
	// ReachOwn: what the person themselves told.
	ReachOwn Reach = "own"
	// ReachOrganisation: that, and the shared sections of their companies. The
	// global namespace is never asked for them, so no filter can fail.
	ReachOrganisation Reach = "organisation"
	// ReachAll: that, and the global namespace. For operators. Other
	// members' namespaces are not in it.
	ReachAll Reach = "all"
)

// FleetChannel is the channel of what a person said in a session of the fleet.
// Such a source names the member themselves as its Person.
const FleetChannel = "fleet"

// The kinds of the directory that a login of the fleet is looked up by.
const (
	kindTailnet = "tailnet"
	kindEmail   = "email"
)

// PersonAsker is who asks. Login is who they were proven to be; Email is only
// what is said of them, so it can speak against a member and never for one: two
// logins may give the same email.
type PersonAsker struct {
	Login, Email string
	Reach        Reach
	// WithoutOwn leaves out what is theirs alone: others read the answer too.
	WithoutOwn bool
	// Boundary is for ReachShared alone: whoever asks for somebody says that
	// they may read this one's section. The directory is not asked then.
	Boundary string
	// Readers are the logins of the others who read the answer (ReachShared).
	Readers []string
}

// ErrBadAsker is an asker that does not say who they are or how far they reach.
var ErrBadAsker = errors.New("memory: the asker needs a login and a reach of shared, own, organisation or all")

// ErrNoSection is a boundary that shares nothing.
var ErrNoSection = errors.New("memory: memory.shared names no such boundary")

// PersonRecall is what one person may be told.
type PersonRecall struct {
	Results []SearchResult
	// Own says their own memory was read, and Why why it was not.
	Own bool
	Why string
	// Degraded says the store did not answer, so there may be more.
	Degraded bool
}

// UseShared names the namespace of what each boundary shares. One that is also
// the global namespace, or another boundary's, is an error: what it holds was
// not put there for everybody who would read it.
func (s *Scopes) UseShared(shared map[string]string) error {
	of := map[string]string{s.factory.storedAs(s.global): "the global namespace"}
	for _, boundary := range slices.Sorted(maps.Keys(shared)) {
		ns := shared[boundary]
		if strings.TrimSpace(boundary) == "" || !sharedName.MatchString(ns) {
			return fmt.Errorf("memory.shared: %q: %q: want a boundary, and a namespace of a-z, 0-9 and -", boundary, ns)
		}
		at := s.factory.storedAs(ns)
		if is, taken := of[at]; taken {
			return fmt.Errorf("memory.shared: %s: namespace %q is %s", boundary, ns, is)
		}
		if strings.Contains(at, MemberNamespaceInfix) {
			return fmt.Errorf("memory.shared: %s: namespace %q is named as a member's own", boundary, ns)
		}
		of[at] = "that of " + boundary
	}
	s.shared = maps.Clone(shared)
	return nil
}

// UsePeople lets a session of the fleet read and keep a person's own memory, and
// one with ReachAll read the global namespace. Without it a session is told what
// is shared and nothing else, whoever asks.
func (s *Scopes) UsePeople(on bool) { s.people = on }

var sharedName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// member is the member a login stands for, or why there is none.
func (s *Scopes) member(who PersonAsker) (member, why string, err error) {
	all, err := s.store.Directory()
	if err != nil {
		return "", "", err
	}
	// ToLower makes other characters into ASCII letters, the Kelvin sign into a
	// k. An email only speaks against a member, so there that is no harm.
	login, email := strings.ToLower(strings.TrimSpace(who.Login)), strings.ToLower(strings.TrimSpace(who.Email))
	if !plainASCII(strings.TrimSpace(who.Login)) {
		return "", "the login has characters that are not plain ASCII", nil
	}
	var byLogin, byEmail []string
	add := func(to *[]string, m string) {
		if !slices.Contains(*to, m) {
			*to = append(*to, m)
		}
	}
	for _, d := range all {
		id := strings.ToLower(strings.TrimSpace(d.ExternalID))
		if id == "" || d.Member == "" || d.ExternalKind != kindTailnet && d.ExternalKind != kindEmail {
			continue
		}
		if id == login && plainASCII(strings.TrimSpace(d.ExternalID)) {
			add(&byLogin, d.Member)
		}
		if id == email && d.ExternalKind == kindEmail {
			add(&byEmail, d.Member)
		}
	}
	switch {
	case len(byLogin) == 0:
		return "", "the directory names no member for this login", nil
	case len(byLogin) > 1:
		return "", "the directory names more than one member for this login", nil
	case slices.ContainsFunc(byEmail, func(m string) bool { return m != byLogin[0] }):
		return "", "the directory names another member for this email than for this login", nil
	}
	return byLogin[0], "", nil
}

func plainASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

// ownNamespace is where a member's own memory is, or why it cannot be told
// from somebody else's: two member ids can come to the same name, and an admin
// can give a member the global or a shared one.
func (s *Scopes) ownNamespace(member string) (ns, why string, err error) {
	ns = s.MemberNamespace(member)
	at := s.factory.storedAs(ns)
	if at == s.factory.storedAs(s.global) || slices.ContainsFunc(slices.Collect(maps.Values(s.shared)), func(x string) bool { return s.factory.storedAs(x) == at }) {
		return "", "their own memory is kept in a namespace that others read", nil
	}
	keys, err := s.store.MemberKeys()
	if err != nil {
		return "", "", err
	}
	for _, k := range keys {
		if k != member && s.factory.storedAs(s.MemberNamespace(k)) == at {
			s.log.Warn("memory: two members have one namespace; neither is told what is in it over the fleet", zap.String("namespace", ns))
			return "", "their own memory is kept in one namespace with another member's", nil
		}
	}
	return ns, "", nil
}

// said reports whether a fact is the member's own: put for them, or said by them in a
// session of the fleet, or in a chat by a sender the directory maps to them.
func (s *Scopes) said(member string) (func(Source) bool, error) {
	all, err := s.store.Directory()
	if err != nil {
		return nil, err
	}
	is := map[[2]string]bool{}
	for _, d := range all {
		if d.Member == member && d.ExternalKind != FleetChannel {
			is[[2]string{d.ExternalKind, d.ExternalID}] = true
		}
	}
	return func(f Source) bool {
		if f.Audience == memberAudience(member) {
			return true
		}
		if f.Channel == FleetChannel {
			return f.Person == member
		}
		return f.Person != "" && is[[2]string{f.Channel, f.Person}]
	}, nil
}

// RecallFor reads memory for one person: at most q.TopK of it, best first.
func (s *Scopes) RecallFor(ctx context.Context, q Query, who PersonAsker) (PersonRecall, error) {
	if strings.TrimSpace(who.Login) == "" || !slices.Contains([]Reach{ReachShared, ReachOwn, ReachOrganisation, ReachAll}, who.Reach) {
		return PersonRecall{}, ErrBadAsker
	}
	if who.Reach == ReachShared {
		return s.recallShared(ctx, q, who)
	}
	if who.Boundary != "" || len(who.Readers) > 0 {
		return PersonRecall{}, fmt.Errorf("%w; boundary and readers are for shared alone", ErrBadAsker)
	}
	if s.store == nil {
		return PersonRecall{}, errors.New("memory: there is no directory to look the asker up in")
	}
	if !s.people { // what is shared is all there is for a session
		who.WithoutOwn = true
		if who.Reach == ReachAll {
			who.Reach = ReachOrganisation
		}
	}
	var out PersonRecall
	member, why, err := s.member(who)
	if err != nil {
		return PersonRecall{}, fmt.Errorf("memory: look up the asker: %w", err)
	}
	var person store.Person
	if out.Why = why; member != "" {
		if person, _, err = s.store.PersonByMember(member); err != nil {
			return PersonRecall{}, fmt.Errorf("memory: look up the asker: %w", err)
		}
		if person.Gone(time.Now()) {
			return PersonRecall{Why: "they have left"}, nil
		}
	}

	var reads []personRead
	if member != "" && !who.WithoutOwn {
		ns, why, err := s.ownNamespace(member)
		if err != nil {
			return PersonRecall{}, fmt.Errorf("memory: find the asker's own memory: %w", err)
		}
		if out.Why = why; ns != "" {
			said, err := s.said(member)
			if err != nil {
				return PersonRecall{}, fmt.Errorf("memory: look up the asker: %w", err)
			}
			out.Own = true
			reads = append(reads, personRead{s.factory.For(s.agentID, ns), Asker{Strict: true, own: said}})
		}
	}
	if who.Reach == ReachAll {
		reads = append(reads, personRead{s.Global(), Asker{Strict: true, Operator: true}})
	}
	for boundary, ns := range s.shared {
		if who.Reach == ReachAll || who.Reach == ReachOrganisation && slices.Contains(person.Companies, boundary) {
			reads = append(reads, s.section(boundary, ns))
		}
	}
	return out.from(ctx, q, reads)
}

// personRead is one namespace, and as whom it is read.
type personRead struct {
	m   *Manager
	who Asker
}

// section reads what Put wrote for a boundary, and nothing else that got into
// its namespace: that was meant for nobody.
func (s *Scopes) section(boundary, ns string) personRead {
	is := sharedAudience(boundary)
	return personRead{s.factory.For(s.agentID, ns), Asker{Strict: true, own: func(f Source) bool { return f.Audience == is }}}
}

// recallShared reads shared sections. It has no way to another namespace.
func (s *Scopes) recallShared(ctx context.Context, q Query, who PersonAsker) (PersonRecall, error) {
	if who.Boundary != "" {
		ns, ok := s.shared[who.Boundary]
		if !ok {
			return PersonRecall{}, ErrNoSection
		}
		return PersonRecall{}.from(ctx, q, []personRead{s.section(who.Boundary, ns)})
	}
	if s.store == nil {
		return PersonRecall{}, errors.New("memory: there is no directory to look the asker up in")
	}
	companies, why, err := s.companies(who)
	if err != nil || why != "" {
		return PersonRecall{Why: why}, err
	}
	for _, login := range who.Readers {
		theirs, why, err := s.companies(PersonAsker{Login: login})
		if err != nil {
			return PersonRecall{}, err
		}
		if why != "" {
			return PersonRecall{Why: "somebody else who reads the answer: " + why}, nil
		}
		companies = slices.DeleteFunc(companies, func(c string) bool { return !slices.Contains(theirs, c) })
	}
	var reads []personRead
	for boundary, ns := range s.shared {
		if slices.Contains(companies, boundary) {
			reads = append(reads, s.section(boundary, ns))
		}
	}
	return PersonRecall{}.from(ctx, q, reads)
}

// companies are those of a login, or why there are none.
func (s *Scopes) companies(who PersonAsker) (of []string, why string, err error) {
	member, why, err := s.member(who)
	if err != nil {
		return nil, "", fmt.Errorf("memory: look up the asker: %w", err)
	}
	if why != "" {
		return nil, why, nil
	}
	person, _, err := s.store.PersonByMember(member)
	if err != nil {
		return nil, "", fmt.Errorf("memory: look up the asker: %w", err)
	}
	if person.Gone(time.Now()) {
		return nil, "they have left", nil
	}
	return slices.Clone(person.Companies), "", nil
}

// from is out with what the namespaces answer, best first.
func (out PersonRecall) from(ctx context.Context, q Query, reads []personRead) (PersonRecall, error) {
	type answer struct {
		got Recalled
		err error
	}
	got := make([]chan answer, len(reads))
	for i, r := range reads {
		got[i] = make(chan answer, 1)
		go func() {
			a, err := r.m.recallKept(ctx, q, r.who)
			got[i] <- answer{a, err}
		}()
	}
	for _, ch := range got {
		select {
		case a := <-ch:
			if a.err != nil {
				return PersonRecall{}, a.err
			}
			out.Degraded = out.Degraded || !a.got.DegradedSince.IsZero()
			for _, r := range a.got.Results {
				if !slices.ContainsFunc(out.Results, func(x SearchResult) bool { return x.Entry.Content == r.Entry.Content }) {
					out.Results = append(out.Results, r)
				}
			}
		case <-ctx.Done():
			return PersonRecall{}, ctx.Err()
		}
	}
	slices.SortStableFunc(out.Results, func(a, b SearchResult) int { return cmp.Compare(b.Score, a.Score) })
	if q.TopK > 0 && len(out.Results) > q.TopK {
		out.Results = out.Results[:q.TopK]
	}
	return out, nil
}

// ErrNotKept is a person who has no memory of their own to keep something in.
var ErrNotKept = errors.New("memory: it was not kept")

// KeepFor files what a person said to keep, in their own memory. session is
// where they said it.
func (s *Scopes) KeepFor(ctx context.Context, who PersonAsker, text, session string) error {
	if strings.TrimSpace(who.Login) == "" || strings.TrimSpace(text) == "" {
		return ErrBadAsker
	}
	if !s.people {
		return fmt.Errorf("%w: memory of people's own is off (memory.people in karmax.yaml)", ErrNotKept)
	}
	member, why, err := s.member(who)
	if err != nil {
		return fmt.Errorf("memory: look up who asks: %w", err)
	}
	if why != "" {
		return fmt.Errorf("%w: %s", ErrNotKept, why)
	}
	if p, _, err := s.store.PersonByMember(member); err != nil {
		return fmt.Errorf("memory: look up who asks: %w", err)
	} else if p.Gone(time.Now()) {
		return fmt.Errorf("%w: they have left", ErrNotKept)
	}
	src := Source{Channel: FleetChannel, Conversation: FleetChannel + ":" + session, Person: member, At: time.Now()}
	_, err = s.Put(ctx, MemoryEntry{Role: "system", Content: text, Category: "context", Source: src}, For{Members: []string{member}},
		Trail{ID: "keep-" + uuid.NewString(), By: "person:" + strings.ToLower(strings.TrimSpace(who.Login))})
	if errors.Is(err, ErrNoPlace) {
		return fmt.Errorf("%w: %w", ErrNotKept, err)
	}
	return err
}
