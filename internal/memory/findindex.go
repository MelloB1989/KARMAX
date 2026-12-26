package memory

import (
	"context"
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// The local find index: every note (a section of a document) of the memory
// store, with the words, numbers and work item of each, so that reading can
// add the notes search ranks too low or cuts from a long file. A copy of the
// store: filled in the background, rebuilt from the store when lost, and kept
// up with KARMAX's own writes and forgets and, at each sync, with everything
// else (edits, deletions) the store shows.

const (
	// findSyncEvery is how often the index asks the store what changed.
	findSyncEvery = 10 * time.Minute
	// findFetchPause spaces the reads of a fill, so the store is not flooded.
	findFetchPause = 50 * time.Millisecond
	// findCommonFrom is the size of index from which the commonest words are
	// not scored.
	findCommonFrom = 1000
	// bm25 constants.
	bm25K1, bm25B = 1.2, 0.75
	// findDocNotes is the most notes of one document a read adds.
	findDocNotes = 2
)

// findNote is one note of the index.
type findNote struct {
	doc, fact     string // document path, factHash of its text
	header, body  string
	seq           int
	words         map[string]int
	length        int
	refs          []numRef
	headerDay     time.Time // the day its header names, zero for none
	docUpdated    time.Time
	saidCache     time.Time // from memory_sources, filled at index time
	precise       bool      // saidCache has a time of day
	item          string    // the work item it was said in, "" for none
	sourcesLoaded bool
}

func (n *findNote) text() string { return docFact{n.header, n.body}.text() }

func (n *findNote) key() string { return n.doc + "\x00" + n.fact }

// said is when the note was said or written: the time its source gives, with
// the time of day, else the day its header names, else when its document last
// changed.
func (n *findNote) said() time.Time {
	switch {
	case !n.saidCache.IsZero():
		return n.saidCache
	case !n.headerDay.IsZero():
		return n.headerDay
	}
	return n.docUpdated
}

// finder is the index of one namespace.
type finder struct {
	db  *store.Store
	ns  string // the store's namespace name for memory_sources: docKey's
	log *zap.Logger

	mu      sync.RWMutex
	notes   map[string]*findNote         // by key
	docs    map[string][]string          // doc → note keys
	updated map[string]time.Time         // doc → when the store said it changed
	post    map[string]map[*findNote]int // word → note → count
	nums    map[string][]string          // number → note keys
	items   map[string][]string          // work item → note keys
	scopes  map[string]bool              // scopes some number names explicitly
	total   int                          // words in all notes
	ready   bool                         // loaded from the database

	dirty chan string
	first chan struct{} // closed once the background's first sync is over
	// filling holds one load or sync at a time: the background's and a
	// measurement's.
	filling sync.Mutex
}

func newFinder(db *store.Store, namespace string, log *zap.Logger) *finder {
	return &finder{db: db, ns: namespace, log: log, dirty: make(chan string, 256), first: make(chan struct{}), notes: map[string]*findNote{},
		docs: map[string][]string{}, updated: map[string]time.Time{}, post: map[string]map[*findNote]int{},
		nums: map[string][]string{}, items: map[string][]string{}, scopes: map[string]bool{}}
}

// touched marks a document KARMAX just wrote or forgot, to index it again.
func (f *finder) touched(doc string) {
	if f == nil {
		return
	}
	select {
	case f.dirty <- doc:
	default: // the next sync sees it
	}
}

// load reads the index from the database.
func (f *finder) load() error {
	f.filling.Lock()
	defer f.filling.Unlock()
	docs, err := f.db.FindDocs(f.ns)
	if err != nil {
		return err
	}
	notes, err := f.db.FindNotes(f.ns)
	if err != nil {
		return err
	}
	by := map[string][]store.FindNote{}
	for _, n := range notes {
		by[n.Doc] = append(by[n.Doc], n)
	}
	inDB := map[string]bool{}
	for _, d := range docs {
		inDB[d.Doc] = true
		f.mu.RLock()
		was, have := f.updated[d.Doc]
		same := have && len(f.docs[d.Doc]) == len(by[d.Doc])
		f.mu.RUnlock()
		if same && was.Equal(time.Unix(d.Updated, 0)) {
			continue // as it was loaded
		}
		f.set(d.Doc, time.Unix(d.Updated, 0), by[d.Doc])
	}
	// What another process dropped from the database goes here too.
	f.mu.RLock()
	var gone []string
	for doc := range f.updated {
		if !inDB[doc] {
			gone = append(gone, doc)
		}
	}
	f.mu.RUnlock()
	for _, doc := range gone {
		f.set(doc, time.Time{}, nil)
	}
	f.mu.Lock()
	f.ready = true
	f.mu.Unlock()
	return nil
}

// stillHeld are the notes of ns the database still holds. A deleted message's
// words are taken out of it (store.ScrubWords), maybe by another process: a
// note dropped there is dropped here too, and its document is built again.
func (f *finder) stillHeld(ns []*findNote) []*findNote {
	byDoc := map[string][]string{}
	for _, n := range ns {
		byDoc[n.doc] = append(byDoc[n.doc], n.fact)
	}
	held := map[string]map[string]bool{}
	for doc, facts := range byDoc {
		h, err := f.db.FindNotesHeld(f.ns, doc, facts)
		if err != nil {
			return nil // nothing is shown that cannot be checked
		}
		held[doc] = h
	}
	var out []*findNote
	for _, n := range ns {
		if held[n.doc][n.fact] {
			out = append(out, n)
			continue
		}
		f.forgetNote(n)
		f.touched(n.doc)
	}
	return out
}

// forgetNote drops one note from memory, as the database dropped it.
func (f *finder) forgetNote(n *findNote) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := n.key()
	if f.notes[k] != n {
		return
	}
	f.unpost(n)
	delete(f.notes, k)
	f.docs[n.doc] = slices.DeleteFunc(f.docs[n.doc], func(x string) bool { return x == k })
	f.updated[n.doc] = time.Time{}
}

// notesOf splits a document into the rows of its notes.
func notesOf(doc, content string) []store.FindNote {
	text, _, _ := strings.Cut(content, relationMark)
	var out []store.FindNote
	for i, x := range splitFacts(text) {
		if strings.TrimSpace(x.text()) == "" {
			continue
		}
		out = append(out, store.FindNote{Doc: doc, Fact: factHash(x.text()), Seq: i, Header: x.header, Body: x.body})
	}
	return out
}

// index puts one document, as the store now has it, into the index and the
// database. An empty content drops it.
func (f *finder) index(doc, content string, updated time.Time) error {
	if strings.TrimSpace(content) == "" || !findable(doc) {
		f.set(doc, time.Time{}, nil)
		return f.db.DropFindDoc(f.ns, doc)
	}
	rows := notesOf(doc, content)
	sources := f.sourcesOf(doc)
	for i := range rows {
		rows[i].Links = eventLinks(sources[rows[i].Fact])
	}
	if err := f.db.PutFindDoc(f.ns, store.FindDoc{Doc: doc, Updated: updated.Unix(), IndexedAt: time.Now().Unix()}, rows); err != nil {
		return err
	}
	f.set(doc, updated, rows)
	return nil
}

// findable is a document the index holds: not the facts' own answers, which
// their rules show, and not a loop's log.
func findable(doc string) bool {
	return doc != "" && !IsFactPath(doc) && !IsLoopLogPath(doc)
}

// set replaces one document's notes in memory; nil rows removes it.
func (f *finder) set(doc string, updated time.Time, rows []store.FindNote) {
	sources := f.sourcesOf(doc)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range f.docs[doc] {
		f.unpost(f.notes[k])
		delete(f.notes, k)
	}
	delete(f.docs, doc)
	delete(f.updated, doc)
	if rows == nil {
		return
	}
	f.updated[doc] = updated
	loc := OperatorLocation()
	for _, r := range rows {
		n := &findNote{doc: doc, fact: r.Fact, header: r.Header, body: r.Body, seq: r.Seq, docUpdated: updated}
		if _, dup := f.notes[n.key()]; dup {
			continue
		}
		n.headerDay = headerDay(r.Header, loc)
		n.words = map[string]int{}
		for _, w := range findWords(n.text()) {
			n.words[w]++
			n.length++
		}
		n.refs = numRefs(n.text())
		for _, s := range sources[r.Fact] {
			if at := s.At; at.After(n.saidCache) {
				n.saidCache, n.precise = at, true
			}
			if s.Item != "" {
				n.item = s.Item
			}
		}
		f.post1(n)
		f.notes[n.key()] = n
		f.docs[doc] = append(f.docs[doc], n.key())
	}
}

func (f *finder) post1(n *findNote) {
	k := n.key()
	for w, c := range n.words {
		if f.post[w] == nil {
			f.post[w] = map[*findNote]int{}
		}
		f.post[w][n] = c
	}
	f.total += n.length
	for _, r := range n.refs {
		f.nums[r.num] = append(f.nums[r.num], k)
		if r.scope != "" && (r.kind == "" || r.kind == "key") {
			f.scopes[r.scope] = true
			f.scopes[lastPart(r.scope)] = true
		}
	}
	if n.item != "" {
		f.items[n.item] = append(f.items[n.item], k)
	}
}

func (f *finder) unpost(n *findNote) {
	if n == nil {
		return
	}
	k := n.key()
	for w := range n.words {
		if delete(f.post[w], n); len(f.post[w]) == 0 {
			delete(f.post, w)
		}
	}
	f.total -= n.length
	for _, r := range n.refs {
		f.nums[r.num] = slices.DeleteFunc(f.nums[r.num], func(x string) bool { return x == k })
	}
	if n.item != "" {
		f.items[n.item] = slices.DeleteFunc(f.items[n.item], func(x string) bool { return x == k })
	}
}

// sourcesOf are where the facts of doc came from, by factHash, from
// memory_sources: the time each was said, to the minute, and its work item.
func (f *finder) sourcesOf(doc string) map[string][]Source {
	rows, err := f.db.MemorySources([]string{docKey(f.ns, doc)})
	if err != nil {
		return nil
	}
	out := map[string][]Source{}
	for _, r := range rows {
		var s Source
		if json.Unmarshal([]byte(r.Source), &s) != nil {
			continue
		}
		if s.At.IsZero() && r.At > 0 {
			s.At = time.UnixMilli(r.At) // when it was written
		}
		out[r.Fact] = append(out[r.Fact], s)
	}
	return out
}

// eventLinks are the ids the events of the messages a note was said in may
// have, as comms gives them (comms.InboundEventID, with and without the chat).
func eventLinks(from []Source) []string {
	var out []string
	for _, s := range from {
		if s.MessageID == "" || s.Account == "" || strings.ContainsAny(s.MessageID+s.Account+s.Chat, " ") {
			continue
		}
		out = append(out, "comms:"+s.Account+":"+s.MessageID)
		if s.Chat != "" {
			out = append(out, "comms:"+s.Account+":"+s.Chat+"/"+s.MessageID)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

var headerDayRe = regexp.MustCompile(`^\s*(\d{4}-\d{2}-\d{2})`)

// headerDay is the day a section's header starts with, as KARMAX writes it.
func headerDay(header string, loc *time.Location) time.Time {
	m := headerDayRe.FindStringSubmatch(strings.TrimLeft(header, "# "))
	if m == nil {
		return time.Time{}
	}
	d, err := time.ParseInLocation("2006-01-02", m[1], loc)
	if err != nil {
		return time.Time{}
	}
	return d
}

// findStop are words too common to find anything by.
var findStop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an the and or but if of to in on at by for from with without into onto
		is are was were be been being am do does did done have has had having it its this that these those
		i me my we our you your he him his she her they them their what which who whom whose when where why how
		not no yes so as than then there here all any each some such can could will would shall should may might
		must about after before over under again more most very just also only own same too up down out off`) {
		findStop[w] = true
	}
}

func stopword(w string) bool { return findStop[w] }

// findWords are a text's words as the index counts them.
func findWords(text string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) >= 2 && !findStop[w] {
			out = append(out, w)
		}
	}
	return out
}

// best are the n notes that best match words, by BM25, among those that hold at
// least a third of them.
func (f *finder) best(words []string, n int, skip func(*findNote) bool) []*findNote {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if len(f.notes) == 0 || len(words) == 0 {
		return nil
	}
	words = slices.Compact(slices.Sorted(slices.Values(words)))
	all := float64(len(f.notes))
	avg := float64(f.total) / all
	// In a large index a word in more than half the notes tells them apart
	// hardly at all, and costs a pass over most of them: it is not scored.
	var used []string
	for _, w := range words {
		if p := len(f.post[w]); p > 0 && (all < findCommonFrom || float64(p) <= all/2) {
			used = append(used, w)
		}
	}
	type scored struct {
		n     *findNote
		score float64
		hits  int
	}
	score := map[*findNote]*scored{}
	for _, w := range used {
		p := f.post[w]
		idf := math.Log(1 + (all-float64(len(p))+0.5)/(float64(len(p))+0.5))
		for x, c := range p {
			s := score[x]
			if s == nil {
				s = &scored{n: x}
				score[x] = s
			}
			tf := float64(c)
			s.score += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*float64(x.length)/avg))
			s.hits++
		}
	}
	need := max(1, (len(used)+2)/3)
	better := func(a, b *scored) bool {
		if a.score != b.score {
			return a.score > b.score
		}
		return a.n.key() < b.n.key()
	}
	// The n best, no more than findDocNotes of one document: a long one
	// holds many notes in the question's words, and would take them all.
	var top []*scored
	for _, s := range score {
		if s.hits >= need && !skip(s.n) {
			top = append(top, s)
		}
	}
	slices.SortFunc(top, func(a, b *scored) int {
		if better(a, b) {
			return -1
		}
		return b2i(better(b, a))
	})
	of := map[string]int{}
	top = slices.DeleteFunc(top, func(s *scored) bool {
		of[s.n.doc]++
		return of[s.n.doc] > findDocNotes
	})
	top = top[:min(n, len(top))]
	out := make([]*findNote, 0, n)
	for _, s := range top {
		out = append(out, s.n)
	}
	return out
}

// numbered are the n newest notes that name the thing a question's number
// names.
func (f *finder) numbered(q []numRef, n int, skip func(*findNote) bool) []*findNote {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var out []*findNote
	seen := map[string]bool{}
	for _, r := range q {
		if r.scope != "" && !strings.Contains(r.scope, "/") && !f.scopes[r.scope] {
			r.scope = "" // a word beside the number, and no repository or project
		}
		for _, k := range f.nums[r.num] {
			x := f.notes[k]
			if seen[k] || skip(x) || !slices.ContainsFunc(x.refs, func(nr numRef) bool { return sameThing(r, f.known(nr), x.text()) }) {
				continue
			}
			seen[k] = true
			out = append(out, x)
		}
	}
	newest(out)
	return out[:min(n, len(out))]
}

// known is a number's scope only when it is a scope: see scopeNear.
func (f *finder) known(r numRef) numRef {
	if r.scope != "" && r.kind != "" && r.kind != "key" && !strings.Contains(r.scope, "/") && !f.scopes[r.scope] {
		r.scope = ""
	}
	return r
}

// ofItem is the newest note of a work item.
func (f *finder) ofItem(item string, skip func(*findNote) bool) *findNote {
	f.mu.RLock()
	defer f.mu.RUnlock()
	var all []*findNote
	for _, k := range f.items[item] {
		if x := f.notes[k]; !skip(x) {
			all = append(all, x)
		}
	}
	if len(all) == 0 {
		return nil
	}
	newest(all)
	return all[0]
}

// itemOf is the work item of a note of doc whose text is fact, "" for none.
func (f *finder) itemOf(doc, fact string) string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if x := f.notes[doc+"\x00"+fact]; x != nil {
		return x.item
	}
	return ""
}

// newest orders notes newest first, by when they were said, then by place.
func newest(ns []*findNote) {
	slices.SortStableFunc(ns, func(a, b *findNote) int {
		if c := b.said().Compare(a.said()); c != 0 {
			return c
		}
		if a.doc == b.doc {
			return b.seq - a.seq
		}
		return strings.Compare(a.doc, b.doc)
	})
}

// run keeps the index: it loads what the database holds, fills it from the
// store, and then follows KARMAX's own writes at once and the store's other
// changes at each sync.
func (f *finder) run(ctx context.Context, g *gitloomBackend) {
	if err := f.load(); err != nil {
		f.log.Warn("memory: find: could not load the index; it is filled again", zap.Error(err))
	}
	sync := time.NewTimer(0)
	defer sync.Stop()
	begun := false
	for {
		select {
		case <-ctx.Done():
			return
		case doc := <-f.dirty:
			f.fetch(ctx, g, doc)
		case <-sync.C:
			if err := f.sync(ctx, g); err != nil {
				f.log.Warn("memory: find: could not sync the index", zap.Error(err))
			}
			if !begun {
				begun = true
				close(f.first)
			}
			sync.Reset(findSyncEvery)
		}
	}
}

// fetch indexes one document as the store has it now.
func (f *finder) fetch(ctx context.Context, g *gitloomBackend, doc string) {
	if !findable(doc) {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	m, err := g.client.Get(cctx, doc, &gitloom.RecallOptions{Namespace: g.cfg.Namespace})
	switch {
	case isAbsent(err):
		_ = f.index(doc, "", time.Time{})
	case err != nil:
		return // the next sync tries again
	default:
		updated := firstTime(m.UpdatedAt, m.CreatedAt, time.Now())
		if err := f.index(doc, m.Content, updated); err != nil {
			f.log.Warn("memory: find: could not index a document", zap.Error(err))
		}
	}
}

// sync brings the index level with the store: what is new or changed since it
// was indexed is read again, and what the store no longer has is dropped. One
// process fills a namespace at a time: another one, meanwhile, loads what that
// one wrote to the database.
func (f *finder) sync(ctx context.Context, g *gitloomBackend) error {
	claim := uuid.NewString()
	held, _ := json.Marshal(struct{ Claim string }{claim}) // as KVDeleteIf reads it
	won, _, err := f.db.KVClaim(findFillGroup, f.ns, string(held), findFillLease)
	if err != nil {
		return err
	}
	if !won {
		return f.load()
	}
	defer func() { _, _ = f.db.KVDeleteIf(findFillGroup, f.ns, claim) }()
	// What the database says first: a deletion another process took (or
	// this one, in the store) marks a document to be built again there.
	if err := f.load(); err != nil {
		return err
	}
	f.filling.Lock()
	defer f.filling.Unlock()
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	tree, err := g.client.Tree(cctx, &gitloom.TreeOptions{Namespace: g.cfg.Namespace, Depth: 8})
	cancel()
	if err != nil {
		if isNamespaceMissing(err) {
			return nil
		}
		return err
	}
	live := map[string]bool{}
	for _, n := range leafNodes(&tree.Tree, nil) {
		doc, _, _ := strings.Cut(n.Path, "#")
		live[doc] = true
	}
	f.mu.RLock()
	var gone []string
	for doc := range f.docs {
		if !live[doc] {
			gone = append(gone, doc)
		}
	}
	f.mu.RUnlock()
	for _, doc := range gone {
		_ = f.index(doc, "", time.Time{})
	}
	listed := f.changedSince(ctx, g)
	for doc := range live {
		if !findable(doc) {
			continue
		}
		f.mu.RLock()
		_, have := f.updated[doc]
		f.mu.RUnlock()
		l, changed := listed[doc]
		switch {
		case have && !changed:
			continue
		case changed && l.whole:
			// The listing brought it whole: no read of its own.
			if err := f.index(doc, l.content, l.updated); err != nil {
				f.log.Warn("memory: find: could not index a document", zap.Error(err))
			}
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(findFetchPause):
		}
		f.fetch(ctx, g, doc)
	}
	return nil
}

const (
	// findFillGroup holds, for each namespace, the process that fills it.
	findFillGroup = "memory_find_fill"
	// findFillLease is how long a fill holds its namespace; one that died
	// lets go of it after that.
	findFillLease = 30 * time.Minute
	// findListPage is how many documents one listing brings, and
	// findListChars the characters of their content it may carry: a
	// document the listing cuts is read on its own.
	findListPage  = 200
	findListChars = 200_000
)

// listed is a document as a listing of the store brought it.
type listed struct {
	content string
	updated time.Time
	whole   bool // not cut to fit the listing
}

// changedSince are the documents the store says changed after the index last
// saw them, with their content as the listing brought it: a listing by update
// time from the newest change the index knows, everything on the first fill.
func (f *finder) changedSince(ctx context.Context, g *gitloomBackend) map[string]listed {
	out := map[string]listed{}
	// From the newest change the index has seen, less a margin for clocks.
	f.mu.RLock()
	var since time.Time
	for _, t := range f.updated {
		if t.After(since) {
			since = t
		}
	}
	f.mu.RUnlock()
	newestSeen := time.Time{}
	if !since.IsZero() {
		newestSeen = since.Add(-time.Hour)
	}
	for {
		cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
		res, err := g.client.Recall(cctx, "", &gitloom.RecallOptions{Namespace: g.cfg.Namespace, Limit: findListPage, Tiers: allTiers,
			Since: newestSeen, TimeField: gitloom.TimeUpdated, MaxChars: findListChars, NoProvenance: true, NoRelations: true, NoContext: true})
		cancel()
		if err != nil || res == nil || len(res.Memories) == 0 {
			return out
		}
		before := newestSeen
		for _, m := range res.Memories {
			updated := firstTime(stamp(m.UpdatedAt, m.Updated), stamp(m.CreatedAt, m.Created))
			f.mu.RLock()
			was, have := f.updated[m.Path]
			f.mu.RUnlock()
			if !have || updated.After(was) {
				out[m.Path] = listed{content: m.Content, updated: updated, whole: !m.Excerpted && strings.TrimSpace(m.Content) != ""}
			}
			if updated.After(newestSeen) {
				newestSeen = updated
			}
		}
		if len(res.Memories) < findListPage || !newestSeen.After(before) {
			return out
		}
	}
}
