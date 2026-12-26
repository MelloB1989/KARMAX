package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

// Every write request makes GitLoom store its whole index and its whole
// archive once more, whether it holds one memory or hundreds. So the documents
// that are due for one namespace go in one request, and the next request to
// that namespace waits for the pace.
//
// GitLoom takes a request whole or not at all. It refuses one for a single bad
// memory, and one it accepted and cannot apply is lost whole, without a word.
// So a request that fails is halved until the bad documents are by themselves.
// First one document is sent alone: when that fails too it is the store that is
// down, and then nothing is halved, and one document at a time asks after it.
// With b bad documents among n this takes at most about b*log2(n/b)+3b requests
// that write and as many that fail: 56 and 75 for 10 among 300.

const (
	// maxBatch and maxBatchBytes bound one request. GitLoom takes 500
	// memories and 256 KiB, and the job it queues for them is a little longer
	// than the request.
	maxBatch      = 500
	maxBatchBytes = 200 << 10
	// maxForgetBytes bounds the paths of one forget, which go in its URL.
	maxForgetBytes = 4000
	// maxLooks is how many documents one pass looks for before it sends what
	// is new.
	maxLooks = 100
	// maxWrites is how many requests in a row may write what was just said
	// while removals wait.
	maxWrites = 3
	// lostShift is how much smaller a request gets each time its documents
	// were accepted and never seen: a quarter.
	lostShift = 2
	// maxProbes is how many documents are tried alone, at once, before the
	// store is taken to be down.
	maxProbes = 3
	// maxRun is how many requests may fail in a row while a request is halved
	// before that is asked again.
	maxRun = 20
	// provenFor is how long after a write the store is taken to be up.
	provenFor = 10 * time.Minute
	// maxMisses is how many reads in a row may fail before a pass gives up.
	maxMisses = 3

	outboxPaceEnv = "KARMAX_MEMORY_OUTBOX_PACE"
	outboxKV      = "memory-outbox"
	toldKey       = "told"
	changedKey    = "told-changed"
)

// lane is what the sender knows of one GitLoom namespace. It is kept in memory
// only: after a restart it starts with a whole request, sent at once.
type lane struct {
	sent time.Time // the last request that the store took, or may have
	// hold is when the store is tried again after fails failures in a row.
	hold  time.Time
	fails int
	// took is when the store last took a request, out that it seems to be down,
	// tried how many documents were sent alone since, and run how many requests
	// failed in a row since it took one.
	took  time.Time
	out   bool
	tried int
	run   int
	// forgot says that the last request removed documents, and wrote is how many
	// in a row wrote some.
	forgot bool
	wrote  int
	// suspect is a request that failed when the store may have been down. Once
	// it is up, that is halved.
	suspect []string
	// group sets apart the documents of a request that failed: only those with
	// the same number go together. 0 is none.
	group map[string]int
	last  int
	// bad are documents that failed alone while the store was up.
	bad  map[string]bool
	seen time.Time // when a write was last seen to have arrived
	// after is when a document that is not there yet is looked for again: it
	// cannot be sent before, and to read it at every pass tells nothing new.
	after map[string]time.Time
	// right are the rows that were seen to have arrived and are not saved yet.
	right map[string]bool
	// probe is when a store that shows nothing of what it took is next sent one
	// document again, after probes of them in a row.
	probe  time.Time
	probes int
	// with is how many documents the last request had that a document went in.
	with map[string]int
	// changed are answers that GitLoom applied and did not keep as sent, by
	// their rows: how often, and the time of its copy when that was last seen.
	changed map[string]changedAnswer
}

type changedAnswer struct {
	n  int
	at time.Time
}

// arrived notes that a write was seen in the store.
func (l *lane) arrived(now time.Time) { l.seen, l.probe, l.probes = now, time.Time{}, 0 }

// split halves a request that failed.
func (l *lane) split(paths []string) {
	for i, p := range paths {
		l.group[p] = l.last + 1 + min(1, i/max(1, len(paths)/2))
	}
	l.last += 2
}

// item is one document ready to be sent. Its path is not locked meanwhile, so
// before it goes it is looked at again: see hold.
type item struct {
	g        *gitloomBackend
	due      store.MemoryOutboxRow
	rows     []row // every unsaved row of the document
	send     []row // those folded into m
	m        gitloom.NewMemory
	occurred time.Time
	size     int
	forget   bool
	// lost is how often it was accepted and not seen since, and since is when
	// it was last sent.
	lost  int
	since time.Time
	// single has the document sent as it always was, by itself: see post.
	single bool
	seq    uint64 // KARMAX's own last write to it when it was read
}

func pathsOf(items []*item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.due.Path
	}
	return out
}

// laneOf is the lane of a backend's namespace. Two of KARMAX's own namespaces
// can be one at GitLoom, and then they share it.
func (o *outbox) laneOf(g *gitloomBackend, local string) *lane {
	l := o.lanes[g.cfg.Namespace]
	if l == nil {
		l = &lane{group: map[string]int{}, bad: map[string]bool{}, changed: map[string]changedAnswer{}, with: map[string]int{}, after: map[string]time.Time{}, right: map[string]bool{}}
		o.lanes[g.cfg.Namespace] = l
	}
	o.byLocal[local] = l
	return l
}

// held is how long until the next request to a namespace may go.
func (o *outbox) held(l *lane) time.Duration {
	now := o.now()
	wait := o.wait(now)
	if l != nil && o.bundle.Load() {
		wait = max(wait, l.hold.Sub(now))
		if !l.sent.IsZero() {
			wait = max(wait, l.sent.Add(o.pace).Sub(now))
		}
	}
	return max(wait, 0)
}

// sender is one pass over the due rows of one namespace.
type sender struct {
	o   *outbox
	ns  string
	l   *lane
	all bool
	err error // the last thing that went wrong
	// done are the documents this pass is through with.
	done map[string]bool
}

func (s *sender) blocked() bool { return !s.all && s.o.held(s.l) > 0 }

// note keeps what went wrong, and says whether to go on.
func (s *sender) note(ctx context.Context, err error) bool {
	if err != nil && ctx.Err() == nil {
		s.err = err
	}
	return ctx.Err() == nil && !errors.As(err, &ofDB{})
}

// namespace looks at the due rows of one namespace and sends what is missing,
// together where it can. looked is false when there was nothing to look at.
func (o *outbox) namespace(ctx context.Context, ns string, due []store.MemoryOutboxRow, all bool) (looked bool, err error) {
	s := &sender{o: o, ns: ns, all: all, done: map[string]bool{}}
	first := map[string]bool{}
	var posted, pending []store.MemoryOutboxRow // the first row of each document
	var g *gitloomBackend
	for _, r := range due {
		if first[r.Path] {
			continue
		}
		b := o.backend(r.AgentID, r.Namespace)
		if b == nil {
			continue
		}
		g, first[r.Path] = b, true
		if r.Status == store.OutboxPosted {
			posted = append(posted, r)
		} else {
			pending = append(pending, r)
		}
	}
	if g == nil {
		return false, nil
	}
	s.l = o.laneOf(g, ns)
	if !o.bundle.Load() {
		return s.oneByOne(ctx, due), s.err
	}
	looked = len(posted) > 0 || !s.blocked()
	lost, ok := s.arrivals(ctx, posted)
	for ok && !s.blocked() {
		next, one := s.next(pending)
		if len(next) == 0 {
			break
		}
		ok = s.request(ctx, next, one)
	}
	for ok && len(lost) > 0 && !s.blocked() {
		n := s.lostLimit(lost)
		ok = s.send(ctx, lost[:n])
		lost = lost[n:]
	}
	for _, it := range lost { // no room for these before the next request
		if wait := s.o.held(s.l); wait > 0 && !all {
			s.l.after[it.due.Path] = s.o.now().Add(wait)
		}
	}
	return looked, s.err
}

// oneByOne sends what is left in the queue when nothing goes through it any
// more, as it was before documents were sent together.
func (s *sender) oneByOne(ctx context.Context, due []store.MemoryOutboxRow) (looked bool) {
	for _, r := range due {
		if ctx.Err() != nil {
			return looked
		}
		if s.done[r.Path] || r.Status == store.OutboxPending && s.blocked() {
			continue
		}
		g := s.o.backend(r.AgentID, r.Namespace)
		if g == nil {
			continue
		}
		s.done[r.Path], looked = true, true
		unlock := func() {}
		if r.Kind != rowLog {
			unlock = g.lockPath(r.Path)
		}
		it, err := s.o.document(ctx, g, s.l, r, s.all)
		if err == nil && it != nil {
			cctx, cancel := context.WithTimeout(ctx, 2*g.cfg.Timeout)
			_, err = s.o.post(cctx, g, r, it.rows)
			cancel()
		}
		unlock()
		if !s.note(ctx, err) {
			return looked
		}
	}
	return looked
}

// read is document with the path locked while it reads.
func (s *sender) read(ctx context.Context, r store.MemoryOutboxRow) (*item, error) {
	g := s.o.backend(r.AgentID, r.Namespace)
	if g == nil {
		return nil, nil
	}
	if r.Kind != rowLog {
		defer g.lockPath(r.Path)()
	}
	return s.o.document(ctx, g, s.l, r, s.all)
}

// arrivals looks for the documents that the store took, and returns those to be
// sent again.
func (s *sender) arrivals(ctx context.Context, posted []store.MemoryOutboxRow) (lost []*item, ok bool) {
	o, l := s.o, s.l
	misses := 0
	var later []row
	if !s.all {
		now := o.now()
		posted = slices.DeleteFunc(posted, func(r store.MemoryOutboxRow) bool {
			wait := l.after[r.Path].After(now)
			if wait {
				s.done[r.Path] = true
			} else {
				delete(l.after, r.Path)
			}
			return wait
		})
	}
	if len(posted) > maxLooks && !s.all {
		// The rest stays due, and what is new goes out in between.
		posted = posted[:maxLooks]
	}
	for _, r := range posted {
		s.done[r.Path] = true
		it, err := s.read(ctx, r)
		if !s.note(ctx, err) {
			return nil, false
		}
		if err != nil {
			if misses++; misses == maxMisses { // it is not this document
				o.holdOff(l)
				break
			}
			continue
		}
		misses = 0
		if it == nil {
			if wait := o.held(l); wait > 0 && !s.all {
				l.after[r.Path] = o.now().Add(wait)
			}
			continue
		}
		if it.lost > 0 && !l.seen.After(it.since) {
			// Nothing has arrived since it was sent, so the store is behind or
			// stuck, and has what it was sent. One document finds out when it
			// goes on; all of them would only be more to apply.
			if o.now().Before(l.probe) || s.blocked() {
				later = append(later, o.putOff(it, l.probe)...)
				continue
			}
			l.probe = o.now().Add(min(time.Hour, 5*time.Minute<<min(l.probes, 4)))
			l.probes++
			if !s.send(ctx, []*item{it}) {
				return nil, false
			}
			continue
		}
		lost = append(lost, it)
	}
	return lost, s.note(ctx, o.save(later))
}

// lostLimit is how many of the documents sent again may go together: fewer
// each time, as one of them may be why the others were lost.
func (s *sender) lostLimit(lost []*item) int {
	most := func(it *item) int {
		if it.single || s.l.out { // a removal of what was just read is not single
			return 1
		}
		if n := s.l.with[it.due.Path]; n > 0 {
			return max(1, n>>lostShift)
		}
		return max(1, maxBatch>>(lostShift*it.lost)) // sent before a restart
	}
	limit, size, n := most(lost[0]), lost[0].size, 1
	room := maxBatchBytes
	if lost[0].forget {
		room = maxForgetBytes
	}
	for n < len(lost) {
		limit, size = min(limit, most(lost[n])), size+lost[n].size
		if n+1 > limit || size > room || lost[n].forget != lost[0].forget {
			break
		}
		n++
	}
	return n
}

// next picks the documents for the next request: those with no trouble first,
// then the largest half of one that failed, then the bad ones. one says that
// only one of them may go, with the others to choose from after it.
func (s *sender) next(pending []store.MemoryOutboxRow) (next []store.MemoryOutboxRow, one bool) {
	groups := map[int][]store.MemoryOutboxRow{}
	var bad []store.MemoryOutboxRow
	for _, r := range pending {
		switch {
		case s.done[r.Path]:
		case s.l.bad[r.Path]:
			bad = append(bad, r)
		case s.l.out:
			groups[0] = append(groups[0], r)
		default:
			groups[s.l.group[r.Path]] = append(groups[s.l.group[r.Path]], r)
		}
	}
	if next = groups[0]; len(next) == 0 {
		for id := range groups {
			if len(groups[id]) > len(next) || len(groups[id]) == len(next) && next != nil && s.l.group[next[0].Path] > id {
				next = groups[id]
			}
		}
	}
	if len(next) == 0 {
		return bad, true
	}
	if !s.l.out {
		return next, false
	}
	// Any one of them, but not always the first few: those may be the bad ones.
	least := slices.MinFunc(next, func(a, b store.MemoryOutboxRow) int { return cmp.Compare(a.Attempts, b.Attempts) }).Attempts
	next = slices.DeleteFunc(next, func(r store.MemoryOutboxRow) bool { return r.Attempts > least })
	at := int(float64(len(next)) * math.Mod(0.5+0.618*float64(s.l.tried), 1))
	return append(slices.Clone(next[at:]), next[:at]...), true
}

// request reads documents until a request is full, and sends it.
func (s *sender) request(ctx context.Context, rows []store.MemoryOutboxRow, one bool) (ok bool) {
	var items []*item
	size, misses := 0, 0
	forgets := len(rows) > 0 && s.forgets(rows)
	for _, r := range rows {
		if !one && likelyForget(r) != forgets {
			continue // it goes with its like, in the next request
		}
		it, err := s.read(ctx, r)
		if !s.note(ctx, err) {
			return false
		}
		if err != nil {
			s.done[r.Path] = true
			if misses++; misses == maxMisses { // it is not this document
				s.o.holdOff(s.l)
				return true
			}
			continue
		}
		misses = 0
		if it == nil {
			s.done[r.Path] = true
			continue
		}
		if len(items) > 0 {
			most := maxBatchBytes
			if it.forget {
				most = maxForgetBytes
			}
			if it.single || it.forget != items[0].forget || size+it.size > most {
				break // it goes next
			}
		}
		items, size = append(items, it), size+it.size
		if one || it.single || len(items) == maxBatch {
			break
		}
	}
	return len(items) == 0 || s.send(ctx, items)
}

// forgets says whether the next request removes documents or writes them, as
// one cannot do both: by turns, when there are both. What was just said goes
// before removals, but not for ever.
func (s *sender) forgets(rows []store.MemoryOutboxRow) bool {
	first := likelyForget(rows[0])
	live := rows[0].Priority == 0 && !first && s.l.wrote < maxWrites
	if first == s.l.forgot && !live && slices.ContainsFunc(rows, func(r store.MemoryOutboxRow) bool { return likelyForget(r) != first }) {
		first = !first
	}
	s.l.forgot = first
	if s.l.wrote++; first {
		s.l.wrote = 0
	}
	return first
}

// likelyForget reports a row that removes a whole document, as far as that
// shows without reading the document.
func likelyForget(r store.MemoryOutboxRow) bool {
	v := readRows([]store.MemoryOutboxRow{r})
	return len(v) == 1 && !v[0].adds() && !strings.Contains(v[0].entry.ID, "#")
}

// send sends documents in one request, and in smaller ones where that fails.
func (s *sender) send(ctx context.Context, items []*item) (ok bool) {
	for _, it := range items {
		s.done[it.due.Path] = true
	}
	for todo := [][]*item{items}; len(todo) > 0; {
		if ctx.Err() != nil {
			return false
		}
		if s.blocked() {
			return true
		}
		next := todo[0]
		todo = todo[1:]
		more, err := s.try(ctx, next)
		if !s.note(ctx, err) {
			return false
		}
		if s.l.out {
			// Whatever is left is still due, and one of it is sent alone.
			for _, b := range append(more, todo...) {
				for _, it := range b {
					delete(s.done, it.due.Path)
				}
			}
			if len(next) > 1 {
				for _, it := range next {
					delete(s.done, it.due.Path)
				}
			}
			return true
		}
		todo = append(more, todo...)
	}
	return true
}

// hold locks the paths of documents and returns those that are still as they
// were read. KARMAX may have written one meanwhile, or queued another change to
// it; that one stays due. Everything else that writes holds one path at most,
// so taking them in order is safe.
func (o *outbox) hold(ns string, items []*item) (still []*item, release func(), err error) {
	g := items[0].g
	paths := pathsOf(items)
	slices.Sort(paths)
	var unlock []func()
	for _, p := range slices.Compact(paths) {
		unlock = append(unlock, g.lockPath(p))
	}
	release = func() {
		for _, u := range unlock {
			u()
		}
	}
	o.changed() // other processes write rows too
	rows, err := o.unsaved(ns)
	if err != nil {
		release()
		return nil, nil, ofDB{err}
	}
	free, later, err := o.unheld(going(rows), g.factsAt) // a removal that waits is not in it.rows
	if err == nil {
		later = slices.DeleteFunc(later, func(r row) bool { return r.Status != store.OutboxSettled })
		err = o.save(later) // dropped: the fact stays
	}
	if err != nil {
		release()
		return nil, nil, ofDB{err}
	}
	now := map[string][]string{}
	for _, r := range free {
		now[r.Path] = append(now[r.Path], r.ID)
	}
	return slices.DeleteFunc(slices.Clone(items), func(it *item) bool {
		ids := make([]string, len(it.rows))
		for i, r := range it.rows {
			ids[i] = r.ID
		}
		return g.written(it.due.Path) != it.seq || !slices.Equal(ids, now[it.due.Path])
	}), release, nil
}

// written is the number of KARMAX's own last write to a document, 0 for none
// that is still remembered.
func (g *gitloomBackend) written(path string) uint64 {
	w, _ := g.pendingFor(path)
	return w.seq
}

// try sends one request. more are the parts to send instead of it.
func (s *sender) try(ctx context.Context, items []*item) (more [][]*item, err error) {
	o, l := s.o, s.l
	items, release, err := o.hold(s.ns, items)
	if err != nil {
		return nil, err
	}
	defer release()
	if len(items) == 0 {
		return nil, nil
	}
	if len(items) == 1 {
		return nil, o.sendOne(ctx, l, items[0])
	}
	var before, after []row
	for _, it := range items {
		before = append(before, it.send...)
		after = append(after, o.accepted(it.send, it.due)...)
	}
	// Were KARMAX to stop before it hears the answer, it looks for the
	// documents first, and sends them again only if they do not arrive.
	if err := o.save(o.leaving(before)); err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 2*items[0].g.cfg.Timeout)
	defer cancel()
	err = request(cctx, items)
	half := func() [][]*item {
		l.split(pathsOf(items))
		return [][]*item{items[:len(items)/2], items[len(items)/2:]}
	}
	switch {
	case err == nil:
		o.posts = append(o.posts, o.now())
		o.failures = 0
		o.took(l, pathsOf(items))
		return nil, o.save(after)
	case unknown(err):
		o.posts = append(o.posts, o.now())
		l.sent = o.now()
		if o.proven(l) {
			l.split(pathsOf(items))
		} else {
			l.suspect = pathsOf(items)
		}
		l.out = true
		o.holdOff(l)
		if serr := o.save(o.failing(o.leaving(before), err)); serr != nil {
			return nil, serr
		}
		return nil, err
	case refusedForGood(err):
		if err := o.save(before); err != nil {
			return nil, err
		}
		// A refusal writes nothing, so the next try need not wait.
		i, ok := refusedPlace(err, len(items))
		if !ok {
			return half(), nil
		}
		l.split([]string{items[i].due.Path})
		return [][]*item{slices.Delete(slices.Clone(items), i, i+1), {items[i]}}, nil
	}
	o.failures++
	before = o.failing(before, err)
	if statusOf(err) < 500 {
		l.out = true
		o.holdOff(l)
	} else if o.proven(l) && l.run < maxRun {
		l.run++
		more = half()
	} else {
		l.out, l.tried, l.suspect = true, 0, pathsOf(items)
	}
	if serr := o.save(before); serr != nil {
		return nil, serr
	}
	return more, err
}

// proven reports that the store took a request not long ago.
func (o *outbox) proven(l *lane) bool {
	return !l.out && !l.took.IsZero() && o.now().Sub(l.took) < provenFor+2*o.pace
}

// failing are rows that did not go, still due when they were.
func (o *outbox) failing(rows []row, cause error) []row {
	rows = slices.Clone(rows)
	for i := range rows {
		r := &rows[i]
		r.Failing = cmp.Or(r.Failing, o.now().UnixMilli())
		if _, ok := left(*r); !ok {
			r.Reason = clipText(cause.Error(), 300)
		}
	}
	return rows
}

// leftMark starts the reason of a row that is not known to have been accepted
// and may have been: its request was on its way.
const leftMark = "sent, with no answer yet, at "

// leaving are rows as they are while their request is on its way.
func (o *outbox) leaving(rows []row) []row {
	now := o.now()
	rows = slices.Clone(rows)
	for i := range rows {
		r := &rows[i]
		if r.Status == store.OutboxPosted {
			r.NextAt = now.Add(tries(2)).UnixMilli()
			continue
		}
		r.Reason, r.NextAt = leftMark+strconv.FormatInt(now.UnixMilli(), 10), now.Add(tries(1)).UnixMilli()
	}
	return rows
}

// left is when a row went out with no answer.
func left(r row) (at time.Time, ok bool) {
	text, ok := strings.CutPrefix(r.Reason, leftMark)
	if !ok || r.Status != store.OutboxPending {
		return at, false
	}
	ms, err := strconv.ParseInt(text, 10, 64)
	return time.UnixMilli(ms), err == nil
}

// ready is a document that has to be sent, with rows folded onto the store's
// copy of it. raw and err are what the store just answered for it.
func (o *outbox) ready(g *gitloomBackend, l *lane, due store.MemoryOutboxRow, rows []row, raw *gitloom.StoredMemory, err error) *item {
	it := &item{g: g, due: due, rows: rows, send: chosen(rows, due), single: true}
	now := o.now().UnixMilli()
	for _, r := range rows {
		if r.Status == store.OutboxPosted && r.Attempts > 1 && r.NextAt <= now {
			it.lost = max(it.lost, r.Attempts-1)
			if at := sentAt(r); at.After(it.since) {
				it.since = at
			}
		}
	}
	it.seq = g.written(due.Path)
	if due.Alone != together {
		return it
	}
	base, err := g.knownFrom(due.Path, raw, err)
	if err != nil {
		if !isAbsent(err) {
			return it
		}
		base = nil
	}
	it.m, it.occurred = foldRows(base, due.Path, it.send, g.loc)
	if strings.TrimSpace(it.m.Content) == "" {
		// GitLoom drops a whole forget over one path it does not hold.
		it.forget, it.size = true, len(due.Path)+1
		it.single = raw == nil || strings.Contains(due.Path, ",")
		return it
	}
	text, merr := json.Marshal(it.m)
	it.size = len(text) + 1
	it.single = merr != nil || it.size > maxBatchBytes
	return it
}

// chosen are the rows of a document that go together.
func chosen(rows []row, due store.MemoryOutboxRow) []row {
	return slices.DeleteFunc(slices.Clone(rows), func(r row) bool {
		if r.Status == store.OutboxPosted {
			return false
		}
		if due.Alone != together {
			// Refused together, so each is tried on its own, over what GitLoom took.
			return r.ID != due.ID
		}
		return r.Alone != together
	})
}

// putOff are the rows of a document that was sent and not seen, to be looked at
// again when the store is next tried: reading them all sooner finds nothing.
func (o *outbox) putOff(it *item, probe time.Time) (later []row) {
	now := o.now()
	for _, r := range it.rows {
		if r.Status == store.OutboxPosted && r.NextAt <= now.UnixMilli() {
			r.NextAt = probe.UnixMilli()
			later = append(later, r)
		}
	}
	return later
}

// request sends the documents of one batch.
func request(ctx context.Context, items []*item) error {
	g := items[0].g
	if !items[0].forget {
		docs := make([]datedMemory, len(items))
		for i, it := range items {
			docs[i] = datedMemory{it.m, it.occurred, hasEdit(it.send)}
		}
		return g.putAll(ctx, docs)
	}
	paths := make([]string, len(items))
	for i, it := range items {
		paths[i] = it.due.Path
	}
	err := g.client.Forget(ctx, paths, &gitloom.WriteOptions{Namespace: g.cfg.Namespace})
	if err != nil && !isAbsent(err) {
		return err
	}
	for _, p := range paths {
		g.forgotten(p, nil, "", p)
	}
	return nil
}

// sendOne sends one document by itself. Its path is locked.
func (o *outbox) sendOne(ctx context.Context, l *lane, it *item) error {
	cctx, cancel := context.WithTimeout(ctx, 2*it.g.cfg.Timeout)
	defer cancel()
	wrote, err := o.post(cctx, it.g, it.due, it.rows)
	path := it.due.Path
	switch {
	case err == nil && wrote:
		o.took(l, []string{path})
	case err == nil:
		// Refused, and set aside or changed.
		l.run = 0
		delete(l.group, path)
	case unknown(err):
		l.sent, l.out = o.now(), true
		o.holdOff(l)
	case statusOf(err) >= 500 && o.proven(l):
		l.bad[path] = true
		delete(l.group, path)
		if l.run++; l.run >= maxRun {
			l.out, l.tried = true, 0
		}
	case statusOf(err) >= 500:
		l.out = true
		if l.tried++; l.tried >= maxProbes {
			o.holdOff(l)
		}
	case !errors.As(err, &ofDB{}):
		l.out = true
		o.holdOff(l)
	}
	return err
}

// took notes that the store took these documents, and so is up.
func (o *outbox) took(l *lane, paths []string) {
	if l.fails > 0 {
		// It was an outage, and it is over.
		if err := o.db.ReleaseMemoryOutbox(o.now().UnixMilli()); err != nil {
			o.log.Warn("memory: outbox", zap.Error(err))
		}
		o.changed()
	}
	if len(l.suspect) > 1 {
		l.split(l.suspect)
	}
	l.sent, l.took, l.hold = o.now(), o.now(), time.Time{}
	l.out, l.tried, l.run, l.fails, l.suspect = false, 0, 0, 0, nil
	for _, p := range paths {
		l.with[p] = len(paths)
		delete(l.group, p)
		delete(l.bad, p)
	}
}

// holdOff waits longer after each failure in a row, ten minutes at most.
func (o *outbox) holdOff(l *lane) {
	l.fails++
	l.hold = o.now().Add(min(10*time.Minute, time.Minute<<min(l.fails-1, 4)))
}

// unknown reports a request that may have arrived although it failed.
func unknown(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.As(err, &ne) && ne.Timeout()
}

var memoryNumber = regexp.MustCompile(`^memory (\d+)\b`)

// refusedPlace is the document of a request that GitLoom's refusal names, which it
// does by its place.
func refusedPlace(err error, n int) (int, bool) {
	var api *gitloom.APIError
	if !errors.As(err, &api) {
		return 0, false
	}
	m := memoryNumber.FindStringSubmatch(api.Message)
	if m == nil {
		return 0, false
	}
	i, err := strconv.Atoi(m[1])
	return i, err == nil && i < n
}

// tellFault tells the operator that the store does not take writes, once until
// everything that failed has gone, over restarts too.
func (o *outbox) tellFault(err error) {
	status := statusOf(err)
	if status < 500 {
		return
	}
	why := fmt.Sprintf("GitLoom answers with an error (%d)", status)
	if text := strings.ToLower(err.Error()); status == http.StatusInsufficientStorage || strings.Contains(text, "no space left") || strings.Contains(text, "disk is full") {
		why = "GitLoom's disk is full"
	}
	o.tellTrouble(troubleDown, why)
}

// The troubles the operator is told of, each once until nothing fails: a store
// that takes nothing (down: no write arrives, or it answers with errors), and
// one write that does not arrive while others do (stuck). They are two
// troubles, and knowing of one is not knowing of the other: a write stuck for
// a day said nothing about the outage that came after it.
const (
	troubleDown  = "down"
	troubleStuck = "stuck"
)

// tellTrouble tells the operator of a trouble, once until everything that failed has
// gone, over restarts too.
func (o *outbox) tellTrouble(trouble, why string) {
	if o.notify == nil || o.wasTold(trouble) {
		return
	}
	n, _, _, _, err := o.db.MemoryOutboxCounts()
	if err != nil {
		return
	}
	if o.told == nil {
		o.told = map[string]bool{}
	}
	o.told[trouble] = true
	if err := o.db.KVSet(outboxKV, toldKey, strings.Join(slices.Sorted(maps.Keys(o.told)), ","), 0); err != nil {
		o.log.Warn("memory: could not note that the operator was told", zap.Error(err))
	}
	o.notify("Memories are waiting to be saved", fmt.Sprintf("%s. %d changes to memory are kept on this machine and go out once it takes them again.", why, n))
}

// tellQuarantine tells the operator, once a day, that GitLoom changes what it
// is given.
func (o *outbox) tellQuarantine() {
	if o.notify == nil {
		return
	}
	if _, told, err := o.db.KVGet(outboxKV, changedKey); err != nil || told {
		return
	}
	if err := o.db.KVSet(outboxKV, changedKey, "1", 24*time.Hour); err != nil {
		o.log.Warn("memory: could not note that the operator was told", zap.Error(err))
	}
	o.notify("A memory was not saved as it should be", "GitLoom does not keep the tags or the end it was sent for at least one memory. It is set aside on this machine and not counted as saved.")
}

// wasTold reports that the operator knows of this trouble going on; "" asks
// for any.
func (o *outbox) wasTold(trouble string) bool {
	if !o.toldRead {
		v, told, err := o.db.KVGet(outboxKV, toldKey)
		if err != nil {
			return o.knows(trouble)
		}
		if o.told == nil {
			o.told = map[string]bool{}
		}
		if told {
			for _, t := range strings.Split(v, ",") {
				switch t {
				case troubleDown, troubleStuck:
					o.told[t] = true
				default:
					// Written before troubles were told apart: the text told.
					if strings.Contains(v, "though others do") {
						o.told[troubleStuck] = true
					} else {
						o.told[troubleDown] = true
					}
				}
			}
		}
		o.toldRead = true
	}
	return o.knows(trouble)
}

func (o *outbox) knows(trouble string) bool {
	if trouble == "" {
		return len(o.told) > 0
	}
	return o.told[trouble]
}

// tellAgain has the next trouble told, once nothing is failing any more.
func (o *outbox) tellAgain() {
	if o.notify == nil || !o.wasTold("") {
		return
	}
	if err := o.db.KVDelete(outboxKV, toldKey); err != nil {
		return
	}
	o.told = nil
}

// outboxPace is KARMAX_MEMORY_OUTBOX_PACE.
func outboxPace() time.Duration { return switches.Duration(outboxPaceEnv) }
