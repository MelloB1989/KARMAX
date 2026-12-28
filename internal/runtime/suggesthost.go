package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memsuggest"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

const (
	memoryRoutingSwitch = "KARMAX_MEMORY_ROUTING"
	// A decision model that is slow or away must not hold up what the chat
	// loops keep: it has this long for a fact, and then this long to recover.
	suggestWait = 15 * time.Second
	suggestRest = 10 * time.Minute
)

// memorySuggester records which facts of the chat loops could be told to
// everybody of their boundary. The facts are stored already, and stay as and
// where they are.
type memorySuggester struct {
	store     *store.Store
	namespace string
	assistant []string          // the names the assistant goes by
	shared    map[string]string // the boundaries that have a shared section
	// ask is the decision model, nil while there is none.
	ask func() memsuggest.Asker
	// rosters say who is in a service's chats.
	rosters map[string]func(chatmemory.Chat) comms.Roster
	// who knows the operator's accounts and the one KARMAX is linked to.
	who *identity.Directory
	log *zap.Logger

	mu   sync.Mutex
	rest time.Time // until when the decision model is not asked
}

// newMemorySuggester is nil unless KARMAX_MEMORY_ROUTING=suggest.
func newMemorySuggester(s *store.Store, namespace string, assistant []string, shared map[string]string, host func() *KarmaxRuntime, log *zap.Logger) *memorySuggester {
	if switches.Level(memoryRoutingSwitch) != memsuggest.Mode {
		return nil
	}
	return &memorySuggester{store: s, namespace: namespace, assistant: assistant, shared: shared, log: log,
		ask: func() memsuggest.Asker {
			rt := host()
			if rt == nil || !rt.reflex.Available() {
				return nil
			}
			return func(ctx context.Context, state any, qs jev.Questions) (*jev.Result, error) {
				return rt.reflex.Ask(jevgate.For(ctx, jevgate.Placing, 0), state, qs)
			}
		}}
}

// setIdentity says which accounts are the operator's and KARMAX's own.
func (m *memorySuggester) setIdentity(who *identity.Directory) {
	if m != nil {
		m.who = who
	}
}

// setRoster says who is in a service's chats, before its loop starts.
func (m *memorySuggester) setRoster(service string, of func(chatmemory.Chat) comms.Roster) {
	if m == nil || of == nil {
		return
	}
	if m.rosters == nil {
		m.rosters = map[string]func(chatmemory.Chat) comms.Roster{}
	}
	m.rosters[service] = of
}

// withRoster gives src the persons in a service's chats: a fact is suggested
// only from a chat that is known to be of several.
func (m *memorySuggester) withRoster(service string, src chatmemory.Source) chatmemory.Source {
	if m == nil || src == nil || m.rosters[service] == nil {
		return src
	}
	return rosterSource{Source: src, For: m.rosters[service],
		Persons: func(ctx context.Context, src chatmemory.Source, room comms.Members) ([]string, bool) {
			return m.persons(ctx, service, src, room)
		}}
}

// persons are a chat's members with one id for each different person. A member
// counts only when the directory says who it is: a number or a user nobody has
// placed may be an app, a guest, or the second account of somebody who is
// there already. The operator counts once, and only when the directory or the
// people list says which member they are; otherwise one of the others may be
// the operator under another account. False when it cannot be told.
func (m *memorySuggester) persons(ctx context.Context, service string, src chatmemory.Source, room comms.Members) ([]string, bool) {
	for {
		r, ok := src.(rosterSource)
		if !ok {
			break
		}
		src = r.Source
	}
	var own []string
	if o, ok := src.(interface {
		Own(ctx context.Context) ([]string, bool)
	}); ok {
		// One that is missing here counts for nobody unless the directory
		// places it, and then it is who the directory says.
		own, _ = o.Own(ctx)
	}
	all, err := m.store.Directory()
	if err != nil {
		m.log.Warn("memory suggestions: the directory could not be read", zap.Error(err))
		return nil, false
	}
	listed, err := m.store.ListPeople()
	if err != nil {
		m.log.Warn("memory suggestions: the people list could not be read", zap.Error(err))
		return nil, false
	}
	key := func(id string) string {
		if service == "whatsapp" { // its roster gives ids without their server
			return identity.Bare(id)
		}
		return id
	}
	isOwn := func(id string) bool { return slices.Contains(own, id) || m.who.IsOperator(id) }
	memberOf, names := map[string]string{}, map[string][]string{}
	operator, nobody := map[string]bool{}, map[string]bool{}
	for _, d := range all {
		if d.Member == "" {
			continue
		}
		if n := spaced(d.Name); n != "" {
			names[d.Member] = append(names[d.Member], n)
			if slices.ContainsFunc(m.assistant, func(a string) bool { return spaced(a) == n }) {
				nobody[d.Member] = true
			}
		}
		if d.ExternalKind == service {
			memberOf[key(d.ExternalID)] = d.Member
			if isOwn(d.ExternalID) {
				operator[d.Member] = true
			}
		}
	}
	for _, p := range listed {
		switch {
		case p.Member == "":
		case p.Role == string(identity.RoleOperator):
			operator[p.Member] = true
		case p.Role == string(identity.RoleBot):
			nobody[p.Member] = true
		}
	}
	// Two members of one name are taken for one person.
	counted, called := map[string]bool{}, map[string]bool{spaced(m.who.Name()): true}
	for o := range operator {
		for _, n := range names[o] {
			called[n] = true
		}
	}
	var people []string
	operatorAs := ""
	for _, id := range room.People {
		member := memberOf[key(id)]
		switch {
		case slices.Contains(room.Apps, id), m.who.RoleOf(id) == identity.RoleLinked:
		case isOwn(id), operator[member]:
			operatorAs = id
		case member == "", nobody[member], counted[member]:
		default:
			counted[member] = true
			again := slices.ContainsFunc(names[member], func(n string) bool { return called[n] })
			for _, n := range names[member] {
				called[n] = true
			}
			if !again {
				people = append(people, id)
			}
		}
	}
	if operatorAs != "" && len(operator) > 0 {
		people = append(people, operatorAs)
	}
	return people, true
}

// tune has a chat loop ask who each fact is for; boundary says whose a chat is.
func (m *memorySuggester) tune(cfg *chatmemory.Config, boundary func(chatmemory.Chat) string) {
	if m == nil || cfg.Facts {
		return
	}
	cfg.Audience = func(ctx context.Context, e memory.MemoryEntry, c chatmemory.AudienceClaim) {
		of := e.Source.Boundary
		if of == "" && boundary != nil {
			of = boundary(chatmemory.Chat{ID: e.Source.Chat, Account: e.Source.Account, IsGroup: e.Source.Group})
		}
		m.filed(ctx, e, c, of)
	}
}

func (m *memorySuggester) filed(ctx context.Context, e memory.MemoryEntry, c chatmemory.AudienceClaim, boundary string) {
	set, asked, err := m.asked(e, c, boundary)
	if err != nil {
		m.log.Warn("memory suggestions: the directory could not be read", zap.Error(err))
		return
	}
	v, probs, err := memsuggest.Ask(ctx, m.asker(), set, asked)
	if err != nil {
		if !errors.Is(err, memsuggest.ErrNoAnswer) {
			m.log.Warn("memory suggestions: could not decide about a fact", zap.Error(err))
		}
		return
	}
	row, err := memsuggest.Row(m.namespace, memory.FactHash(e.Content), boundary, e.Source.Audience, e.Source, v, probs, time.Now())
	if err == nil {
		err = m.store.AddMemoryRoute(row)
	}
	if err != nil {
		m.log.Warn("memory suggestions: could not record a decision", zap.Error(err))
	}
}

// asker is the decision model with a time limit, nil while it rests.
func (m *memorySuggester) asker() memsuggest.Asker {
	m.mu.Lock()
	resting := time.Now().Before(m.rest)
	m.mu.Unlock()
	ask := m.ask()
	if ask == nil || resting {
		return nil
	}
	return func(ctx context.Context, state any, qs jev.Questions) (*jev.Result, error) {
		ctx, cancel := context.WithTimeout(ctx, suggestWait)
		defer cancel()
		res, err := ask(ctx, state, qs)
		if err != nil {
			m.mu.Lock()
			m.rest = time.Now().Add(suggestRest)
			m.mu.Unlock()
			m.log.Info("memory suggestions: the decision model gave no answer; facts are kept as always and not looked at for a while", zap.Error(err))
		}
		return res, err
	}
}

// asked is a stored fact as memsuggest takes it. Who wrote is found by the ids
// of the chat service, never by the names it shows; who is named, only by a
// full name that one member alone has.
func (m *memorySuggester) asked(e memory.MemoryEntry, c chatmemory.AudienceClaim, boundary string) (memsuggest.Setting, memsuggest.Asked, error) {
	all, err := m.store.Directory()
	if err != nil {
		return memsuggest.Setting{}, memsuggest.Asked{}, err
	}
	byID, name, owners := map[string]string{}, map[string]string{}, map[string][]string{}
	for _, d := range all {
		if d.Member == "" {
			continue
		}
		if d.ExternalKind == e.Source.Channel {
			byID[d.ExternalID] = d.Member
		}
		if n := spaced(d.Name); strings.Contains(n, " ") {
			if name[d.Member] = d.Name; !slices.Contains(owners[n], d.Member) {
				owners[n] = append(owners[n], d.Member)
			}
		} else if name[d.Member] == "" {
			name[d.Member] = d.Name
		}
	}
	set := memsuggest.Setting{Assistant: m.assistant,
		Open: e.Source.Group && e.Source.Several && !e.Source.Direct && !c.Narrowed && boundary != "" && m.shared[boundary] != ""}
	number := map[string]int{}
	add := func(member string, present bool) {
		if member == "" || number[member] > 0 || len(set.Candidates) >= memsuggest.MaxCandidates {
			return
		}
		set.Candidates = append(set.Candidates, memsuggest.Person{ID: member, Name: name[member], Present: present})
		number[member] = len(set.Candidates)
	}
	for _, w := range c.Wrote {
		add(byID[w], true)
	}
	fields := strings.Join(append([]string{e.Content}, e.Tags...), "\n")
	text, named := " "+spaced(fields)+" ", []string{}
	for n, who := range owners {
		if len(who) == 1 && strings.Contains(text, " "+n+" ") {
			named = append(named, who[0])
		}
	}
	slices.Sort(named)
	for _, p := range named {
		add(p, false)
	}
	inFact := len(set.Candidates)
	a := memsuggest.Asked{Fields: fields}
	for _, s := range c.Said {
		a.Said = append(a.Said, memsuggest.Said{Writer: byID[s.Writer], Text: s.Text})
	}
	if c.Audience != "" || c.Private != nil || c.Confided != nil {
		a.Reader = &memsuggest.Claim{Audience: c.Audience, Private: c.Private, Confided: c.Confided}
		for _, f := range c.For {
			if who := owners[spaced(f)]; len(who) == 1 {
				add(who[0], false)
				if n := number[who[0]]; n > 0 {
					a.Reader.For = append(a.Reader.For, n)
				}
			}
		}
	}
	for i := inFact; i < len(set.Candidates); i++ {
		set.Candidates[i].Unsaid = true
	}
	return set, a, nil
}

// spaced is a text's words in lower case with one space between them.
func spaced(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return strings.ContainsRune(" \t\n.,;:!?()<>\"'", r)
	}), " ")
}
