package desk

import (
	"os"
	"strings"
	"time"
)

// entryStamp is an entry's size and time: writing it again changes one.
type entryStamp struct {
	size int64
	mod  time.Time
}

// dirStamp is dir's entries that may change the list, as linux's woken
// counts them: never a dot-named temp file, and in sessions only .json
// files, not .key ones. kqueue names no entry: a change is told by this.
func dirStamp(dir string, sessions bool) map[string]entryStamp {
	es, _ := os.ReadDir(dir)
	out := make(map[string]entryStamp, len(es))
	for _, e := range es {
		n := e.Name()
		if strings.HasPrefix(n, ".") || (sessions && !strings.HasSuffix(n, ".json")) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			out[n] = entryStamp{fi.Size(), fi.ModTime()}
		}
	}
	return out
}
