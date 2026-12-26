package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/safety"
	"go.uber.org/zap"
)

// What recall says while the store does not answer.
//
// It used to fall back to the local rows, which stopped changing the day
// GitLoom became the store, and hand them out as if they were current. With
// the rule of Recall on, it says instead that memory is degraded, and gives
// only what is known not to be stale without saying so: the writes still
// queued here, and what the store last said to the same question, with its age.

// maxAnswers bounds the questions remembered.
const maxAnswers = 200

type answer struct {
	at      time.Time
	results []SearchResult
}

// answers are the store's last answers by question. Any change to what is
// held drops them all, so none can bring back a fact that was forgotten.
type answers struct {
	mu    sync.Mutex
	by    map[string]answer
	epoch int
}

func (a *answers) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.by, a.epoch = nil, a.epoch+1
}

func (a *answers) now() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.epoch
}

// keep remembers an answer asked for at epoch, unless something changed since.
func (a *answers) keep(question string, epoch int, got answer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.epoch != epoch {
		return
	}
	if a.by == nil {
		a.by = map[string]answer{}
	}
	a.by[question] = got
	if len(a.by) <= maxAnswers {
		return
	}
	oldest := question
	for q, x := range a.by {
		if x.at.Before(a.by[oldest].at) {
			oldest = q
		}
	}
	delete(a.by, oldest)
}

func (a *answers) get(question string) answer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.by[question]
}

// askStore is a search of the remote store. since is zero when it answered,
// else when it stopped, and then the results are what is known without it. Called
// with mu held.
func (m *Manager) askStore(ctx context.Context, query string, topK int, opts SearchOpts) (found []SearchResult, since time.Time) {
	query = safety.Mask(query)
	question := fmt.Sprintf("%s|%d|%+v", strings.ToLower(strings.Join(strings.Fields(query), " ")), topK, opts)
	epoch := m.answers.now()
	cctx, cancel := context.WithTimeout(ctx, m.remote.cfg.Timeout)
	defer cancel()
	res, err := m.remote.search(cctx, query, topK, opts)
	if err == nil {
		m.answers.keep(question, epoch, answer{at: m.remote.clock(), results: slices.Clone(res)})
		return m.withNotes(ctx, query, topK, m.withQueued(query, topK, res, opts), opts), time.Time{}
	}
	m.log.Warn("memory: degraded: GitLoom did not answer a search", zap.Error(err))
	last := m.answers.get(question)
	for _, r := range last.results {
		r.AsOf = last.at
		found = append(found, r)
	}
	return m.withQueued(query, topK, found, opts), m.remote.failingSince()
}

func (m *Manager) withQueued(query string, topK int, res []SearchResult, opts SearchOpts) []SearchResult {
	if out := m.remote.outboxed(); out != nil {
		return out.overlay(m.namespace, query, topK, res, opts, m.find)
	}
	return res
}

// failingSince is when the store stopped answering; now, if it answered
// something else since the failure being asked about.
func (g *gitloomBackend) failingSince() time.Time {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.downSince.IsZero() {
		return g.clock()
	}
	return g.downSince
}

// storeAway reports that GitLoom did not answer when it was last asked, so that
// a search may have missed what is held.
func (m *Manager) storeAway() bool {
	m.mu.Lock()
	g := m.remote
	m.mu.Unlock()
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return !g.downSince.IsZero()
}

// aged says on old answers how old they are.
func aged(rs []SearchResult, now time.Time) {
	for i := range rs {
		rs[i] = agedOne(rs[i], now)
	}
}

func agedOne(r SearchResult, now time.Time) SearchResult {
	if r.AsOf.IsZero() {
		return r
	}
	age := now.Sub(r.AsOf).Round(time.Minute)
	said := "less than a minute"
	if age > 0 {
		said = strings.TrimSuffix(age.String(), "0s")
	}
	return marked(r, "[as of "+said+" ago; memory is degraded and this may have changed] ")
}

// oldCopy says on a local row that it is from before the remote store.
func oldCopy(r SearchResult) SearchResult {
	r.AsOf = r.Entry.CreatedAt
	when := "of unknown date"
	if !r.AsOf.IsZero() {
		when = "from " + r.AsOf.In(OperatorLocation()).Format("2006-01-02")
	}
	return marked(r, "[old copy "+when+"; memory does not answer and this may be out of date] ")
}

func marked(r SearchResult, mark string) SearchResult {
	r.Entry.Content, r.Excerpt = mark+r.Entry.Content, mark+r.Excerpt
	return r
}

// Notice is what to tell whoever reads the results while memory is degraded;
// empty when it is not.
func (r Recalled) Notice() string {
	if r.DegradedSince.IsZero() {
		return ""
	}
	return notice(r.DegradedSince)
}

func notice(since time.Time) string {
	return "Memory is degraded since " + since.In(OperatorLocation()).Format("2006-01-02 15:04 MST") +
		": the store does not answer. What is shown is only what KARMAX has not sent it yet and earlier answers to the same question. " +
		"Anything else is unknown, not absent."
}

// noticeResult is the notice for a reader that only sees results. It has no
// ID, so there is nothing to forget or correct.
func noticeResult(since time.Time) SearchResult {
	return SearchResult{Entry: MemoryEntry{Role: RoleGitLoom, Content: notice(since), CreatedAt: since}, Score: 1, Excerpt: notice(since)}
}
