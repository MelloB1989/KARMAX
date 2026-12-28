package memory

import (
	"context"
	"regexp"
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

var channelName = regexp.MustCompile(`^[a-z][a-z_-]{0,19}$`)

// kind is what sort of turn an asker's is, with nothing that names it.
func (a Asker) kind() string {
	if a.Operator {
		return "operator"
	}
	if a.Conversation == "" {
		return "nobody known"
	}
	channel := a.at.Channel
	if !channelName.MatchString(channel) {
		channel = "other"
	}
	switch {
	case a.Source().several(), a.at.Wider != "":
		return channel + " group"
	case a.at.Direct:
		return channel + " direct"
	}
	return channel + " chat"
}
