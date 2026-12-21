package desk

import (
	"sync"
	"time"
)

// heldTTL is how long what a tree holds open is taken as it was last seen.
const heldTTL = 5 * time.Second

// heldCache is what each process tree holds open, where looking is slow
// (slowOpen): a look answers with the last answer, and one older than
// heldTTL is looked at again in the background, never under m.mu.
type heldCache struct {
	mu sync.Mutex
	m  map[int]heldAt // root pid → its answer
}

type heldAt struct {
	id      string
	at      time.Time
	looking bool
}

// of is root's last answer. A stale one is looked at again by look, in a
// goroutine; changed is called once an answer differs from the last.
func (c *heldCache) of(root int, now func() time.Time, look func() string, changed func()) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.m[root]
	if h.looking || (ok && now().Sub(h.at) < heldTTL) {
		return h.id
	}
	if c.m == nil || len(c.m) > 256 {
		c.m = map[int]heldAt{}
	}
	h.looking = true
	c.m[root] = h
	go func() {
		id := look()
		c.mu.Lock()
		c.m[root] = heldAt{id: id, at: now()}
		c.mu.Unlock()
		if id != h.id {
			changed()
		}
	}()
	return h.id
}
