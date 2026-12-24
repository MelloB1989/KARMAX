package sessionconsult

import (
	"os"
	"sync"

	"github.com/MelloB1989/karmax/internal/chatlog"
)

// Cache keeps what List read of each transcript, so that listing again costs
// a stat for a file nobody wrote to. The zero value is ready.
type Cache struct {
	mu   sync.Mutex
	seen map[string]looked
	used map[string]looked
}

// looked is what List reads of one transcript.
type looked struct {
	info  os.FileInfo
	entry string
	tail  *chatlog.Tail // nil: not read
}

// begin and end bracket one List: what it did not look at is dropped.
func (c *Cache) begin() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.used = map[string]looked{}
}

func (c *Cache) end() {
	if c == nil {
		return
	}
	c.seen, c.used = c.used, nil
	c.mu.Unlock()
}

// at is what is known of a file as it is now.
func (c *Cache) at(path string, info os.FileInfo) looked {
	if c == nil {
		return looked{info: info}
	}
	if l, ok := c.used[path]; ok {
		return l
	}
	l := c.seen[path]
	if l.info == nil || !os.SameFile(l.info, info) || l.info.Size() != info.Size() || !l.info.ModTime().Equal(info.ModTime()) {
		l = looked{info: info}
	}
	c.used[path] = l
	return l
}

func (c *Cache) put(path string, l looked) {
	if c != nil {
		c.used[path] = l
	}
}

// entrypoint is how the session in a file was started.
func (c *Cache) entrypoint(path string, info os.FileInfo) string {
	l := c.at(path, info)
	if l.entry == "" {
		if l.entry = entrypointOf(path); l.entry == "" {
			l.entry = "?" // it says nothing, which need not be asked again
		}
		c.put(path, l)
	}
	if l.entry == "?" {
		return ""
	}
	return l.entry
}

// tail is the end of a file, false when it cannot be read.
func (c *Cache) tail(path string, max int64) (chatlog.Tail, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return chatlog.Tail{}, false
	}
	l := c.at(path, info)
	if l.tail == nil {
		t, err := chatlog.ReadTail(path, max)
		if err != nil {
			return chatlog.Tail{}, false
		}
		l.tail = &t
		c.put(path, l)
	}
	return *l.tail, true
}
