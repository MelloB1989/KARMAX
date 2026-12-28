package memory

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// KARMAX_MEMORY_SCOPES=count: what the rule would do, in numbers only. Nothing
// is held back, and no name, id or text is logged.

// ruleCountEvery is how long numbers are gathered before they are logged.
const ruleCountEvery = 10 * time.Minute

// ruleCount is what was counted for one kind of turn since the last line.
type ruleCount struct {
	turns   int // that read memory
	nothing int // of those, that found something and would have been told none of it
	notes   int // found
	cut     int // of those, that would have lost some or all of their text
}

type ruleCounter struct {
	mu    sync.Mutex
	kinds map[string]*ruleCount
	timer *time.Timer
}

type rawStoreKey struct{}

// InPlaceOfRaw marks a read that KARMAX answers for a server which read the
// store by itself. While the rule only counts, it is given all that server gave:
// also the operator's rules and others' how-tos, which every other reader is
// refused whatever the scopes.
func InPlaceOfRaw(ctx context.Context) context.Context {
	return context.WithValue(ctx, rawStoreKey{}, true)
}

// countsOnly reports a read that nothing at all is held back from.
func (m *Manager) countsOnly(ctx context.Context, who Asker) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.scopes == ScopesCount && !who.Strict && ctx.Value(rawStoreKey{}) != nil
}

// countFound counts what the rule would make of what a read found. It asks the
// store nothing.
func (m *Manager) countFound(ctx context.Context, who Asker, found []SearchResult) {
	judged := withoutRules(found, who)
	told, withheld, err := m.allowedBy(judged, who, func(_ string, f docFact, facts []docFact, sources map[string][]Source) []Source {
		return who.cutFrom(f, facts, sources)
	})
	if err == nil {
		m.countRule(ctx, who, len(found), len(told), len(withheld)+len(found)-len(judged))
	}
}

// cutFrom is the sources of a fact the store cut short, by what is recorded in
// its document alone: those of one that is not among the other facts, when all
// of these would be told. When they differ it is counted as held back.
func (a Asker) cutFrom(f docFact, facts []docFact, sources map[string][]Source) (from []Source) {
	text := strings.TrimSpace(f.text())
	if !strings.HasSuffix(text, "…") && !strings.HasSuffix(text, "...") || len(strings.TrimRight(text, ".… ")) < minCut {
		return nil
	}
	whole := map[string]bool{}
	for _, x := range facts {
		whole[factHash(x.text())] = true
	}
	for hash, of := range sources {
		if whole[hash] {
			continue
		}
		var told []Source
		for _, s := range of {
			if a.may(s) {
				told = append(told, s)
			}
		}
		if len(told) == 0 {
			return nil
		}
		from = append(from, told...)
	}
	return from
}

// countRule counts one read: found notes, of which told would have been told in
// whole or in part, and cut would have lost something.
func (m *Manager) countRule(ctx context.Context, who Asker, found, told, cut int) {
	if m.factory == nil {
		return
	}
	first, change := true, 0
	if t := TurnFrom(ctx); t != nil {
		t.mu.Lock()
		was := t.found > 0 && t.told == 0
		first, t.counted = !t.counted, true
		t.found, t.told = t.found+found, t.told+told
		// A later read of the turn may find what an earlier one did not.
		if is := t.found > 0 && t.told == 0; is && !was {
			change = 1
		} else if was && !is {
			change = -1
		}
		t.mu.Unlock()
	} else if found > 0 && told == 0 {
		change = 1
	}
	c := &m.factory.counter
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kinds == nil {
		c.kinds = map[string]*ruleCount{}
	}
	k := c.kinds[who.kind()]
	if k == nil {
		k = &ruleCount{}
		c.kinds[who.kind()] = k
	}
	if first {
		k.turns++
	}
	k.nothing, k.notes, k.cut = k.nothing+change, k.notes+found, k.cut+cut
	if c.timer == nil {
		c.timer = time.AfterFunc(ruleCountEvery, func() { c.log(m.factory.log) })
	}
}

// log writes one line for each kind of turn, and starts again from nothing. A
// turn that goes on over two lines can make a number of the second negative:
// the sums are right.
func (c *ruleCounter) log(log *zap.Logger) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	for kind, k := range c.kinds {
		log.Info("memory: scopes: counted, nothing held back", zap.String("turns_of", kind), zap.Int("turns", k.turns),
			zap.Int("turns_told_nothing", k.nothing), zap.Int("notes", k.notes), zap.Int("notes_cut", k.cut))
	}
	c.kinds = nil
}

// countedChannels are the channels a line may name. Any other word is one of an
// event's payload, which may be somebody's name.
var countedChannels = map[string]bool{"app": true, "voice": true, "whatsapp": true, "slack": true, "gchat": true, "gmail": true,
	"gcal": true, "github": true, "telegram": true, "linkedin": true}

// kind is what sort of turn an asker's is, with nothing that names it.
func (a Asker) kind() string {
	if a.Operator {
		return "operator"
	}
	if a.Conversation == "" {
		return "nobody known"
	}
	channel := a.at.Channel
	if !countedChannels[channel] {
		channel = "other"
	}
	switch {
	case a.Source().several(), a.at.Wider != "", a.shape == shapeGroup:
		return channel + " group"
	case a.at.Direct, a.shape == shapeDirect:
		return channel + " direct"
	}
	return channel + " chat"
}
