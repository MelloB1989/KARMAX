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
	log     *zap.Logger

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
	return rosterSource{Source: src, For: m.rosters[service], Persons: true}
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
