package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Where each fact came from.
//
// GitLoom keeps one document per subject, and a subject is talked about in
// many chats, so who may be told a fact cannot be a property of its document.
// It is kept per fact, in memory_sources, under a hash of the fact's text. The
// document carries one audience tag for readers that only see tags; once its
// facts come from different places, that tag is the operator's.
//
// A fact with no row came from somewhere unrecorded and is the operator's
// only. That is also what is left if this database is lost.

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:16])
}

// docKey names a document in memory_sources and memory_history; a section's
// handle names its document.
func docKey(namespace, handle string) string {
	file, _, _ := strings.Cut(handle, "#")
	return shortHash(namespace, file)
}

// hashedFact begins a fact that is kept as its hash only, where it is enough
// to find the fact again and its words are not to be kept.
const hashedFact = "\x00fact:"

// hashedFacts are facts without their words; factHash is the same for them.
func hashedFacts(texts []string) []string {
	out := make([]string, len(texts))
	for i, t := range texts {
		out[i] = hashedFact + factHash(t)
	}
	return out
}

// factHash is a fact's text without its spacing or the category prefix KARMAX
// puts on it.
func factHash(text string) string {
	if h, ok := strings.CutPrefix(text, hashedFact); ok {
		return h
	}
	_, text = sectionOf(text)
	text = WithoutFactMeta(text)
	return shortHash(strings.Join(strings.Fields(prefixRe.ReplaceAllString(text, "")), " "))
}

// docFact is one fact of a document: the opening text, which has no header,
// or a "## " section. meta is GitLoom's metadata line of the section (see
// factMeta), kept apart from body so that nothing compares or hashes it.
type docFact struct{ header, meta, body string }

// factMeta starts the one metadata line GitLoom keeps under a section header
// (structured facts). It goes with its section wherever the section goes, and
// is never part of the fact's words: not in a comparison, a hash, or what a
// model is shown.
const factMeta = "<!-- fact "

func isFactMeta(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), factMeta) }

// WithoutFactMeta is text without GitLoom's metadata lines, as a model or a
// comparison sees it.
func WithoutFactMeta(text string) string {
	if !strings.Contains(text, factMeta) {
		return text
	}
	lines := strings.Split(text, "\n")
	return strings.Join(slices.DeleteFunc(lines, isFactMeta), "\n")
}

// withMeta is doc with GitLoom's metadata line on the section that says body,
// which gets a header if it has none: the line stands under one.
func withMeta(doc, meta, body string, at time.Time, loc *time.Location) string {
	if meta == "" {
		return doc
	}
	facts := splitFacts(doc)
	for i, f := range facts {
		if f.meta != "" || factHash(f.text()) != factHash(body) {
			continue
		}
		if f.header == "" {
			f.header = sectionHeader(f.body, at, loc)
		}
		f.meta = meta
		facts[i] = f
		return joinFacts(facts)
	}
	return doc
}

func (f docFact) text() string {
	if f.body == "" {
		return f.header
	}
	return f.body
}

func splitFacts(doc string) []docFact {
	var out []docFact
	header, meta, body := "", "", []string{}
	flush := func() {
		if f := (docFact{header, meta, strings.TrimSpace(strings.Join(body, "\n"))}); f != (docFact{}) {
			out = append(out, f)
		}
	}
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(l, "## ") {
			flush()
			header, meta, body = strings.TrimSpace(strings.TrimPrefix(l, "## ")), "", nil
			continue
		}
		if meta == "" && header != "" && isFactMeta(l) && strings.TrimSpace(strings.Join(body, "")) == "" {
			meta = strings.TrimSpace(l)
			continue
		}
		body = append(body, l)
	}
	flush()
	return out
}

func joinFacts(facts []docFact) string {
	parts := make([]string, 0, 2*len(facts))
	for _, f := range facts {
		switch {
		case f.header != "" && f.meta != "":
			parts = append(parts, "## "+f.header+"\n"+f.meta)
		case f.header != "":
			parts = append(parts, "## "+f.header)
		}
		if f.body != "" {
			parts = append(parts, f.body)
		}
	}
	return strings.Join(parts, "\n\n")
}

// textsOf are a text's facts, as a document holding it would be split.
func textsOf(text string) []string {
	var out []string
	for _, f := range splitFacts(text) {
		out = append(out, f.text())
	}
	return out
}

func hashesOf(texts []string) map[string]bool {
	out := make(map[string]bool, len(texts))
	for _, t := range texts {
		out[factHash(t)] = true
	}
	return out
}

// inSection is a fact named by its section: it means that section, the one
// with this header, and not every section of the document with the same
// words. A handle that names a section ("file.md#slug") names it this way.
// factHash is the hash of its words alone, so everything that only counts
// facts still sees it as its words.
const inSection = "\x00in:"

// sectionFact is body named by the section header it stands under; a fact
// without a header is named by its words alone.
func sectionFact(header, body string) string {
	if header = strings.TrimSpace(header); header == "" || strings.HasPrefix(body, hashedFact) {
		return body
	}
	return inSection + header + "\n" + body
}

// sectionOf is the header a fact is named by ("" for none) and its words.
func sectionOf(text string) (header, body string) {
	rest, ok := strings.CutPrefix(text, inSection)
	if !ok {
		return "", text
	}
	header, body, _ = strings.Cut(rest, "\n")
	return header, body
}

// plainFacts are facts as words, without the section any of them names.
func plainFacts(was []string) []string {
	out := make([]string, len(was))
	for i, t := range was {
		_, out[i] = sectionOf(t)
	}
	return out
}

// factsNamed matches a document's facts against was: a fact named by its
// words takes every section with them, and one named by its section takes the
// sections with that header and those words only. Two sections the same in
// header and words are one fact told twice about one day, and go together.
func factsNamed(was []string) func(docFact) bool {
	all, one := map[string]bool{}, map[string]bool{}
	for _, t := range was {
		if header, _ := sectionOf(t); header != "" {
			one[sectionKey(header, t)] = true
		} else {
			all[factHash(t)] = true
		}
	}
	return func(f docFact) bool {
		return all[factHash(f.text())] || one[sectionKey(f.header, f.text())]
	}
}

// sectionKey is a fact under a header, as factsNamed tells it.
func sectionKey(header, text string) string {
	return strings.TrimSpace(header) + "\x00" + factHash(text)
}

// removeFacts is doc without these facts, and whether any was there.
func removeFacts(doc string, was []string) (string, bool) {
	if len(was) == 0 {
		return doc, false
	}
	facts := splitFacts(doc)
	kept := slices.DeleteFunc(slices.Clone(facts), factsNamed(was))
	if len(kept) == len(facts) {
		return doc, false
	}
	return joinFacts(kept), true
}

// replaceFacts puts body where the first of these facts stands and removes the
// rest; false when none is there.
func replaceFacts(doc string, was []string, body, header string) (string, bool) {
	gone, at := factsNamed(was), -1
	var out []docFact
	for i, f := range splitFacts(doc) {
		switch {
		case !gone(f):
			out = append(out, f)
		case at < 0:
			at = i
			now := docFact{header: header, meta: f.meta, body: body}
			if f.header == "" {
				now.header = ""
			}
			out = append(out, now)
		}
	}
	if at < 0 {
		return doc, false
	}
	return joinFacts(out), true
}

const audiencePrefix = "aud:"

// audienceTag is an audience as a tag. A chat is hashed: its key can be longer
// than a tag may be, and case matters in it.
func audienceTag(audience string) string {
	switch audience {
	case "", AudienceOperator, AudienceBoundary:
		return audiencePrefix + firstNonEmpty(audience, AudienceOperator)
	}
	return audiencePrefix + "chat-" + shortHash(audience)[:16]
}

// settleAudience gives a document's tags the audience it has with a fact from
// s in it. existing are the tags of the document the fact joins, nil when the
// fact starts one. No tag means the operator's.
func settleAudience(tags []string, existing *gitloom.StoredMemory, s Source) []string {
	tag := audienceTag(s.audience())
	operators := audienceTag(AudienceOperator)
	if existing != nil {
		was := ""
		for _, t := range userTags(existing) {
			if strings.HasPrefix(t, audiencePrefix) {
				was = t
			}
		}
		switch {
		case was == tag:
		case was == "":
			tag = ""
		default:
			tag = operators
		}
	} else if tag == operators {
		tag = ""
	}
	tags = slices.DeleteFunc(slices.Clone(tags), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })
	if tag == "" {
		return tags
	}
	return unionTags(tags, []string{tag})
}

// tags are what a source adds to a memory so that it can be found by its work.
func (s Source) tags() []string {
	if s.Item == "" {
		return s.Refs
	}
	return append([]string{"work:" + s.Item}, s.Refs...)
}

// sourceRows are the records of where the facts in a text came from: none for
// a line of a loop's log, which is the operator's anyway and comes with every
// run.
func sourceRows(namespace, handle, text string, s Source, now time.Time) []store.MemorySourceRow {
	if IsLoopLogPath(handle) {
		return nil
	}
	s.Audience, s.Unasked = s.audience(), false
	raw, _ := json.Marshal(s.Recorded())
	doc := docKey(namespace, handle)
	// A record is named by its audience, and an older one of the same name stays.
	// So one of a direct chat has a name of its own: else the same words from
	// somewhere else, for the same audience, would hide that they were said there.
	apart := ""
	if s.origin() == originDirect {
		apart = "direct"
	}
	var out []store.MemorySourceRow
	for fact := range hashesOf(textsOf(prefixRe.ReplaceAllString(text, ""))) {
		out = append(out, store.MemorySourceRow{ID: sourceID(doc, fact, s.Audience, s.Boundary, apart), Namespace: namespace, Doc: doc, Fact: fact,
			Audience: s.Audience, Boundary: s.Boundary, Source: string(raw), At: now.UnixMilli()})
	}
	return out
}

func sourceID(doc, fact, audience, boundary, apart string) string {
	if apart == "" {
		return shortHash(doc, fact, audience, boundary)
	}
	return shortHash(doc, fact, audience, boundary, apart)
}

// recordSource keeps where a stored fact came from. A failure costs only that
// others may not be told the fact, so it does not fail the write.
func (m *Manager) recordSource(handle, text string, s Source) {
	if err := m.db.AddMemorySources(sourceRows(m.namespace, handle, text, s, time.Now())); err != nil {
		m.log.Warn("memory: could not record where a fact came from; it stays the operator's only", zap.String("path", handle), zap.Error(err))
	}
}

// isDirect reports a record of what a direct chat said.
func isDirect(r store.MemorySourceRow) bool {
	var s Source
	return json.Unmarshal([]byte(r.Source), &s) == nil && s.origin() == originDirect
}

// pruneSources drops the records of facts that left a document. doc is what it
// says now, and only records from before then are judged by it.
func pruneSources(db *store.Store, log *zap.Logger, namespace, handle, doc string, before time.Time) {
	rows, err := db.MemorySources([]string{docKey(namespace, handle)})
	held := hashesOf(textsOf(doc))
	var gone []string
	// A fact without a record may be one that was reworded in the store itself.
	// Then what a direct chat is recorded for may be that one, and stays.
	recorded := map[string]bool{}
	for _, r := range rows {
		recorded[r.Fact] = true
	}
	reworded := false
	for f := range held {
		reworded = reworded || !recorded[f]
	}
	for _, r := range rows {
		if !held[r.Fact] && r.At < before.UnixMilli() && !(reworded && isDirect(r)) {
			gone = append(gone, r.ID)
		}
	}
	if err == nil {
		err = db.DropMemorySources(gone)
	}
	if err != nil {
		log.Warn("memory: could not drop the sources of forgotten facts", zap.String("path", handle), zap.Error(err))
	}
}

// factsLeft prunes the sources of a document whose facts were just removed or
// replaced.
func (m *Manager) factsLeft(handle string) {
	m.saidLeft(context.Background(), handle)
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	file, _, _ := strings.Cut(handle, "#")
	now := remote.clock().Add(time.Millisecond)
	if remote == nil {
		e, err := m.load(context.Background(), file)
		if err != nil {
			return
		}
		doc := ""
		if e != nil {
			doc = prefixRe.ReplaceAllString(e.Content, "")
		}
		pruneSources(m.db, m.log, m.namespace, file, doc, now)
		return
	}
	if out := remote.outboxed(); out != nil {
		if rows, err := out.unsavedOf(m.namespace, file); err != nil || len(rows) > 0 {
			return // the outbox does this once they are settled
		}
	}
	if w, ok := remote.pendingFor(file); ok && (w.gone || strings.TrimSpace(w.stored.Content) != "") {
		pruneSources(m.db, m.log, m.namespace, file, w.stored.Content, now)
	}
}

const (
	// sweepEvery is how often records are compared with the documents there are.
	sweepEvery = 24 * time.Hour
	// sweepAge is how old a record must be to be judged by such a list, which
	// may be from before the document it belongs to.
	sweepAge = 24 * time.Hour
)

// sweepSources drops the records of documents that ended without KARMAX, such
// as a task the store expired.
func (m *Manager) sweepSources(ctx context.Context, remote *gitloomBackend) error {
	// The records are read before the memories, and a fact is stored before its
	// record: one whose memory is not listed has lost it, however new it is. A
	// clock cannot tell, as all this may happen within its smallest step.
	live, before := map[string]bool{docKey(m.namespace, notesDoc): true}, int64(math.MaxInt64)
	if remote != nil {
		before = remote.clock().Add(-sweepAge).UnixMilli()
	}
	rows, err := m.db.MemorySourcesBefore(m.namespace, before)
	if err != nil {
		return err
	}
	if remote != nil {
		all, err := remote.survey(ctx, 0)
		if err != nil || len(all) == 0 {
			return err // nothing at all is more likely a fault than the truth
		}
		for _, e := range all {
			live[docKey(m.namespace, e.ID)] = true
		}
		if m.noteStore() != nil && endsExactly() {
			notes, err := m.liveNotes(ctx)
			if err != nil {
				return err
			}
			for _, n := range notes {
				live[docKey(m.namespace, n.ID)] = true
			}
		}
		if out := remote.outboxed(); out != nil { // on its way, or refused and kept
			held, err := out.unsaved(m.namespace)
			if err != nil {
				return err
			}
			for _, r := range held {
				live[docKey(m.namespace, r.Path)] = true
			}
		}
	} else {
		all, err := m.db.ListMemoryEntries(m.namespace, 1<<30)
		if err != nil {
			return err
		}
		for _, e := range all {
			live[docKey(m.namespace, e.ID)] = true
		}
	}
	var gone []string
	for _, r := range rows {
		if !live[r.Doc] {
			gone = append(gone, r.ID)
		}
	}
	return m.db.DropMemorySources(gone)
}

// factSources are the recorded sources by document and fact.
type factSources map[string]map[string][]Source

func (m *Manager) factSources(handles []string) (factSources, error) {
	docs := make([]string, 0, len(handles))
	for _, h := range handles {
		docs = append(docs, docKey(m.namespace, h))
	}
	slices.Sort(docs)
	return m.sourcesOf(slices.Compact(docs))
}

// sourcesOf is factSources by docKey.
func (m *Manager) sourcesOf(docs []string) (factSources, error) {
	rows, err := m.db.MemorySources(docs)
	if err != nil {
		return nil, err
	}
	out := factSources{}
	for _, r := range rows {
		var s Source
		if json.Unmarshal([]byte(r.Source), &s) != nil {
			continue
		}
		if out[r.Doc] == nil {
			out[r.Doc] = map[string][]Source{}
		}
		out[r.Doc][r.Fact] = append(out[r.Doc][r.Fact], s)
	}
	return out, nil
}

// SourceOfFacts is the source of a fact made from the memories at these
// handles, such as a merge of duplicates: what they share, for the narrowest
// of their audiences. Ask before the originals are forgotten.
func (m *Manager) SourceOfFacts(handles []string) Source {
	s, _ := m.SourceOfFactsIn(context.Background(), handles)
	return s
}

// SourceOfFactsIn is SourceOfFacts for as long as ctx lasts. Once the store
// fails to hand out a note it is asked for no other: the error says so, and the
// source is then of unknown origin, or a direct chat's if any may be.
func (m *Manager) SourceOfFactsIn(ctx context.Context, handles []string) (Source, error) {
	unknown := Source{Audience: AudienceOperator}
	var failed error
	var of []Source
	handles = slices.DeleteFunc(slices.Clone(handles), func(h string) bool {
		r, queued, err := m.queuedRow(h)
		if queued && err == nil {
			of = append(of, r.entry.Source) // it says so itself
		}
		return queued && err == nil
	})
	if len(handles) == 0 && len(of) > 0 {
		return Narrowest(of...), nil
	}
	places := make([]string, len(handles))
	for i, h := range handles {
		if places[i] = h; failed == nil {
			at, _, err := m.stands(ctx, h)
			if failed = err; err == nil {
				places[i] = at
			}
		}
	}
	known, err := m.factSources(places)
	if err != nil || len(handles) == 0 {
		return unknown, err
	}
	// All of them are looked at, also after one of which nothing is recorded: a
	// direct chat among the others makes the whole apart.
	missing := false
	var each [][]Source // by fact
	for _, s := range of {
		each = append(each, []Source{s})
	}
	for i, h := range handles {
		recorded := known[docKey(m.namespace, places[i])]
		if recorded == nil {
			missing = true
			continue
		}
		var e *MemoryEntry
		if failed == nil {
			e, failed = m.load(ctx, h)
		}
		if failed != nil || e == nil { // any of the document's may be of it
			missing = true
			for _, all := range recorded {
				of = append(of, all...)
			}
			continue
		}
		for _, f := range splitFacts(e.Content) {
			got := slices.Clone(recorded[factHash(f.text())])
			for i := range got {
				got[i] = SourceFrom(ctx).own(got[i])
			}
			if len(got) == 0 {
				// Its words may have been changed in the store itself, so it may
				// be any fact of the document that a direct chat said.
				missing = true
				for _, all := range recorded {
					of = append(of, all...)
				}
				continue
			}
			// Said in several places, it was given to each of them; what is made
			// from it may only go where all of its parts were.
			of, each = append(of, Narrowest(got...)), append(each, got)
		}
	}
	if missing || failed != nil {
		unknown.Unsure = true
		unknown.Apart = slices.ContainsFunc(of, func(s Source) bool { return s.origin() == originDirect })
		return unknown, failed
	}
	out := Narrowest(of...)
	out.said = saidInAll(each)
	return out, nil
}

// saidInAll are the chats of several people in which every one of the facts was
// said, whoever else said them.
func saidInAll(each [][]Source) (all []string) {
	for i, of := range each {
		var in []string
		for _, s := range of {
			if a := s.audience(); (Source{Conversation: a, Group: true}).own(s).origin() == originKnown && a != AudienceOperator && a != AudienceBoundary && (i == 0 || slices.Contains(all, a)) {
				in = append(in, a)
			}
		}
		if all = in; len(all) == 0 {
			return nil
		}
	}
	return all
}

// SaysNoMore reports that a fact of the source old was said, all of it, where s
// is from: to say it again tells nothing that was said elsewhere.
func (s Source) SaysNoMore(old Source) bool {
	return (s.several() || !s.apart()) && slices.Contains(old.said, s.audience())
}
