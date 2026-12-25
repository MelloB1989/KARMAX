package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// So a request that fails is made smaller until the bad document is by itself.

const (
	// maxBatch and maxBatchBytes bound one request. GitLoom takes 500
	// memories and 256 KiB, and the job it queues for them is a little longer
	// than the request.
	maxBatch      = 500
	maxBatchBytes = 200 << 10
	// maxForgetBytes bounds the paths of one forget, which go in its URL.
	maxForgetBytes = 4000
	// lostShift is how much smaller a request gets each time its documents
	// were accepted and never seen: an eighth.
	lostShift = 3
	// maxSolo is how many documents may fail by themselves before it is the
	// store that fails and not they.
	maxSolo = 8
	// maxMisses is how many reads in a row may fail before a pass gives up.
	maxMisses = 3

	outboxPaceEnv = "KARMAX_MEMORY_OUTBOX_PACE"
	outboxKV      = "memory-outbox"
	toldKey       = "told"
)

// lane is what the sender knows of one GitLoom namespace. It is kept in memory
// only: after a restart it starts with a whole request, sent at once.
type lane struct {
	last time.Time // the last request that the store took, or may have
	// hold is when the store is tried again after fails failures in a row.
	hold  time.Time
	fails int
	size  int             // the most documents a request may hold, 0 for maxBatch
	solo  map[string]bool // documents that failed by themselves, and are sent so
	seen  time.Time       // when a write was last seen to have arrived
	// probe is when a store that shows nothing of what it took is next sent one
	// document again, after probes of them in a row.
	probe  time.Time
	probes int
}

// arrived notes that a write was seen in the store.
func (l *lane) arrived(now time.Time) { l.seen, l.probe, l.probes = now, time.Time{}, 0 }

// limit is the most documents for the next request.
func (l *lane) limit() int { return cmp.Or(l.size, maxBatch) }

// item is one document ready to be sent. Its path stays locked until done.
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
	done   func()
}

// batch is one request in the making, all writes or all forgets.
type batch struct {
	items []*item
	size  int
}

func (b *batch) most() int {
	if b.items[0].forget {
		return maxForgetBytes
	}
	return maxBatchBytes
}

func release(items []*item) {
	for _, it := range items {
		it.done()
	}
}

// laneOf is the lane of a backend's namespace. Two of KARMAX's own namespaces
// can be one at GitLoom, and then they share it.
func (o *outbox) laneOf(g *gitloomBackend, local string) *lane {
	l := o.lanes[g.cfg.Namespace]
	if l == nil {
		l = &lane{solo: map[string]bool{}}
		o.lanes[g.cfg.Namespace] = l
	}
	o.byLocal[local] = l
	return l
}

// held is how long until the next request to a namespace may go.
func (o *outbox) held(l *lane) time.Duration {
	now := o.now()
	wait := o.wait(now)
	if l != nil {
		wait = max(wait, l.hold.Sub(now))
		if !l.last.IsZero() {
			wait = max(wait, l.last.Add(o.pace).Sub(now))
		}
	}
	return max(wait, 0)
}

// namespace looks at the due rows of one namespace and sends what is missing,
// together where it can. looked is false when there was nothing to look at.
func (o *outbox) namespace(ctx context.Context, ns string, due []store.MemoryOutboxRow, all bool) (looked bool, err error) {
	var waiting []*batch // in the order of their first documents
	defer func() {
		for _, b := range waiting {
			release(b.items)
		}
	}()
	var l *lane
	blocked := func() bool { return !all && o.held(l) > 0 }
	// note keeps the last thing that went wrong, and says whether to go on.
	note := func(e error) bool {
		if e != nil && ctx.Err() == nil {
			err = e
		}
		return ctx.Err() == nil && !errors.As(e, &ofDB{})
	}
	flush := func(b *batch) bool {
		waiting = slices.DeleteFunc(waiting, func(w *batch) bool { return w == b })
		defer release(b.items)
		if blocked() {
			return true
		}
		_, e := o.sendBatch(ctx, ns, l, b.items, all)
		return note(e)
	}
	seen := map[string]bool{}
	misses := 0
	var later []row
	defer func() {
		if serr := o.save(later); serr != nil && err == nil {
			err = serr
		}
	}()
	for _, r := range due {
		if ctx.Err() != nil {
			return looked, err
		}
		if seen[r.Path] {
			continue
		}
		g := o.backend(r.AgentID, r.Namespace)
		if g == nil {
			continue
		}
		l = o.laneOf(g, ns)
		if r.Status == store.OutboxPending && blocked() {
			continue
		}
		seen[r.Path], looked = true, true
		it, derr := o.document(ctx, g, l, r, all)
		if !note(derr) {
			return looked, err
		}
		if derr != nil {
			if misses++; misses == maxMisses { // it is not this document
				o.holdOff(l)
				break
			}
			continue
		}
		misses = 0
		if it == nil {
			continue
		}
		if it.single {
			// What came before it goes first.
			for _, b := range slices.Clone(waiting) {
				if !flush(b) {
					it.done()
					return looked, err
				}
			}
			ok := true
			if !blocked() {
				_, e := o.sendOne(ctx, l, it)
				ok = note(e)
			}
			it.done()
			if !ok {
				return looked, err
			}
			continue
		}
		most := l.limit()
		if it.lost > 0 {
			most = min(most, max(1, maxBatch>>(lostShift*it.lost)))
			if it.forget {
				most = 1
			}
			if !l.seen.After(it.since) {
				// Nothing has arrived since it was sent, so the store is behind
				// or stuck, and has what it was sent. One document finds out
				// when it goes on; all of them would only be more to apply.
				if o.now().Before(l.probe) {
					later = append(later, o.putOff(it, l.probe)...)
					it.done()
					continue
				}
				l.probe = o.now().Add(min(time.Hour, 5*time.Minute<<min(l.probes, 4)))
				l.probes++
				most = 1
			}
		}
		var b *batch
		for _, w := range waiting {
			if first := w.items[0]; first.forget == it.forget && (first.lost > 0) == (it.lost > 0) {
				b = w
			}
		}
		if b != nil && (len(b.items)+1 > most || b.size+it.size > b.most()) {
			if !flush(b) {
				it.done()
				return looked, err
			}
			b = nil
			if blocked() {
				it.done()
				continue
			}
		}
		if b == nil {
			b = &batch{}
			waiting = append(waiting, b)
		}
		b.items, b.size = append(b.items, it), b.size+it.size
	}
	for _, b := range slices.Clone(waiting) {
		if !flush(b) {
			break
		}
	}
	return looked, err
}

// ready is a document that has to be sent, with rows folded onto the store's
// copy of it. raw and err are what the store just answered for it.
func (o *outbox) ready(g *gitloomBackend, l *lane, due store.MemoryOutboxRow, rows []row, raw *gitloom.StoredMemory, err error) *item {
	it := &item{g: g, due: due, rows: rows, send: chosen(rows, due), single: true}
	now := o.now().UnixMilli()
	for _, r := range rows {
		if r.Status == store.OutboxPosted && r.Attempts > 1 && r.NextAt <= now {
			it.lost = max(it.lost, r.Attempts-1)
			if at := time.UnixMilli(r.NextAt).Add(-tries(r.Attempts)); at.After(it.since) {
				it.since = at
			}
		}
	}
	if due.Alone != together || l.solo[due.Path] {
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

// unchanged are the items whose rows are still the ones they were made from:
// another change may have been queued, or one settled, while the others were
// read. One that changed stays due.
func (o *outbox) unchanged(ns string, items []*item) ([]*item, error) {
	o.changed() // other processes write rows too
	rows, err := o.unsaved(ns)
	if err != nil {
		return nil, ofDB{err}
	}
	now := map[string][]string{}
	for _, r := range going(rows) {
		now[r.Path] = append(now[r.Path], r.ID)
	}
	return slices.DeleteFunc(slices.Clone(items), func(it *item) bool {
		ids := make([]string, len(it.rows))
		for i, r := range it.rows {
			ids[i] = r.ID
		}
		return !slices.Equal(ids, now[it.due.Path])
	}), nil
}

// sendBatch sends documents in one request, and in smaller ones when the store
// refuses it. wrote reports that the store took something.
func (o *outbox) sendBatch(ctx context.Context, ns string, l *lane, items []*item, all bool) (wrote bool, err error) {
	if items, err = o.unchanged(ns, items); err != nil || len(items) == 0 {
		return false, err
	}
	if len(items) == 1 {
		return o.sendOne(ctx, l, items[0])
	}
	// Noted before it is sent: were KARMAX to stop in between, it looks for
	// the documents first, and sends them again only if they never arrive.
	var before, after []row
	for _, it := range items {
		before = append(before, it.send...)
		after = append(after, o.accepted(it.send, it.due)...)
	}
	if err := o.save(after); err != nil {
		return false, err
	}
	cctx, cancel := context.WithTimeout(ctx, 2*items[0].g.cfg.Timeout)
	defer cancel()
	err = request(cctx, items)
	switch {
	case err == nil:
		o.posts = append(o.posts, o.now())
		o.took(l)
		return true, o.recovered()
	case unknown(err):
		// It may have arrived, so it stays as noted.
		o.posts = append(o.posts, o.now())
		l.last = o.now()
		o.holdOff(l)
		return true, err
	case refusedForGood(err):
		if err := o.save(before); err != nil {
			return false, err
		}
		if i, ok := refusedPlace(err, len(items)); ok {
			rest := slices.Delete(slices.Clone(items), i, i+1)
			if wrote, err = o.sendBatch(ctx, ns, l, rest, all); err != nil || wrote && !all {
				return wrote, err
			}
			more, err := o.sendBatch(ctx, ns, l, items[i:i+1], all)
			return wrote || more, err
		}
		// A refusal writes nothing, so the next try need not wait.
		half := len(items) / 2
		if wrote, err = o.sendBatch(ctx, ns, l, items[:half], all); err != nil || wrote && !all {
			return wrote, err
		}
		more, err := o.sendBatch(ctx, ns, l, items[half:], all)
		return wrote || more, err
	}
	if statusOf(err) >= 500 {
		l.size = max(1, len(items)/2)
	}
	o.holdOff(l)
	now := o.now().UnixMilli()
	for i := range before {
		r := &before[i]
		r.NextAt, r.Reason, r.Failing = l.hold.UnixMilli(), clipText(err.Error(), 300), cmp.Or(r.Failing, now)
	}
	o.failures++
	if serr := o.save(before); serr != nil {
		return false, serr
	}
	return false, err
}

// request sends the documents of one batch.
func request(ctx context.Context, items []*item) error {
	g := items[0].g
	if !items[0].forget {
		docs := make([]datedMemory, len(items))
		for i, it := range items {
			docs[i] = datedMemory{it.m, it.occurred}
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

// sendOne sends one document by itself. wrote is as in sendBatch.
func (o *outbox) sendOne(ctx context.Context, l *lane, it *item) (wrote bool, err error) {
	cctx, cancel := context.WithTimeout(ctx, 2*it.g.cfg.Timeout)
	defer cancel()
	wrote, err = o.post(cctx, it.g, it.due, it.rows)
	path := it.due.Path
	switch {
	case err == nil && !wrote:
		// Refused, and set aside or changed.
	case err == nil:
		delete(l.solo, path)
		o.took(l)
	case unknown(err):
		l.last = o.now()
		o.holdOff(l)
	case statusOf(err) >= 500 && l.solo[path] && l.fails == 0:
		// The store took others since it failed, so this says nothing of them.
		if at := o.now().Add(time.Minute); at.After(l.hold) {
			l.hold = at
		}
	case statusOf(err) >= 500:
		if len(l.solo) >= maxSolo {
			clear(l.solo)
		}
		l.solo[path] = true
		o.holdOff(l)
	case !errors.As(err, &ofDB{}):
		o.holdOff(l)
	}
	return wrote, err
}

// took notes that the store takes writes.
func (o *outbox) took(l *lane) {
	l.last, l.hold, l.fails, l.size = o.now(), time.Time{}, 0, 0
}

// holdOff waits longer after each failure in a row, ten minutes at most.
func (o *outbox) holdOff(l *lane) {
	l.fails++
	l.hold = o.now().Add(min(10*time.Minute, time.Minute<<min(l.fails-1, 4)))
}

// recovered makes the waiting rows due after an outage.
func (o *outbox) recovered() error {
	if o.failures > 1 {
		if err := o.db.ReleaseMemoryOutbox(o.now().UnixMilli()); err != nil {
			o.log.Warn("memory: outbox", zap.Error(err))
		}
		o.changed()
	}
	o.failures = 0
	return nil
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
	o.tellOnce(why)
}

func (o *outbox) tellOnce(why string) {
	if o.notify == nil || o.wasTold() {
		return
	}
	n, _, _, _, err := o.db.MemoryOutboxCounts()
	if err != nil {
		return
	}
	o.told = true
	if err := o.db.KVSet(outboxKV, toldKey, why, 0); err != nil {
		o.log.Warn("memory: could not note that the operator was told", zap.Error(err))
	}
	o.notify("Memories are waiting to be saved", fmt.Sprintf("%s. %d changes to memory are kept on this machine and go out once it takes them again.", why, n))
}

// wasTold reports that the operator knows of the trouble going on.
func (o *outbox) wasTold() bool {
	if !o.toldRead {
		_, told, err := o.db.KVGet(outboxKV, toldKey)
		if err != nil {
			return o.told
		}
		o.told, o.toldRead = o.told || told, true
	}
	return o.told
}

// tellAgain has the next trouble told, once nothing is failing any more.
func (o *outbox) tellAgain() {
	if o.notify == nil || !o.wasTold() {
		return
	}
	if err := o.db.KVDelete(outboxKV, toldKey); err != nil {
		return
	}
	o.told = false
}

// outboxPace is KARMAX_MEMORY_OUTBOX_PACE.
func outboxPace() time.Duration { return switches.Duration(outboxPaceEnv) }
