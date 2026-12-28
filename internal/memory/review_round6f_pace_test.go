package memory

import (
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Removals at a pace of 20 s: when is one sent again, if the store is slow, and
// if the answer does not come in time?
func TestYPGapBetweenRemovals(t *testing.T) {
	live(t)
	t.Setenv("KARMAX_MEMORY_OUTBOX_PACE", "20s")
	for _, slow := range []bool{false, true} {
		l := newTrue(t)
		r := l.r
		rnd := rand.New(rand.NewSource(7))
		last, least := map[string]time.Time{}, time.Hour
		again, writes := 0, map[string]int{}
		hang := false
		// A call given up on is still served while the next one comes, so l.mu
		// guards what these share.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			l.mu.Lock()
			if q.Method == http.MethodDelete {
				for _, p := range strings.Split(q.URL.Query().Get("path"), ",") {
					if at, ok := last[p]; ok {
						again++
						least = min(least, r.clock.now().Sub(at))
					}
					last[p] = r.clock.now()
				}
			}
			if q.Method == http.MethodPost {
				writes["n"]++
			}
			l.mu.Unlock()
			l.ServeHTTP(w, q)
			l.mu.Lock()
			late := slow && q.Method != http.MethodGet && rnd.Intn(5) == 0
			hang = hang || late
			l.mu.Unlock()
			if late {
				time.Sleep(400 * time.Millisecond) // it arrived, and the answer is late
			}
		}))
		r.url = srv.URL
		r.timeout = 100 * time.Millisecond
		r.restart(true)
		l.held = true
		n := 0
		l.lose = func() bool { return n%9 == 4 }
		for i := range 400 {
			p := fmt.Sprintf("facts/projects/long-name-of-a-project-%04d.md", i)
			l.mu.Lock()
			l.docs[p] = &tdoc{content: fmt.Sprintf("Project %04d.", i)}
			l.mu.Unlock()
			if i%5 == 0 {
				e := edit(p, fmt.Sprintf("Project %04d is over.", i), Internal("test"), Date{})
				zq(t, r, p, e, fmt.Sprintf("Project %04d.", i))
			} else {
				zq(t, r, p, MemoryEntry{ID: p}, fmt.Sprintf("Project %04d.", i))
			}
		}
		for i := range 24 * 60 * 3 {
			r.pass()
			r.clock.advance(20 * time.Second)
			l.mu.Lock()
			n = len(l.posts)
			l.mu.Unlock()
			if i%3 == 2 {
				l.apply() // up to a minute late
			}
		}
		srv.Close()
		st, _ := r.o.status()
		left := 0
		for p, d := range l.docs {
			if !strings.Contains(d.content, "is over") {
				left++
				_ = p
			}
		}
		t.Logf("slow=%v (hung %v): %d removals sent again, at least %v after; %d writes; unsaved %d, set aside %d, %d wrong", slow, hang, again, least, writes["n"], st.Unsaved, st.Quarantined, left)
		if again > 0 && least < 5*time.Minute || st.Unsaved+st.Quarantined+left > 0 {
			t.Error("sent again within 5 minutes, or left")
		}
	}
}
