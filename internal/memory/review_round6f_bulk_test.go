package memory

import "math/rand"
import "time"

func newBulkY(r *outRig) *bulkLoom {
	return &bulkLoom{rnd: rand.New(rand.NewSource(1)), clock: r.clock, docs: map[string]*tdoc{}, removed: map[string]time.Time{}}
}
func (l *bulkLoom) get(p string) *tdoc { l.mu.Lock(); defer l.mu.Unlock(); return l.docs[p] }
