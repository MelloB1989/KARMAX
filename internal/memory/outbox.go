package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The outbox: memory writes that survive GitLoom being down, slow or wrong.
//
// GitLoom answers a write with "accepted" and applies it later, and a write
// it then fails to apply is gone without a word: 414 were, before anyone
// looked. So a write is kept here first, and is only called saved once an
// exact read of the document shows it.
//
// A row is one change to one fact: the facts it removes (was) and the fact it
// adds, if any. It never holds a document. The sender folds every unsaved row
// of a document onto the newest copy at the moment it posts, so a post cannot
// carry an old copy over newer facts, and posting a row twice changes nothing.
//
// Until a row is saved, everything KARMAX reads or builds on sees it: see over
// (documents) and overlay (search results). A row GitLoom refuses for good is
// kept and still read, or a fact would be lost after the caller was told that
// it is kept; it is only never sent, nor built on, again.
//
// Several processes may queue into one database, and any of them may send.

const (
	// postsAMinute is GitLoom's share for KARMAX: it applies about four writes
	// a minute, one at a time.
	postsAMinute = 2
	// keepDone is how long a finished row stays, to answer "did it land".
	keepDone  = 7 * 24 * time.Hour
	stuckTime = time.Hour
	// stuckRow is how long one write may be lost again and again while others
	// arrive.
	stuckRow = 24 * time.Hour
	dueBatch = 1000 // of one namespace
	// aloneAfter is how many times a document is refused with a fault of the
	// store before its rows are sent one by one, to find the one it chokes on.
	aloneAfter = 3
	// flushTries is how many passes in a row a flush may get nowhere.
	flushTries = 3
)

// How a row is sent.
const (
	together   = 0
	alone      = 1 // refused with others, so tried by itself
	aloneFails = 2 // failed by itself too, and stays by itself
)

const (
	rowFact = "fact"
	// rowWhole replaces the whole text of a document.
	rowWhole = "whole"
	// rowLog is a loop's line that has not been given a part of its log yet.
	rowLog = "log"
	// rowPart is a fact in a later part of a document that is full.
	rowPart = "part"
	// rowAnswer is the whole of a document that holds one value of a question,
	// with everything the store keeps beside its text. See facts.go.
	rowAnswer = "answer"
)

// ofDB is a failure of KARMAX's own database, such as a full disk: nothing the
// sender does can be recorded, so it stops.
type ofDB struct{ error }

func (e ofDB) Unwrap() error { return e.error }

// outboxID starts the handle of a memory that is not in the store yet.
const outboxID = "mo_"

// OutboxFromEnv is KARMAX_MEMORY_OUTBOX.
func OutboxFromEnv() bool { return switches.On("KARMAX_MEMORY_OUTBOX") }

// OutboxStatus is the condition of memory writes. StuckSince is when the
// oldest failure still going on began, zero for none; an hour is a fault.
type OutboxStatus struct {
	On          bool      `json:"on"`
	Unsaved     int       `json:"unsaved"`
	StuckSince  time.Time `json:"stuck_since,omitzero"`
	Quarantined int       `json:"quarantined"`
	// Ended counts the writes of the last days that were over before they were
	// sent, and so were not.
	Ended int `json:"ended,omitempty"`
	// Quarantine names the first few refused writes and why, without their text.
	Quarantine []string `json:"quarantine,omitempty"`
}

type outbox struct {
	db      *store.Store
	log     *zap.Logger
	backend func(agentID, namespace string) *gitloomBackend
	now     func() time.Time
	wake    chan struct{}
	// accept is the switch. Off, rows left from when it was on still go out.
	accept bool
	// bundle has documents sent together and paced. It is set while writes go
	// through the queue; one that is only being emptied goes one by one.
	bundle atomic.Bool
	// pace is the least time between two requests to one namespace.
	pace time.Duration
	// notify tells the operator, when set.
	notify func(title, body string)

	step sync.Mutex // one step at a time; guards what follows, up to seq
	// waiting is held while the rows that wait are read and written back.
	waiting  sync.Mutex
	lanes    map[string]*lane // by GitLoom's name for the namespace
	byLocal  map[string]*lane // by KARMAX's own
	told     map[string]bool  // the troubles going on that the operator knows of: see tellTrouble
	toldRead bool             // told is what the database says too
	trouble  string           // what was last told to be wrong
	posts    []time.Time
	failures int
	toldAt   time.Time
	pruned   time.Time

	seq atomic.Int64
	// some is false when no row is unsaved, so that a read need not ask.
	some atomic.Bool

	// cache is each namespace's unsaved rows by document.
	cmu   sync.Mutex
	cache map[string]map[string][]row
	epoch int
}

// queueing is the outbox when new writes go through it.
func (g *gitloomBackend) queueing() *outbox {
	if g == nil || g.out == nil || !g.out.accept {
		return nil
	}
	return g.out
}

// outboxed is the outbox when anything is, or may be, in it.
func (g *gitloomBackend) outboxed() *outbox {
	if g == nil || g.out == nil || !g.out.accept && !g.out.some.Load() {
		return nil
	}
	return g.out
}

// row is a stored row, read.
type row struct {
	store.MemoryOutboxRow
	entry MemoryEntry // no Content when the row only removes
	was   []string
}

// adds is false for a fact that is over: it only removes.
// correctsGone reports a correction that knows nothing of the note it
// corrects but its words (it was queued before NoteAt was kept): where the
// store no longer has that note, or has it ended, the correction cannot be
// that note, and is not written as a new one of today: see endWithNote.
func (r row) correctsGone() bool {
	return r.entry.Role == roleEdit && len(r.was) > 0 && r.adds() && r.entry.NoteAt.IsZero()
}

// endWithNote has a correction end when the note it corrects did (ends; long
// ago where that is not known): ended is ended, and it takes the note's words
// and its own from what is left.
func (r *row) endWithNote(ends time.Time) {
	if !endsExactly() {
		return
	}
	if !hasEnded(ends) {
		ends = time.Unix(0, 0)
	}
	r.entry.ExpiresAt = &ends
}

func (r row) adds() bool { return strings.TrimSpace(r.entry.Content) != "" && !r.entry.over() }

// takes are the facts a row removes from a document last told of at told: with
// was, for a fact that is over, the same words, unless they were told since.
func (r row) takes(told time.Time) []string {
	if !r.entry.over() || EventTime(r.entry).Before(told) {
		return r.was
	}
	return append(slices.Clone(r.was), textsOf(r.body())...)
}

// body is the fact as it is written into the document.
func (r row) body() string { return strings.TrimSpace(prefixRe.ReplaceAllString(r.entry.Content, "")) }

// added are the facts a row puts in the document: usually its body, but a
// body with sections is several.
func (r row) added() []string {
	if !r.adds() {
		return nil
	}
	return textsOf(r.body())
}

// emptied is a finished row without its words: was becomes the hashes of the
// facts it added, by which its handle still finds them in the store.
func (r row) emptied() row {
	old, _ := json.Marshal(hashedFacts(r.added()))
	r.Entry, r.Old = store.DoneEntry(r.Entry), string(old)
	return r
}

// empty reports a finished row that has no words any more.
func (r row) empty() bool {
	switch r.Status {
	case store.OutboxSaved, store.OutboxSettled, store.OutboxEnded:
		return r.entry.Content == ""
	}
	return false
}

func readRows(in []store.MemoryOutboxRow) []row {
	out := make([]row, 0, len(in))
	for _, r := range in {
		v := row{MemoryOutboxRow: r}
		if json.Unmarshal([]byte(r.Entry), &v.entry) == nil && json.Unmarshal([]byte(r.Old), &v.was) == nil {
			out = append(out, v)
		}
	}
	return out
}

func newOutbox(db *store.Store, log *zap.Logger, accept bool, backend func(agentID, namespace string) *gitloomBackend) (*outbox, error) {
	o := &outbox{db: db, log: log, backend: backend, accept: accept, now: time.Now, wake: make(chan struct{}, 1), cache: map[string]map[string][]row{},
		pace: outboxPace(), lanes: map[string]*lane{}, byLocal: map[string]*lane{}}
	o.bundle.Store(accept)
	unsaved, refused, _, _, err := db.MemoryOutboxCounts()
	o.some.Store(unsaved+refused > 0 || err != nil)
	return o, err
}

// from is where a row's fact came from, as saidWithin asks for it.
func (r row) from() Source {
	s := r.entry.Source
	s.whole = r.entry.Whole
	return s
}

// queue keeps one change until the store shows it. was are the facts it
// removes; an entry without content only removes.
func (o *outbox) queue(namespace, agentID, kind, path string, e MemoryEntry, was []string, hist *store.MemoryHistoryRow) (string, error) {
	return o.queueWith(namespace, agentID, kind, path, e, was, hist, nil)
}

func (o *outbox) queueWith(namespace, agentID, kind, path string, e MemoryEntry, was []string, hist *store.MemoryHistoryRow, with *store.NoteChange) (string, error) {
	r, moot, err := o.row(namespace, agentID, kind, path, e, was)
	if err != nil {
		return "", err
	}
	later := readRows([]store.MemoryOutboxRow{r})[0]
	var src []store.MemorySourceRow
	if later.adds() {
		src = sourceRows(namespace, path, later.body(), later.entry.Source, o.now())
	}
	err = o.db.AddMemoryOutbox(r, moot, src, hist, with)
	o.some.Store(true)
	if err != nil {
		o.changed()
		return "", err
	}
	o.add(later, moot)
	if len(was) > 0 && later.adds() {
		if err := o.db.FollowMovedFacts(path, factHashes(was), factHashes(later.added())); err != nil {
			o.log.Warn("memory: an old handle of a moved fact does not follow its correction", zap.Error(err))
		}
	}
	if len(moot) > 0 && later.adds() {
		if err := o.waitFor(namespace, moot, r.ID); err != nil {
			o.log.Warn("memory: a removal may not wait for what now takes its place", zap.Error(err))
		}
	}
	o.wakeUp()
	return r.ID, nil
}

// waitFor has the removals that wait for one of the rows id makes moot wait
// for id instead: it brings their fact now (see waits). Only a row that adds
// does: a removal that makes their fact moot leaves them to be dropped.
func (o *outbox) waitFor(namespace string, moot []string, id string) error {
	rows, err := o.unsaved(namespace)
	if err != nil {
		return err
	}
	var redo []row
	for _, u := range rows {
		if u.entry.After == "" || !slices.Contains(moot, u.entry.After) {
			continue
		}
		u.entry.After = id
		entry, err := json.Marshal(u.entry)
		if err != nil {
			return err
		}
		u.Entry = string(entry)
		redo = append(redo, u)
	}
	return o.save(redo)
}

// queuedNow tells the sender and the readers that something was queued.
func (o *outbox) queuedNow() {
	o.some.Store(true)
	o.changed()
	o.wakeUp()
}

func (o *outbox) wakeUp() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// row is a change as it is queued, and the unsaved rows it makes moot.
func (o *outbox) row(namespace, agentID, kind, path string, e MemoryEntry, was []string) (r store.MemoryOutboxRow, moot []string, err error) {
	now := o.now()
	// Increasing even within one nanosecond, as rows apply in this order.
	seq := o.seq.Add(1)
	if t := now.UnixNano(); t > seq {
		o.seq.CompareAndSwap(seq, t)
		seq = max(t, o.seq.Load())
	}
	unsaved, err := o.unsavedOf(namespace, path)
	if err != nil {
		return r, nil, err
	}
	later := row{entry: e, was: was}
	if e.After != "" {
		// A removal that waits cancels nothing: what it takes out is sent first,
		// and it takes that out once its turn comes.
		unsaved = nil
	}
	for _, u := range unsaved {
		if kind != rowAnswer && u.went() && (e.Role == roleEdit || !u.adds()) {
			// What went out may still land after this, which then has to undo it.
			continue
		}
		if kind == rowAnswer { // it replaces or removes the document whole, whichever of these the store has
			moot = append(moot, u.ID)
			was = slices.Concat(was, u.was, u.added())
			continue
		}
		if !mootBy(u, later) {
			continue
		}
		moot = append(moot, u.ID)
		if e.Role == roleEdit {
			// The fact it rewords was never stored, so it brings the rest too.
			full := u.entry
			full.Content, full.Source = e.Content, e.Source
			if !e.OccurredAt.IsZero() {
				full.OccurredAt, full.DayOnly = e.OccurredAt, e.DayOnly
			}
			e, later.entry = full, full
		}
	}
	if kind == rowAnswer && later.adds() {
		now := hashesOf(later.added())
		was = slices.DeleteFunc(was, func(t string) bool { return now[factHash(t)] })
	}
	if e.Person != "" && !e.Moved && e.Role != roleEdit && later.adds() {
		e.TagHashes = nil
		for _, t := range ToGitLoom(e, path, nil).Tags {
			e.TagHashes = append(e.TagHashes, shortHash("tag", t))
		}
	}
	e.Source = e.Source.Recorded()
	entry, err := json.Marshal(e)
	if err != nil {
		return r, nil, err
	}
	if kind == rowAnswer {
		was = hashedFacts(was) // it may be here because its message was deleted
	}
	old, _ := json.Marshal(was)
	return store.MemoryOutboxRow{ID: outboxID + uuid.New().String(), Namespace: namespace, AgentID: agentID, Path: path, Kind: kind,
		Seq: seq, Priority: priorityOf(e, now), Entry: string(entry), Old: string(old), Status: store.OutboxPending,
		NextAt: now.UnixMilli(), CreatedAt: now.UnixMilli()}, moot, nil
}

// went reports a row that the store may have: it was sent, or tried.
func (r row) went() bool {
	_, sent := left(r)
	return sent || r.Status == store.OutboxPosted || r.Status == store.OutboxPending && r.Attempts > 0
}

// priorityOf sends live facts first (0); then what a person asks for now that
// only takes away or rewords, which KARMAX itself reads as done already, and,
// as before, a fact about a day long past (1); then a bulk job's (2); then
// loops' logs (3). A clean-up of thousands of facts must not hold up what is
// being said, nor the operator's own correction or forget.
//
// A clean-up comes through the same API, with the same token, as the operator
// does: what tells them apart is the caller. One that sends in bulk says so
// (WithLowPriority; ?priority=low on POST /api/tools/{name}); a forget or a
// correction through the manager is otherwise asked for now (urgencyNow). A
// removal queued with neither, and that waits for nothing (After), is taken to
// be bulk.
func priorityOf(e MemoryEntry, now time.Time) int {
	removes := strings.TrimSpace(e.Content) == ""
	switch {
	case IsLoopLog(e):
		return 3
	case e.Urgency == urgencyLow:
		return 2
	case e.Urgency == urgencyNow:
		if e.Role == roleEdit || removes {
			return 1
		}
		return 0
	case removes && e.After == "":
		return 2
	case e.Role == roleEdit || removes, !e.OccurredAt.IsZero() && now.Sub(e.OccurredAt) > 24*time.Hour:
		return 1
	}
	return 0
}

// The urgencies a caller gives (MemoryEntry.Urgency).
const (
	urgencyNow = "now"
	urgencyLow = "low"
)

type lowPriorityKey struct{}

// WithLowPriority marks a call that sends in bulk, a clean-up or a backfill:
// what it queues goes after what anyone asks for now.
func WithLowPriority(ctx context.Context) context.Context {
	return context.WithValue(ctx, lowPriorityKey{}, true)
}

// LowPriority reports a call that WithLowPriority marked.
func LowPriority(ctx context.Context) bool {
	low, _ := ctx.Value(lowPriorityKey{}).(bool)
	return low
}

// asked is the urgency of a forget or a correction made through the manager.
func asked(ctx context.Context) string {
	if LowPriority(ctx) {
		return urgencyLow
	}
	return urgencyNow
}

// mootBy reports that nothing of u is left to do once later applies: the fact
// it adds is removed again and it removes nothing itself, or the other way
// round.
func mootBy(u, later row) bool {
	if !u.adds() && later.adds() {
		// A forget of what is now said again.
		again := factHash(later.body())
		return !slices.ContainsFunc(u.takes(time.Time{}), func(t string) bool { return factHash(t) != again })
	}
	gone, back := hashesOf(later.was), hashesOf(later.added())
	return u.adds() && len(u.was) == 0 && (u.Kind == rowFact || u.Kind == rowPart) &&
		!slices.ContainsFunc(u.added(), func(t string) bool { return !gone[factHash(t)] || back[factHash(t)] })
}

// unsaved are a namespace's rows the store does not show, oldest first: those
// on their way, and those it refused.
func (o *outbox) unsaved(namespace string) ([]row, error) {
	at, err := o.byPath(namespace)
	if err != nil {
		return nil, err
	}
	var out []row
	o.cmu.Lock()
	for _, rows := range at {
		out = append(out, rows...)
	}
	o.cmu.Unlock()
	slices.SortFunc(out, bySeq)
	return out, nil
}

// unsavedOf are those of one document. With thousands queued, reading them all
// for each document costs more than the rest of its write.
func (o *outbox) unsavedOf(namespace, path string) ([]row, error) {
	at, err := o.byPath(namespace)
	if err != nil {
		return nil, err
	}
	o.cmu.Lock()
	defer o.cmu.Unlock()
	return slices.Clone(at[path]), nil
}

func bySeq(a, b row) int { return cmp.Or(cmp.Compare(a.Seq, b.Seq), strings.Compare(a.ID, b.ID)) }

// byPath are a namespace's unsaved rows by document, to be read under cmu.
func (o *outbox) byPath(namespace string) (map[string][]row, error) {
	if !o.some.Load() {
		return nil, nil
	}
	o.cmu.Lock()
	at, ok := o.cache[namespace]
	epoch := o.epoch
	o.cmu.Unlock()
	if ok {
		return at, nil
	}
	stored, err := o.db.HeldMemory(namespace)
	if err != nil {
		return nil, err
	}
	at = map[string][]row{}
	for _, r := range readRows(stored) {
		at[r.Path] = append(at[r.Path], r)
	}
	o.cmu.Lock()
	if o.epoch == epoch {
		o.cache[namespace] = at
	}
	o.cmu.Unlock()
	return at, nil
}

// add brings the cache up to date with a row just queued and those it made
// moot, which are of the same document.
func (o *outbox) add(r row, moot []string) {
	o.cmu.Lock()
	defer o.cmu.Unlock()
	o.epoch++ // a read under way may be from before
	at, ok := o.cache[r.Namespace]
	if !ok {
		return
	}
	rows := slices.DeleteFunc(slices.Clone(at[r.Path]), func(u row) bool { return slices.Contains(moot, u.ID) })
	rows = append(rows, r)
	slices.SortFunc(rows, bySeq)
	at[r.Path] = rows
}

func (o *outbox) changed() {
	o.cmu.Lock()
	o.cache = map[string]map[string][]row{}
	o.epoch++
	o.cmu.Unlock()
}

// removed are the facts queued to leave one document.
func (o *outbox) removed(namespace, path string) []string {
	return o.removedBut(namespace, path, false)
}

// removedBut is removed, without the removals that wait when unhidden: for a
// removal that is to wait itself, what one of those is to take out may stay.
func (o *outbox) removedBut(namespace, path string, unhidden bool) []string {
	rows, err := o.unsavedOf(namespace, path)
	if err != nil {
		return nil // over and overlay say so
	}
	var was []string
	for _, r := range rows {
		if r.stranded() || unhidden && r.entry.After != "" && !r.adds() {
			continue
		}
		was = append(was, r.was...)
		back := hashesOf(r.added()) // said again since
		was = slices.DeleteFunc(was, func(t string) bool { return back[factHash(t)] })
	}
	return was
}

// queued are the facts on their way to a namespace, oldest first.
func (o *outbox) queued(namespace string) []MemoryEntry {
	rows, err := o.unsaved(namespace)
	if err != nil {
		o.log.Warn("memory: could not read what is queued", zap.Error(err))
	}
	return queuedEntries(rows)
}

// going are the rows that are still to be sent.
func going(rows []row) []row {
	return slices.DeleteFunc(slices.Clone(rows), func(r row) bool { return r.Status == store.OutboxQuarantined })
}

// waits reports a removal whose fact has to stay until what takes its place is
// in the store: a cut between the two would leave neither there. drop says
// that it never will be (refused, forgotten, taken back, over), and the fact
// stays. look reads the facts of a document in the store, for a removal whose
// row is gone; nil leaves it waiting.
func (o *outbox) waits(r row, look func(path string) (map[string]bool, error)) (wait, drop bool, err error) {
	if r.entry.After == "" || r.went() {
		return false, false, nil
	}
	by, err := o.db.MemoryOutboxByID(r.entry.After)
	if err != nil {
		return false, false, err
	}
	if len(by) == 0 { // pruned, or another database: the store says
		if r.entry.AfterAt == "" || len(r.entry.AfterSays) == 0 {
			return true, true, nil
		}
		if look == nil {
			return true, false, nil
		}
		has, err := look(r.entry.AfterAt)
		if err != nil {
			return true, false, nil
		}
		return !allIn(has, r.entry.AfterSays), !allIn(has, r.entry.AfterSays), nil
	}
	b := readRows(by)[0]
	switch b.Status {
	case store.OutboxPending, store.OutboxPosted:
		if !b.adds() {
			return true, true, nil // waits for a removal: the fact never came
		}
		// Seen there is enough: it may take an hour more to be settled, and
		// until then it is sent again if it goes.
		l := o.byLocal[r.Namespace]
		return l == nil || !l.right[b.ID], false, nil
	case store.OutboxSaved:
		return len(b.was) == 0, len(b.was) == 0, nil // was: the hashes of what it added
	}
	return true, true, nil // settled, ended or refused before it was stored
}

// factsAt are the hashes of the facts the store holds at path.
func (g *gitloomBackend) factsAt(path string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), g.cfg.Timeout)
	defer cancel()
	doc, err := g.client.Get(ctx, path, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
	has := map[string]bool{}
	if isAbsent(err) || err == nil && doc == nil {
		return has, nil
	}
	if err != nil {
		return nil, err
	}
	for _, f := range splitFacts(doc.Content) {
		has[factHash(f.text())] = true
	}
	return has, nil
}

func allIn(has map[string]bool, hashes []string) bool {
	for _, h := range hashes {
		if !has[factHash(h)] {
			return false
		}
	}
	return true
}

// stranded is a removal the store's refusal of what was to take its place
// held for good, before such a removal was dropped: it hides nothing.
func (r row) stranded() bool {
	return r.Status == store.OutboxQuarantined && r.entry.After != "" && !r.adds()
}

// unheld are the rows that need not wait, and those that do, to be saved with
// when they are looked at again.
func (o *outbox) unheld(rows []row, look func(path string) (map[string]bool, error)) (free, later []row, err error) {
	for _, r := range rows {
		wait, drop, err := o.waits(r, look)
		switch {
		case err != nil:
			return nil, nil, err
		case !wait:
			free = append(free, r)
			continue
		case drop:
			o.log.Info("memory: a fact stays, as what was to take its place never reached the store", zap.String("path", r.Path), zap.String("by", r.entry.After))
			r.Status, r.DoneAt = store.OutboxSettled, o.now().UnixMilli()
			r.Reason = "what was to take its place never reached the store"
			r = r.emptied()
		default:
			r.NextAt = o.now().Add(tries(1)).UnixMilli()
		}
		later = append(later, r)
	}
	return free, later, nil
}

func forPath(rows []row, path string) []row {
	return slices.DeleteFunc(slices.Clone(rows), func(r row) bool { return r.Path != path })
}

// over is a document with everything queued for it applied, and with refused
// also what the store will not take, which is for reading and never for
// building on. existing and err are what the store answered: a document, or
// that there is none.
//
// For a removal that is to wait, unhidden leaves out the removals that wait: what
// one of them is to take out may still stay.
func (o *outbox) over(g *gitloomBackend, path string, existing *gitloom.StoredMemory, err error, refused, unhidden bool) (*gitloom.StoredMemory, error) {
	if strings.Contains(path, "#") {
		return existing, err
	}
	rows, rerr := o.unsavedOf(g.local, path)
	if rerr != nil {
		o.log.Warn("memory: could not read what is queued; showing what is stored", zap.Error(rerr))
		return existing, err
	}
	if !refused {
		rows = going(rows)
	}
	rows = slices.DeleteFunc(rows, func(r row) bool { return r.stranded() || unhidden && r.entry.After != "" && !r.adds() })
	if len(rows) == 0 {
		return existing, err
	}
	if err != nil {
		existing = nil
	}
	m, occurred := foldRows(existing, path, rows, g.loc)
	if strings.TrimSpace(m.Content) == "" {
		return nil, &gitloom.APIError{Status: 404, Code: "not_found", Message: "forgotten"}
	}
	got := asStored(m, occurred, o.now())
	if existing != nil {
		got.Title, got.Tier, got.CreatedAt = existing.Title, existing.Tier, existing.CreatedAt
	}
	return &got, nil
}

// foldRows applies rows in order to a document, nil for none yet. An empty
// result is a document with no fact left in it.
func foldRows(existing *gitloom.StoredMemory, path string, rows []row, loc *time.Location) (gitloom.NewMemory, time.Time) {
	var doc *gitloom.StoredMemory
	supersedes, edits := "", false
	if existing != nil {
		c := *existing
		doc = &c
	}
	for _, r := range rows {
		if r.correctsGone() && (doc == nil || hasEnded(doc.ExpiresAt)) {
			r.endWithNote(time.Time{})
		}
		if !r.adds() {
			edits = true
			if doc != nil {
				doc.Content, _ = removeFacts(doc.Content, r.takes(doc.OccurredAt))
				if strings.TrimSpace(doc.Content) == "" {
					doc = nil
				} else if r.entry.Retag != nil {
					tags := r.entry.Retag.of(userTags(doc))
					doc.Tags, doc.UserTags = tags, tags
				} else if r.entry.Unmerge != nil {
					r.entry.Unmerge.from(doc)
				}
			}
			continue
		}
		m := ToGitLoom(r.entry, path, nil)
		if r.Kind == rowAnswer {
			got := asStored(m, EventTime(r.entry), wallNow())
			doc, supersedes = &got, r.entry.Supersedes
			continue
		}
		if m.Supersedes != "" {
			supersedes = m.Supersedes
		}
		if r.entry.Role == roleEdit {
			edits = true
			// Only the words change: the rest is the document's own.
			m.Tags, m.Cues, m.Confidence = nil, nil, 0
			if doc != nil {
				merged, occurred := foldEdit(doc, m, r, loc)
				got := asStored(merged, occurred, wallNow())
				doc = &got
				continue
			}
			if !r.entry.NoteAt.IsZero() {
				// The store no longer has the note: the correction is the
				// note, about its day, with its tags and its end.
				m.Tags = settleAudience(r.entry.Tags, nil, r.entry.Source)
				got := asStored(m, firstTime(r.entry.OccurredAt, r.entry.NoteAt), wallNow())
				doc = &got
				continue
			}
		}
		at := EventTime(r.entry)
		var got gitloom.StoredMemory
		if doc == nil {
			m.Tags = settleAudience(m.Tags, nil, r.entry.Source)
			got = asStored(m, at, wallNow())
		} else {
			merged, occurred, _ := foldOnto(doc, m, at, loc, r.was, r.from())
			got = asStored(merged, occurred, wallNow())
		}
		got.Content = r.entry.Stood.put(withMeta(got.Content, r.entry.Meta, r.body(), at, loc), r.body())
		doc = &got
	}
	if doc == nil {
		return gitloom.NewMemory{Path: path}, time.Time{}
	}
	m := gitloom.NewMemory{Path: path, Content: doc.Content, Tags: userTags(doc), Cues: doc.Cues, Related: doc.Related,
		Confidence: doc.Confidence, TTL: ttlLeft(doc.ExpiresAt), Supersedes: supersedes}
	if !doc.OccurredAt.IsZero() {
		m.OccurredAt = gitloom.At(doc.OccurredAt)
		if slices.ContainsFunc(rows, func(r row) bool { return r.adds() && r.entry.DayOnly && r.entry.OccurredAt.Equal(doc.OccurredAt) }) {
			m.OccurredAt = gitloom.Day(doc.OccurredAt.UTC().Date())
		} else if edits && existing != nil && existing.OccurredAt.Equal(doc.OccurredAt) && existing.OccurredSource+existing.OccurredPrecision != "" {
			// Left out, the store keeps how it knows the date and how exactly.
			m.OccurredAt = gitloom.When{}
		}
	}
	return m, doc.OccurredAt
}

// roleEdit marks an entry that only rewords a fact.
const roleEdit = "edit"

// touches are the facts a row adds or removes.
func (r row) touches() map[string]bool {
	out := hashesOf(r.takes(time.Time{}))
	maps.Copy(out, hashesOf(r.added()))
	return out
}

// shown reports which rows of one document the store's copy already agrees
// with, counting only what no later row changes again. doc is "" for none;
// ends is when it ends, and told of when its newest fact is.
func shown(rows []row, doc string, ends, told time.Time) []bool {
	stored := map[string]bool{}
	for _, f := range splitFacts(doc) {
		stored[factHash(f.text())] = true
		stored[sectionKey(f.header, f.text())] = true
	}
	type want struct{ present, last bool }
	out := make([]bool, len(rows))
	settled := map[string]bool{} // facts a later row decides
	last := -1                   // the row that says when the document ends: see foldOnto
	for i, r := range rows {
		if r.adds() && (r.entry.ExpiresAt != nil || r.entry.ForGood) && endsExactly() && endsAsAWhole(r.Path) &&
			(last < 0 || !EventTime(r.entry).Before(EventTime(rows[last].entry))) {
			last = i
		}
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		ok := i != last || r.entry.ForGood && (staysFor(ends) || EventTime(r.entry).Before(told)) ||
			r.entry.ExpiresAt != nil && (endStands(ends, told, *r.entry.ExpiresAt, EventTime(r.entry)) ||
				endsSooner(doc, ends, *r.entry.ExpiresAt, append(r.added(), r.was...)))
		for _, text := range r.added() {
			h := factHash(text)
			if !settled[h] && !stored[h] && !saidWithin(doc, text, r.from()) {
				ok = false
			}
			settled[h] = true
		}
		for _, t := range r.takes(told) {
			// One section of several with these words is gone when no
			// section has them under its header.
			h := factHash(t)
			if header, _ := sectionOf(t); header != "" {
				h = sectionKey(header, t)
			}
			if !settled[h] && !settled[factHash(t)] && stored[h] {
				ok = false
			}
			settled[h] = true
		}
		out[i] = ok
	}
	return out
}

// tries is how long to wait after the nth look at a row that is not saved.
// notSince is the reason of a row the store accepted and does not show.
const notSince = "accepted, and not in the store since"

// quickLooks is how many times a row that is notSince is looked at again, at
// tries(2) apart, before it waits for tries(3) from when it was sent: a slow
// store applies it minutes late. A look only reads.
const quickLooks = 3

// sentAt is when a posted row was last sent.
func sentAt(r row) time.Time {
	if r.quick() {
		return time.UnixMilli(r.Failing)
	}
	return time.UnixMilli(r.NextAt).Add(-tries(r.Attempts))
}

// quick reports a row that was sent the third time and is looked at again
// sooner than tries(3): see quickLooks.
func (r row) quick() bool {
	return r.Status == store.OutboxPosted && r.Attempts == 3 && r.Reason == notSince
}

// nextLook is when a quick row is looked at next, from now.
func nextLook(r row, now time.Time) time.Time {
	sent := time.UnixMilli(r.Failing)
	if next := now.Add(tries(2)); !next.After(sent.Add(quickLooks * tries(2))) {
		return next
	}
	return sent.Add(tries(3))
}

func tries(n int) time.Duration {
	switch {
	case n <= 1:
		return time.Minute
	case n == 2:
		return 5 * time.Minute
	case n == 3:
		return 30 * time.Minute
	}
	return time.Hour
}

// run sends until ctx ends.
func (o *outbox) run(ctx context.Context) {
	for ctx.Err() == nil {
		// At least once a minute, as another process may have queued something.
		next, err := o.pass(ctx, false)
		next = min(max(next, time.Second), time.Minute)
		wake := o.wake
		if err != nil {
			next, wake = time.Minute, nil // more to write is no reason to hurry
		}
		t := time.NewTimer(next)
		select {
		case <-ctx.Done():
		case <-wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// pass looks once at every row that is due and says when to look again. With
// all, every waiting row is due and nothing holds back the posts. err is the
// last thing that went wrong.
func (o *outbox) pass(ctx context.Context, all bool) (next time.Duration, err error) {
	o.step.Lock()
	defer o.step.Unlock()
	now := o.now()
	due := now.UnixMilli()
	o.changed() // other processes write rows too
	o.settle()
	if all {
		if err := o.db.ReleaseMemoryOutbox(due); err != nil {
			o.log.Warn("memory: outbox", zap.Error(err))
		}
	}
	queues, err := o.db.MemoryOutboxQueues()
	if err != nil {
		o.tell(ofDB{err})
		return time.Minute, err
	}
	// The most urgent first, and then the one that has waited longest.
	slices.SortStableFunc(queues, func(a, b store.MemoryOutboxQueue) int {
		sent := func(q store.MemoryOutboxQueue) (t time.Time) {
			if l := o.byLocal[q.Namespace]; l != nil {
				t = l.sent
			}
			return t
		}
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), sent(a).Compare(sent(b)))
	})
	looked := false
	for _, q := range queues {
		if q.Next > due {
			continue
		}
		got, gerr := o.db.MemoryOutboxDue(q.Namespace, due, dueBatch)
		if gerr != nil {
			o.tell(ofDB{gerr})
			return time.Minute, gerr
		}
		did, nerr := o.namespace(ctx, q.Namespace, got, all)
		if ctx.Err() != nil {
			return time.Minute, ctx.Err()
		}
		looked = looked || did
		if nerr != nil {
			err = nerr
			if errors.As(nerr, &ofDB{}) {
				break
			}
		}
	}
	if err != nil || looked {
		o.tell(err)
	}
	o.tidy(now)
	unsaved, _, failing, _, cerr := o.db.MemoryOutboxCounts()
	if cerr != nil {
		return time.Minute, cerr
	}
	if err == nil && failing == 0 {
		o.tellAgain()
	}
	if unsaved == 0 {
		o.settle()
		return time.Minute, err
	}
	if queues, cerr = o.db.MemoryOutboxQueues(); cerr != nil {
		return time.Minute, cerr
	}
	next = time.Minute
	for _, q := range queues {
		next = min(next, max(time.UnixMilli(q.Next).Sub(o.now()), o.held(o.byLocal[q.Namespace])))
	}
	if err != nil {
		next = max(next, time.Minute)
	}
	return next, err
}

// settle notes whether any row is held, looking once more before it says that
// none is: one may have been queued meanwhile.
func (o *outbox) settle() {
	held := func() bool {
		unsaved, refused, _, _, err := o.db.MemoryOutboxCounts()
		return err != nil || unsaved+refused > 0
	}
	if held() {
		o.some.Store(true)
		return
	}
	o.some.Store(false)
	if held() {
		o.some.Store(true)
	}
}

// tell logs what holds writes up, once when it starts and once when it ends.
func (o *outbox) tell(err error) {
	o.tellFault(err)
	is := ""
	switch {
	case errors.As(err, &ofDB{}):
		is = "its own database does not take a change"
	case err != nil:
		is = "GitLoom does not take a write"
	}
	if is == o.trouble {
		return
	}
	o.trouble = is
	if is == "" {
		o.log.Info("memory: writes go out again")
		return
	}
	o.log.Warn("memory: writes are waiting: "+is, zap.Error(err))
}

// wait is how long until another post is allowed.
func (o *outbox) wait(now time.Time) time.Duration {
	o.posts = slices.DeleteFunc(o.posts, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(o.posts) < postsAMinute {
		return 0
	}
	return time.Minute - now.Sub(o.posts[len(o.posts)-postsAMinute])
}

// unwaiting are the rows of a document that need not wait, and those
// that do, which it puts off.
func (o *outbox) unwaiting(g *gitloomBackend, due store.MemoryOutboxRow) (rows, held []row, err error) {
	o.waiting.Lock()
	defer o.waiting.Unlock()
	unsaved, err := o.unsavedOf(due.Namespace, due.Path)
	if err != nil {
		return nil, nil, err
	}
	if rows, held, err = o.unheld(going(unsaved), g.factsAt); err != nil {
		return nil, nil, ofDB{err}
	}
	return rows, held, o.save(held)
}

// document settles the rows of one document against an exact read of it, and
// returns what is missing in it, nil for nothing. due is the row that brought it
// here, and its path is locked.
func (o *outbox) document(ctx context.Context, g *gitloomBackend, l *lane, due store.MemoryOutboxRow, all bool) (missing *item, err error) {
	cctx, cancel := context.WithTimeout(ctx, 2*g.cfg.Timeout)
	defer cancel()
	if due.Kind == rowLog {
		return nil, o.place(cctx, g, due)
	}
	rows, held, err := o.unwaiting(g, due)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	if due.ID != rows[0].ID && slices.ContainsFunc(held, func(r row) bool { return r.ID == due.ID }) {
		due = rows[0].MemoryOutboxRow
	}
	raw, err := g.client.Get(cctx, due.Path, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
	if err != nil && !isAbsent(err) {
		return nil, o.failed(rows, err)
	}
	for i := range rows {
		if err := o.outdate(&rows[i]); err != nil {
			return nil, err
		}
	}
	text := ""
	var ends, told time.Time
	if err == nil && raw != nil {
		ends, told = raw.ExpiresAt, raw.OccurredAt
		if text = raw.Content; strings.TrimSpace(text) == "" {
			return nil, o.failed(rows, fmt.Errorf("%s read back empty; refusing to overwrite what is there", due.Path))
		}
		if hasEnded(ends) {
			text = "" // what it says is said no more
		}
	}
	var endedWith []int
	for i := range rows {
		if rows[i].correctsGone() && text == "" && !slices.ContainsFunc(rows[:i], row.adds) {
			rows[i].endWithNote(ends)
			endedWith = append(endedWith, i)
		}
		if raw != nil && text == "" && !rows[i].adds() && !slices.ContainsFunc(rows[:i], row.adds) {
			endedWith = append(endedWith, i) // not read any more is not removed
		}
	}
	now := o.now().UnixMilli()
	var rest, done []row
	post := false
	open := map[string]bool{} // facts of rows that are not finished
	oks := shown(rows, text, ends, told)
	for _, i := range endedWith {
		if raw == nil {
			continue
		}
		if _, there := removeFacts(raw.Content, rows[i].was); there {
			oks[i] = false // the store still shows the ended note: it goes
		}
	}
	later := map[string]bool{} // facts that a later row decides, with their tags and date
	for i := len(rows) - 1; i >= 0; i-- {
		decided := slices.ContainsFunc(rows[i].added(), func(t string) bool { return later[factHash(t)] })
		oks[i] = oks[i] && (text == "" || decided || o.keeps(l, raw, rows[i], g.loc))
		maps.Copy(later, rows[i].touches())
	}
	sound := o.sound(rows, oks)
	for i, ok := range oks {
		r := rows[i]
		if r.Kind == rowAnswer && r.adds() && r.Status == store.OutboxPending {
			ok = false // its expiry or its standing may have changed, and only a post says that
		}
		if r.Kind == rowAnswer && r.adds() && r.Status == store.OutboxPosted && r.entry.over() && text == "" {
			// It ended on its way, and the store has nothing that is still said.
			r.Status, r.Reason, r.DoneAt, r.Failing = store.OutboxEnded, "", now, 0
			done = append(done, r.emptied())
			continue
		}
		if r.Kind == rowAnswer && r.adds() && raw != nil && !(ok && holdsAnswer(raw, rows[i:], g.loc)) {
			ok = false // the words may have been there before
			switch n := o.changedByStore(l, raw, r); {
			case n >= maxChanged:
				delete(l.changed, r.ID)
				r.Status, r.DoneAt, r.Failing = store.OutboxQuarantined, now, 0
				r.Reason = "GitLoom applied it, and does not keep its tags or its end"
				o.log.Error("memory: GitLoom does not keep the tags or the end of an answer; it is kept in quarantine",
					zap.String("id", r.ID), zap.String("path", r.Path))
				o.tellQuarantine()
				done = append(done, r)
				continue
			case n > 0:
				// It was applied, so there is nothing to wait for: once more.
				r.Status, r.Attempts, r.NextAt, r.Failing, r.Reason = store.OutboxPending, 0, now, 0, ""
				done = append(done, r)
			}
		}
		// In order: a row finished before an earlier one about the same fact
		// would leave that one to undo it.
		finished := ok && sound[i]
		for h := range r.touches() {
			finished = finished && !open[h]
		}
		if !finished {
			maps.Copy(open, r.touches())
		}
		switch {
		case finished:
			if r.Status == store.OutboxPosted {
				if !l.right[r.ID] {
					l.arrived(o.now())
				}
				delete(l.right, r.ID)
				delete(l.changed, r.ID)
				delete(l.with, r.Path)
			}
			if r.dropped() {
				r.Status, r.Reason = store.OutboxEnded, ""
			} else {
				r.Status, r.Reason = store.OutboxSaved, ""
			}
			r.DoneAt, r.Failing = now, 0
			done = append(done, r.emptied())
			continue
		case ok:
			// Right, but a write from before may still be on its way in. What
			// the store shows right is not failing, whatever it took.
			look := r.Status == store.OutboxPending || r.NextAt <= now
			if look {
				if r.Status == store.OutboxPosted && !l.right[r.ID] {
					// A removal is saved an hour later, and arrived all the
					// same. Later looks at it tell of no other arrival.
					l.right[r.ID] = true
					l.arrived(o.now())
				}
				r.Status = store.OutboxPosted
				r.Attempts++
				r.NextAt = o.now().Add(tries(r.Attempts)).UnixMilli()
				if o.early(r) { // until then no look can finish it
					r.NextAt = max(r.NextAt, time.UnixMilli(r.CreatedAt).Add(pendingCap).UnixMilli())
				}
			}
			if look || r.Failing != 0 || r.Reason != "" {
				r.Failing, r.Reason = 0, ""
				done = append(done, r)
			}
		case r.Status == store.OutboxPosted && r.NextAt > now && !all:
		case r.Status == store.OutboxPosted && r.Attempts == 1:
			// The store takes up to a minute to apply a write. Look again
			// before sending it again.
			r.Attempts, r.NextAt = 2, o.now().Add(tries(2)).UnixMilli()
			done = append(done, r)
		case r.quick() && !all && o.now().Before(sentAt(r).Add(tries(3))):
			// Sent less than tries(3) ago: look, and do not send it again.
			r.NextAt = nextLook(r, o.now()).UnixMilli()
			done = append(done, r)
		case mayBeThere(r, o.now()) && !all:
			// Its request may have arrived, and the store is not that quick.
			at, _ := left(r)
			r.NextAt = at.Add(tries(1) + tries(2)).UnixMilli()
			done = append(done, r)
		default:
			post = true
		}
		rest = append(rest, r)
	}
	if err := o.save(done); err != nil {
		return nil, err
	}
	if len(rest) == 0 {
		if rows, err := o.unsavedOf(due.Namespace, due.Path); err == nil && len(rows) == 0 {
			pruneSources(o.db, o.log, due.Namespace, due.Path, text, time.UnixMilli(now))
		}
	}
	if !post || !all && o.held(l) > 0 {
		return nil, nil
	}
	return o.ready(g, l, due, rest, raw, err), nil
}

// sound are the rows that nothing on its way can undo: those the store agrees
// with, and has had the time to. A fact that a later row takes away again shows
// nothing of whether its own row arrived, and with it what that row removes, so
// it is as sound as the later one.
func (o *outbox) sound(rows []row, ok []bool) []bool {
	out := make([]bool, len(rows))
	next := map[string]int{} // the row after this one that decides a fact
	for i := len(rows) - 1; i >= 0; i-- {
		out[i] = ok[i] && !o.early(rows[i])
		for _, text := range rows[i].added() {
			if j, again := next[factHash(text)]; again {
				out[i] = out[i] && out[j]
			}
		}
		for h := range rows[i].touches() {
			next[h] = i
		}
	}
	return out
}

// keeps reports that the store's copy of a document has the tags of a fact
// whose words it has, and the date it was corrected to. The words may have been
// there before. What the store applied several times and does not keep is
// let go: the fact itself is there.
func (o *outbox) keeps(l *lane, raw *gitloom.StoredMemory, r row, loc *time.Location) bool {
	if !r.adds() || r.Kind == rowAnswer || r.Kind == rowWhole {
		return true
	}
	stored := hashesOf(textsOf(raw.Content))
	if slices.ContainsFunc(r.added(), func(t string) bool { return !stored[factHash(t)] && !saidWithin(raw.Content, t, r.from()) }) {
		return true // a later row took it away again
	}
	// A fact it removes that is there was said again since.
	mine := hashesOf(r.added())
	r.was = slices.DeleteFunc(slices.Clone(r.was), func(t string) bool { return stored[factHash(t)] && !mine[factHash(t)] })
	m, occurred := foldRows(raw, r.Path, []row{r}, loc)
	dated := r.entry.Role == roleEdit && !r.entry.OccurredAt.IsZero()
	if (!dated || occurred.Unix() == raw.OccurredAt.Unix() && sameText(m.Content, raw.Content)) && hasTags(raw, m.Tags) {
		return true
	}
	if o.changedByStore(l, raw, r) < maxChanged {
		return false
	}
	o.log.Warn("memory: GitLoom keeps a fact without all its tags or its date", zap.String("id", r.ID), zap.String("path", r.Path))
	return true
}

// mayBeThere reports a row whose request got no answer, and may still arrive.
func mayBeThere(r row, now time.Time) bool {
	at, ok := left(r)
	return ok && now.Before(at.Add(tries(1)+tries(2)))
}

// holdsAnswer reports that the store's copy of a document has the tags and the
// end that were sent for its answer, as far as the store says which it has.
// rows start with the answer; the later ones may have gone with it or not.
func holdsAnswer(raw *gitloom.StoredMemory, rows []row, loc *time.Location) bool {
	if raw.Tags == nil && raw.UserTags == nil && raw.ExpiresAt.IsZero() {
		return true // the store says neither; GitLoom always lists the tags
	}
	for n := 1; n <= len(rows); n++ {
		// What is sent is made here as it is for sending, so that there is one
		// rule for what a document's end and tags are. Its TTL is what is left
		// by the real clock: see ttlLeft.
		now := wallNow()
		m, occurred := foldRows(raw, rows[0].Path, rows[:n], loc)
		if endsExactly() {
			occurred = endAsTold(&m, occurred, now)
		}
		if holdsSentTags(raw, m.Tags) && holdsSentEnd(raw, m, occurred, now) {
			return true
		}
	}
	return false
}

// holdsSentTags reports that the store's copy has the tags that were sent. One
// that GitLoom had found by itself stays among Tags.
func holdsSentTags(raw *gitloom.StoredMemory, sent []string) bool {
	if raw.Tags == nil && raw.UserTags == nil || len(sent) == 0 {
		return true // nothing is said of tags, or they are left as they were
	}
	return hasTags(raw, sent) && !slices.ContainsFunc(raw.UserTags, func(t string) bool { return !hasTag(sent, t) })
}

// hasTags reports that the store's copy has all of these tags, or says nothing
// of tags: GitLoom always lists them.
func hasTags(raw *gitloom.StoredMemory, tags []string) bool {
	return raw.Tags == nil && raw.UserTags == nil ||
		!slices.ContainsFunc(tags, func(t string) bool { return !hasTag(raw.Tags, t) && !hasTag(raw.UserTags, t) })
}

func hasTag(in []string, t string) bool {
	return slices.ContainsFunc(in, func(x string) bool { return cleanTag(x) == cleanTag(t) })
}

// holdsSentEnd reports that the store's copy ends as m, made now, has it.
func holdsSentEnd(raw *gitloom.StoredMemory, m gitloom.NewMemory, occurred, now time.Time) bool {
	switch {
	case !endsAsAWhole(m.Path) || m.TTL == "":
		return true // it has no end, or the store's is left as it was
	case m.TTL == forGood || staysFor(ttlExpiry(m.TTL, now)):
		return staysFor(raw.ExpiresAt)
	case raw.ExpiresAt.IsZero():
		return false
	}
	near := nearEnough
	if !endsExactly() {
		near += 24 * time.Hour // it goes in whole days
	}
	// GitLoom counts from when it happened, and from the write without that.
	return slices.ContainsFunc([]time.Time{occurred, now}, func(from time.Time) bool {
		return raw.ExpiresAt.Sub(ttlExpiry(m.TTL, from)).Abs() < near
	})
}

// maxChanged is how often GitLoom may apply an answer and not keep it as sent.
const maxChanged = 3

// changedByStore is how often GitLoom has applied an answer and not kept it as
// it was sent, 0 when its last write does not show that. Only a write that was
// applied counts, which the document's own time shows: one lost with its
// request, or held up by a store that is stuck, is sent again for as long as it
// takes.
func (o *outbox) changedByStore(l *lane, raw *gitloom.StoredMemory, r row) int {
	if r.Status != store.OutboxPosted || r.Attempts == 2 { // the second is only a look
		return 0
	}
	var end time.Time
	if r.entry.ExpiresAt != nil {
		end = *r.entry.ExpiresAt
	}
	if !shown([]row{r}, raw.Content, end, raw.OccurredAt)[0] {
		return 0 // not even its words are there
	}
	sent := sentAt(r)
	was := l.changed[r.ID]
	if raw.UpdatedAt.Unix() < sent.Unix() || !raw.UpdatedAt.After(was.at) {
		return 0
	}
	l.arrived(o.now())
	was.n, was.at = was.n+1, raw.UpdatedAt
	l.changed[r.ID] = was
	return was.n
}

// early reports a row that removes facts and has not waited long enough for a
// late write to bring them back.
func (o *outbox) early(r row) bool {
	return !r.adds() && !r.dropped() && o.now().Sub(time.UnixMilli(r.CreatedAt)) < pendingCap
}

// dropped reports a fact that was over before it was sent and takes nothing
// along.
func (r row) dropped() bool {
	return r.entry.over() && r.Status == store.OutboxPending && len(r.was) == 0
}

// outdate removes what a fact that ended on its way was to supersede: only a
// stored fact can do that itself.
func (o *outbox) outdate(r *row) error {
	if r.entry.Outdates == "" || !r.entry.over() || r.Status != store.OutboxPending {
		return nil
	}
	hist := historyRow(r.Namespace, r.entry.Supersedes, r.entry.Outdates, r.body(), WhyUpdated, r.entry.Source)
	urgency := urgencyNow // as urgent as what outdates it
	if r.Priority >= 2 {
		urgency = urgencyLow
	}
	// What it outdates may have moved since this was queued.
	at := r.entry.Supersedes
	if to, err := o.db.MovedMemoryPath(at); err != nil {
		return ofDB{err}
	} else if to != at {
		if went, err := o.db.MovedFacts(at); err != nil {
			return ofDB{err}
		} else if went[factHash(r.entry.Outdates)] {
			at = to
		}
	}
	if _, err := o.queue(r.Namespace, r.AgentID, rowFact, at, MemoryEntry{ID: at, Urgency: urgency}, []string{r.entry.Outdates}, hist); err != nil {
		return ofDB{err}
	}
	r.entry.Supersedes, r.entry.Outdates = "", ""
	entry, err := json.Marshal(r.entry)
	if err != nil {
		return err
	}
	r.Entry = string(entry)
	return o.save([]row{*r})
}

// post sends a document with rows folded in. wrote reports that the store took it.
func (o *outbox) post(ctx context.Context, g *gitloomBackend, due store.MemoryOutboxRow, rows []row) (wrote bool, err error) {
	send := chosen(rows, due)
	base, err := g.known(ctx, due.Path)
	if err != nil && !isAbsent(err) {
		return false, o.failed(send, err)
	}
	if err != nil {
		base = nil
	}
	m, occurred := foldRows(base, due.Path, send, g.loc)
	bundle := o.bundle.Load()
	if bundle { // see try
		if err := o.save(o.leaving(send)); err != nil {
			return false, err
		}
	}
	err = g.putOrForget(ctx, m, occurred, hasEdit(send))
	if !bundle || err == nil || unknown(err) {
		o.posts = append(o.posts, o.now())
	}
	if bundle && unknown(err) {
		if serr := o.save(o.failing(o.leaving(send), err)); serr != nil {
			return false, serr
		}
		return false, err
	}
	if refusedForGood(err) {
		if bundle {
			if err := o.save(send); err != nil {
				return false, err
			}
		}
		return false, o.refused(ctx, g, send, rows, due, base, err)
	}
	if err != nil {
		if statusOf(err) >= 500 {
			// It answers, and chokes on this document.
			for i := range send {
				r := &send[i]
				switch {
				case due.Alone != together && r.ID == due.ID:
					r.Alone = aloneFails
				case due.Alone == together && len(send) > 1 && r.Attempts+1 >= aloneAfter:
					r.Alone = alone
				}
			}
		}
		return false, o.failed(send, err)
	}
	return true, o.sent(send, rows, due)
}

// putOrForget writes a document, or removes one with no fact left in it.
func (g *gitloomBackend) putOrForget(ctx context.Context, m gitloom.NewMemory, occurred time.Time, edited bool) error {
	if strings.TrimSpace(m.Content) != "" {
		return g.putAll(ctx, []datedMemory{{m, occurred, edited}})
	}
	err := g.client.Forget(ctx, []string{m.Path}, &gitloom.WriteOptions{Namespace: g.cfg.Namespace})
	if err != nil && !isAbsent(err) {
		return err
	}
	g.forgotten(m.Path, nil, "", m.Path)
	return nil
}

// sent notes that the store accepted rows. rows are all of the document.
func (o *outbox) sent(send, rows []row, due store.MemoryOutboxRow) error {
	now := o.now()
	if due.Alone != together {
		// The others may have failed only because the store did: together again.
		for _, r := range rows {
			if r.ID != due.ID && r.Alone == alone && r.Failing > 0 && r.Status == store.OutboxPending {
				r.Alone, r.NextAt = together, now.UnixMilli()
				send = append(send, r)
			}
		}
	}
	send = o.accepted(send, due)
	if o.failures > 1 && !o.bundle.Load() {
		// It was an outage, and it is over.
		if err := o.db.ReleaseMemoryOutbox(now.UnixMilli()); err != nil {
			o.log.Warn("memory: outbox", zap.Error(err))
		}
		o.changed()
	}
	o.failures = 0
	return o.save(send)
}

// accepted are rows as they are once the store has accepted them.
func (o *outbox) accepted(send []row, due store.MemoryOutboxRow) []row {
	now := o.now()
	send = slices.Clone(send)
	for i := range send {
		r := &send[i]
		if r.Status == store.OutboxPending && due.Alone != together && r.ID != due.ID {
			continue // not sent this time
		}
		if r.Status != store.OutboxPosted {
			r.Status, r.Attempts = store.OutboxPosted, 0
		}
		r.Attempts++
		r.NextAt = now.Add(tries(r.Attempts)).UnixMilli()
		if r.Attempts > 2 && r.Failing == 0 {
			r.Failing, r.Reason = now.UnixMilli(), notSince
		}
		if r.quick() {
			r.NextAt = nextLook(*r, now).UnixMilli()
		}
		if r.Attempts <= 2 {
			r.Failing, r.Reason = 0, ""
		}
	}
	return send
}

// refusedForGood reports an answer that no retry changes.
func refusedForGood(err error) bool {
	s := statusOf(err)
	return s == 400 || s == 413 || s == 422
}

// statusOf is the HTTP status the store answered with, 0 for no answer.
func statusOf(err error) int {
	var api *gitloom.APIError
	if errors.As(err, &api) {
		return api.Status
	}
	return 0
}

// refused filters the rows once more, then finds the one GitLoom will not take
// and sets it aside, or finds it room if the document is only too long. rows
// are those that were sent, all every row of the document, and base what they
// were folded onto.
func (o *outbox) refused(ctx context.Context, g *gitloomBackend, rows, all []row, due store.MemoryOutboxRow, base *gitloom.StoredMemory, cause error) error {
	now := o.now().UnixMilli()
	changed := false
	var out []row
	for _, r := range rows {
		if r.Status == store.OutboxPosted && (r.adds() || r.ID != due.ID) {
			continue
		}
		if clean := safety.Mask(r.entry.Content); clean != r.entry.Content {
			r.entry.Content, changed = clean, true
			raw, err := json.Marshal(r.entry)
			if err != nil {
				return err
			}
			r.Entry = string(raw)
		}
		r.NextAt = now
		out = append(out, r)
	}
	switch {
	case changed:
	case len(out) > 1:
		for i := range out {
			out[i].Alone = 1
		}
	default:
		if len(out) == 0 { // only rows it took before: nothing here to blame
			return o.failed(rows, cause)
		}
		if statusOf(cause) == 413 {
			if done, err := o.makeRoom(ctx, g, out[0], all, due, base); done || err != nil {
				return err
			}
		}
		out[0].Status, out[0].DoneAt, out[0].Failing, out[0].Reason = store.OutboxQuarantined, now, 0, clipText(cause.Error(), 300)
		o.log.Error("memory: GitLoom refused a write for good; it is kept in quarantine",
			zap.String("id", out[0].ID), zap.String("path", due.Path), zap.Error(cause))
	}
	return o.save(out)
}

// makeRoom sends a row that a document is too long for another way: a new fact
// goes to the document's next part, and a removal is left to the store, which
// can cut a section without being sent the rest. done is false when there is
// no other way.
func (o *outbox) makeRoom(ctx context.Context, g *gitloomBackend, r row, all []row, due store.MemoryOutboxRow, base *gitloom.StoredMemory) (done bool, err error) {
	if !r.adds() {
		if _, _, ok := splitSectionPath(r.entry.ID); !ok {
			return false, nil
		}
		err := g.client.Forget(ctx, []string{r.entry.ID}, &gitloom.WriteOptions{Namespace: g.cfg.Namespace})
		if err != nil && !isAbsent(err) {
			return true, o.failed([]row{r}, err)
		}
		return true, o.sent([]row{r}, nil, r.MemoryOutboxRow)
	}
	if r.Kind == rowWhole || base == nil {
		return false, nil // too long by itself
	}
	if left, _ := removeFacts(base.Content, r.was); strings.TrimSpace(left) == "" {
		return false, nil
	}
	first, part := r.Path, 1
	if r.Kind == rowPart || IsLoopLogPath(r.Path) {
		first, part = partOf(r.Path)
	}
	g.logPartFull(first, part)
	next := logPart(first, g.openLogPart(first))
	if part >= maxLogParts {
		return false, nil
	}
	// The other facts waiting for this document find it as full.
	move := []row{r}
	for _, u := range all {
		if u.ID != r.ID && u.Status == store.OutboxPending && u.Alone == alone && u.adds() && len(u.was) == 0 && u.Kind == r.Kind {
			move = append(move, u)
		}
	}
	for _, u := range move {
		var rest []store.MemoryOutboxRow
		if len(u.was) > 0 {
			// What it takes the place of still has to leave the full part.
			gone := u.MemoryOutboxRow
			entry, err := json.Marshal(MemoryEntry{ID: u.entry.ID})
			if err != nil {
				return true, err
			}
			gone.ID, gone.Kind, gone.Entry, gone.Status = outboxID+uuid.New().String(), rowFact, string(entry), store.OutboxPending
			gone.Alone, gone.Attempts, gone.Failing, gone.Reason, gone.NextAt = together, 0, 0, "", o.now().UnixMilli()
			rest = append(rest, gone)
			u.Old = "[]"
		}
		if u.entry.Role == roleEdit {
			// It took its tags from the document it was in.
			u.entry.Role, u.entry.Tags = "system", slices.DeleteFunc(slices.Clone(userTags(base)), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })
		}
		entry, err := json.Marshal(u.entry)
		if err != nil {
			return true, err
		}
		u.Path, u.Kind, u.Entry, u.Status = next, rowPart, string(entry), store.OutboxPending
		u.Alone, u.Attempts, u.NextAt = together, 0, o.now().UnixMilli()
		if err := o.db.MoveMemoryOutbox(u.MemoryOutboxRow, rest, sourceRows(u.Namespace, next, u.body(), u.entry.Source, o.now())); err != nil {
			return true, ofDB{err}
		}
		for fact := range hashesOf(textsOf(u.body())) { // its marks go with it
			from, to := docKey(u.Namespace, due.Path), docKey(u.Namespace, next)
			if err := o.db.MoveSaid(saidID(from, fact), saidID(to, fact), from, to, next, fact); err != nil {
				return true, ofDB{err}
			}
		}
	}
	o.changed()
	o.log.Info("memory: a document is full; its new facts go to a new part", zap.String("path", due.Path), zap.String("part", next))
	return true, nil
}

// failed sets the rows' next try after GitLoom did not answer as it should.
func (o *outbox) failed(rows []row, cause error) error {
	o.failures++
	now := o.now()
	for i := range rows {
		r := &rows[i]
		r.Attempts++
		r.NextAt, r.Reason = now.Add(tries(r.Attempts)).UnixMilli(), clipText(cause.Error(), 300)
		if r.Failing == 0 {
			r.Failing = now.UnixMilli()
		}
	}
	if err := o.save(rows); err != nil {
		return err
	}
	return cause
}

func (o *outbox) save(rows []row) error {
	if len(rows) == 0 {
		return nil
	}
	out := make([]store.MemoryOutboxRow, len(rows))
	for i, r := range rows {
		out[i] = r.MemoryOutboxRow
	}
	if err := o.db.UpdateMemoryOutbox(out...); err != nil {
		o.changed()
		return ofDB{err}
	}
	o.patch(out)
	return nil
}

// patch brings the cache up to date with rows just written, so that a pass over
// hundreds of documents does not read every row again after each. Where a row
// is not as the cache has it but for its state, the cache is dropped.
func (o *outbox) patch(rows []store.MemoryOutboxRow) {
	o.cmu.Lock()
	defer o.cmu.Unlock()
	o.epoch++                                                      // a read under way may be from before
	at := map[string]map[string]map[string]store.MemoryOutboxRow{} // by namespace, document and id
	for _, r := range rows {
		if at[r.Namespace] == nil {
			at[r.Namespace] = map[string]map[string]store.MemoryOutboxRow{}
		}
		if at[r.Namespace][r.Path] == nil {
			at[r.Namespace][r.Path] = map[string]store.MemoryOutboxRow{}
		}
		at[r.Namespace][r.Path][r.ID] = r
	}
	for ns, docs := range at {
		held, ok := o.cache[ns]
		if !ok {
			continue
		}
		for path, now := range docs {
			var kept []row
			for _, c := range held[path] {
				r, ok := now[c.ID]
				if !ok {
					kept = append(kept, c)
					continue
				}
				delete(now, c.ID)
				if r.Kind != c.Kind || r.Entry != c.Entry || r.Old != c.Old {
					switch r.Status {
					case store.OutboxPending, store.OutboxPosted, store.OutboxQuarantined:
						o.cache = map[string]map[string][]row{}
						return
					}
				}
				switch r.Status {
				case store.OutboxPending, store.OutboxPosted, store.OutboxQuarantined:
					c.MemoryOutboxRow = r
					kept = append(kept, c)
				}
			}
			if len(now) > 0 { // a row that was in another document, or is new here
				o.cache = map[string]map[string][]row{}
				return
			}
			if held[path] = kept; len(kept) == 0 {
				delete(held, path)
			}
		}
	}
}

// place gives a loop's line the first part of its log with room for it, as
// writeLog does.
func (o *outbox) place(ctx context.Context, g *gitloomBackend, due store.MemoryOutboxRow) error {
	rows := readRows([]store.MemoryOutboxRow{due})
	if len(rows) == 0 {
		return nil
	}
	r := rows[0]
	for part := g.openLogPart(r.Path); part <= maxLogParts; part++ {
		path := logPart(r.Path, part)
		doc, err := g.current(ctx, path)
		if err != nil && !isAbsent(err) {
			return o.failed(rows, err)
		}
		if err == nil && doc != nil && len(doc.Content)+len(r.body())+120 > logDocCap && !strings.Contains(doc.Content, r.body()) {
			g.logPartFull(r.Path, part)
			continue
		}
		r.Path, r.Kind, r.NextAt = path, rowFact, o.now().UnixMilli()
		return o.save([]row{r})
	}
	return o.failed(rows, fmt.Errorf("%s has %d full parts; refusing to start another", r.Path, maxLogParts))
}

// tidy tells, once an hour, of a store that has taken nothing for an hour, or
// of a write that is stuck for a day while others arrive, and drops old rows.
func (o *outbox) tidy(now time.Time) {
	if _, _, failing, _, err := o.db.MemoryOutboxCounts(); err == nil && failing > 0 && now.Sub(o.toldAt) >= stuckTime {
		since := time.UnixMilli(failing)
		var seen time.Time
		for _, l := range o.lanes {
			seen = laterOf(seen, l.seen)
		}
		switch stuck := now.Sub(since); {
		case stuck >= stuckTime && now.Sub(seen) >= stuckTime:
			o.toldAt = now
			o.log.Error("memory: writes have not reached GitLoom for over an hour", zap.Time("since", since))
			o.tellTrouble(troubleDown, "Writes to GitLoom have not arrived for over an hour")
		case stuck >= stuckRow:
			o.toldAt = now
			o.log.Error("memory: a write has not reached GitLoom for over a day, though others do", zap.Time("since", since))
			o.tellTrouble(troubleStuck, "A change to memory has not arrived at GitLoom for over a day, though others do")
		}
	}
	if now.Sub(o.pruned) >= time.Hour {
		o.pruned = now
		if err := o.db.PruneMemoryOutbox(now.Add(-keepDone).UnixMilli()); err != nil {
			o.log.Warn("memory: could not prune the outbox", zap.Error(err))
		}
	}
}

func (o *outbox) status() (OutboxStatus, error) {
	st := OutboxStatus{On: o.accept}
	unsaved, refused, failing, _, err := o.db.MemoryOutboxCounts()
	if err != nil {
		return st, err
	}
	st.Unsaved, st.Quarantined = unsaved, refused
	if st.Ended, err = o.db.EndedMemory(); err != nil {
		return st, err
	}
	if failing > 0 {
		st.StuckSince = time.UnixMilli(failing)
	}
	rows, err := o.db.QuarantinedMemory(20)
	for _, r := range rows {
		st.Quarantine = append(st.Quarantine, r.ID+" "+r.Path+": "+r.Reason)
	}
	return st, err
}

// holding counts the pending removals that wait for their replacement. look
// makes those replacements due, so that the next pass looks for them.
func (o *outbox) holding(look bool) (n int, err error) {
	o.step.Lock()
	defer o.step.Unlock()
	queues, err := o.db.MemoryOutboxQueues()
	if err != nil {
		return 0, err
	}
	for _, q := range queues {
		rows, err := o.unsaved(q.Namespace)
		if err != nil {
			return 0, err
		}
		by := map[string]bool{}
		for _, r := range rows {
			if r.Status != store.OutboxPending {
				continue
			}
			wait, _, err := o.waits(r, nil)
			if err != nil {
				return 0, err
			}
			if wait {
				n++
				by[r.entry.After] = true
			}
		}
		if !look {
			continue
		}
		var due []row
		for _, r := range rows {
			if by[r.ID] && r.Status == store.OutboxPosted {
				r.NextAt = o.now().UnixMilli()
				due = append(due, r)
			}
		}
		if len(due) > 0 {
			if err := o.save(due); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

// flush sends everything that waits, now. Posted rows are left to be checked,
// and so is a removal until its replacement is: it keeps in the database.
func (o *outbox) flush(ctx context.Context) error {
	looked := false
	for last, idle := -1, 0; ctx.Err() == nil; {
		n, err := o.db.WaitingMemory()
		if err != nil || n == 0 {
			return err
		}
		if idle++; n != last {
			last, idle = n, 0
		} else if held, err := o.holding(!looked); err != nil || held == n && looked {
			return err
		} else if held == n {
			looked = true
		}
		if idle > flushTries+n { // rows sent one by one take a pass each
			return fmt.Errorf("memory: %d writes are still waiting and none can be sent", n)
		}
		if _, err := o.pass(ctx, true); err != nil {
			return fmt.Errorf("memory: %d writes are still waiting for GitLoom: %w", n, err)
		}
	}
	return ctx.Err()
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// overlay leads a search's results with the queued facts that answer it. What
// is queued to go has already been left out (asKnown).
func (o *outbox) overlay(namespace, query string, topK int, res []SearchResult, opts SearchOpts) []SearchResult {
	rows, err := o.unsaved(namespace)
	if err != nil {
		o.log.Warn("memory: could not read what is queued; showing what is stored", zap.Error(err))
	}
	if len(rows) == 0 {
		return res
	}
	var fresh []SearchResult
	for _, e := range queuedEntries(rows) {
		score := matchScore(query, e.Content+" "+strings.Join(e.Tags, " "))
		if score < minMatch || !tagged(e.Tags, opts) || slices.ContainsFunc(res, func(r SearchResult) bool { return strings.Contains(r.Entry.Content, e.Content) }) {
			continue
		}
		fresh = append(fresh, SearchResult{Entry: e, Score: score, Excerpt: truncate(e.Content, 200)})
	}
	slices.SortFunc(fresh, byScore)
	out := append(opts.within(fresh), res...)
	if topK > 0 && len(out) > topK {
		out = out[:topK]
	}
	return out
}

// queuedEntries are the facts the rows leave in memory, oldest first.
func queuedEntries(rows []row) []MemoryEntry {
	var out []MemoryEntry
	gone := map[string]bool{}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if h := r.Path + factHash(r.body()); r.adds() && !gone[h] {
			gone[h] = true
			e := r.entry
			e.ID, e.Role, e.Content, e.CreatedAt, e.path = r.ID, RoleGitLoom, r.body(), time.UnixMilli(r.CreatedAt), r.Path
			if r.Kind == rowAnswer {
				e.ID = r.Path
			}
			out = append(out, e)
		}
		for h := range hashesOf(r.was) {
			gone[r.Path+h] = true
		}
	}
	slices.Reverse(out)
	return out
}

// minMatch is the share of a query's words a queued fact or note must hold to
// answer it.
const minMatch = 0.34

// matchScore is the share of the query's words that text holds.
func matchScore(query, text string) float64 {
	words := extractKeywords(query)
	if len(words) == 0 {
		return 0
	}
	have := map[string]bool{}
	for _, w := range extractKeywords(text) {
		have[w] = true
	}
	n := 0
	for _, w := range words {
		if have[w] {
			n++
		}
	}
	return float64(n) / float64(len(words))
}

// tagged applies a search's tag filter.
func tagged(tags []string, o SearchOpts) bool {
	have := map[string]bool{}
	for _, t := range tags {
		have[cleanTag(t)] = true
	}
	has := func(t string) bool { return have[cleanTag(t)] }
	return (len(o.Tags) == 0 || slices.ContainsFunc(o.Tags, has)) && !slices.ContainsFunc(o.TagsAll, func(t string) bool { return !has(t) })
}

// forgetQueued removes facts through the outbox. done is false for a handle it
// cannot match to facts by their text, which goes to the store directly.
func (m *Manager) forgetQueued(ctx context.Context, g *gitloomBackend, out *outbox, handle string) (done bool, err error) {
	path, was, err := m.queuedTarget(ctx, g, out, handle)
	if err != nil || path == "" {
		return err != nil, err
	}
	e := MemoryEntry{ID: handle, Urgency: asked(ctx), After: waitingFor(ctx)}
	if isOld(handle, path) {
		e.ID = path
	}
	if e.After != "" {
		by, ok, err := out.byID(e.After)
		if err != nil {
			return true, err
		}
		says := by.added()
		switch {
		case ok && by.Status == store.OutboxSaved:
			e.After, says = "", by.was // in the store already; was: the hashes of what it added
		case !ok || len(says) == 0 || by.Status != store.OutboxPending && by.Status != store.OutboxPosted:
			return true, fmt.Errorf("%w: nothing on its way takes the place of %s", ErrKept, handle)
		}
		if by.Path == path && slices.ContainsFunc(was, func(w string) bool { return hashesOf(says)[factHash(w)] }) {
			return true, fmt.Errorf("%w: what takes its place says what %s says", ErrKept, handle)
		}
		if e.After != "" {
			e.AfterAt, e.AfterSays = by.Path, hashedFacts(says)
		}
	}
	_, err = out.queue(m.namespace, m.agentID, rowFact, path, e, was, nil)
	return true, err
}

// queuedTarget is the document a handle is in and the facts it names there.
// path is empty when they cannot be told apart by their text.
func (m *Manager) queuedTarget(ctx context.Context, g *gitloomBackend, out *outbox, handle string) (path string, was []string, err error) {
	if out == nil {
		// Nothing is queued, and so no handle is a row's.
	} else if r, ok, err := out.byID(handle); err != nil {
		return "", nil, err
	} else if ok && r.empty() {
		e, err := g.savedAs(ctx, r)
		if err == nil && e == nil {
			err = fmt.Errorf("%w: %s", ErrNotStored, handle)
		}
		if err != nil {
			return "", nil, err
		}
		return r.Path, textsOf(e.Content), nil
	} else if ok {
		return r.Path, r.added(), nil
	}
	if strings.HasPrefix(handle, outboxID) {
		return "", nil, fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	if path, was, moved, err := m.oldTarget(ctx, g, handle); err != nil || moved {
		return path, was, err
	}
	e, err := g.load(ctx, handle)
	if err != nil {
		return "", nil, err
	}
	if e == nil {
		return "", nil, fmt.Errorf("%w: %s", ErrNotStored, handle)
	}
	file, _, isSection := strings.Cut(handle, "#")
	header := ""
	if isSection {
		// The section the handle names, by its header: another section may
		// say the same words, and it is not this one.
		sec, err := g.client.Get(ctx, handle, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
		if err != nil {
			return "", nil, err // without it, every section with these words would go
		}
		if sec == nil {
			return "", nil, fmt.Errorf("%w: %s", ErrNotStored, handle)
		}
		header = sec.Title
	}
	doc, err := g.load(ctx, file)
	if err != nil {
		return "", nil, err
	}
	if doc == nil {
		return "", nil, nil
	}
	if isSection && header != "" {
		// Only the one section: another may have the same address.
		body, _, err := section(ctx, handle, doc.Content, header, e.Content)
		if err != nil {
			return "", nil, err
		}
		e = &MemoryEntry{Content: body}
	}
	for _, f := range splitFacts(e.Content) {
		was = append(was, sectionFact(header, f.text()))
	}
	if _, found := removeFacts(doc.Content, was); !found {
		return "", nil, nil
	}
	return file, was, nil
}

// byID is a queued row by its handle, also once it is saved.
func (o *outbox) byID(id string) (row, bool, error) {
	if !strings.HasPrefix(id, outboxID) {
		return row{}, false, nil
	}
	rows, err := o.db.MemoryOutboxByID(id)
	got := readRows(rows)
	if err != nil || len(got) == 0 || !got[0].adds() && !got[0].empty() {
		return row{}, false, err
	}
	return got[0], true, nil
}

// searchRemote is the store's answer with what is on its way to the store and
// what expires, which the store does not hold.
func (m *Manager) searchRemote(ctx context.Context, query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	res, err := m.remote.search(ctx, query, topK, opts)
	if err != nil {
		return res, err
	}
	return m.withNotes(ctx, query, topK, m.withQueued(query, topK, res, opts), opts), nil
}
