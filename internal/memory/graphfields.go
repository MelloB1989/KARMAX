package memory

// When a memory of the graph was last told, and what it is about: what the
// app sorts and groups its memory screen by. Both come from what the store
// already says. What it does not say is left out, never guessed.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Filing is when a memory was last told (RFC 3339, UTC) and what it is about.
// Either is empty when it is not known.
//
// The date is not when the store last wrote the memory: tidying writes too, and
// one run of it would put years of memories into one week.
type Filing struct{ At, Subject string }

const (
	// graphWalkCalls and graphWalkTime bound one walk through the store's
	// listing: listCap memories a call.
	graphWalkCalls = 25
	graphWalkTime  = 30 * time.Second
	// graphFolders is how many folders one listing is asked for.
	graphFolders = 40
	// mergedTag is on every memory that a merge wrote.
	mergedTag = "merged"
)

// graphDatesWait is how long a graph that is otherwise ready waits for a walk.
// The walk goes on without it, for the next request.
var graphDatesWait = 2 * time.Second

// graphDate is what a listing says of one document.
type graphDate struct {
	created, updated time.Time
	merged           bool
	subject          string
	tags             []string // the memory's own, not what the store guessed
}

// graphDates is what the listings said so far. Everything the store wrote
// between bottom and top is in held, and everything before bottom too at the end.
type graphDates struct {
	mu          sync.Mutex
	held        map[string]graphDate
	asked       map[string]bool // documents that no listing of their folder has
	top, bottom time.Time
	end         bool
	further     map[string]time.Time // where the listing of a folder of more than listCap goes on
	gap         bool                 // a walk broke off before it met the one before it
	walking     chan struct{}        // closed when the walk under way ends
}

// walkDates looks up what is not held of these documents and what the store
// wrote since the last walk. One walk runs at a time; the channel closes at its end.
func (m *Manager) walkDates(g *gitloomBackend, docs []string) <-chan struct{} {
	d := &g.dates
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.walking != nil {
		return d.walking
	}
	if d.held == nil {
		d.held, d.asked, d.further = map[string]graphDate{}, map[string]bool{}, map[string]time.Time{}
	}
	done := make(chan struct{})
	d.walking = done
	ctx, cancel := context.WithTimeout(context.Background(), graphWalkTime) // it outlives the request
	go func() {
		select {
		case <-m.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	go func() {
		defer cancel()
		if left, ok := d.walk(ctx, g, docs); ok {
			d.walkFolders(ctx, g, docs, left)
		}
		d.mu.Lock()
		d.walking = nil
		d.mu.Unlock()
		close(done)
	}()
	return done
}

// walk lists from the newest change back until it meets what is held, and from
// there on back until every one of docs is found. It returns the calls left,
// and false when the store failed; that says nothing of the store's health, as
// the graph is answered all the same.
func (d *graphDates) walk(ctx context.Context, g *gitloomBackend, docs []string) (left int, ok bool) {
	d.mu.Lock()
	top, bottom, end, gap := d.top, d.bottom, d.end, d.gap // of the walks before
	d.gap = !top.IsZero()                                  // until this one meets them
	d.mu.Unlock()
	joined := top.IsZero()
	var until, newest, oldest time.Time
	for left = graphWalkCalls; left > 0; {
		page, err := d.list(ctx, g, g.listing(listCap, until))
		if err != nil {
			return left, false
		}
		left--
		if newest.IsZero() {
			newest = page.newest
		}
		oldest = page.oldest
		last := page.n < listCap || oldest.IsZero()
		d.mu.Lock()
		if joined {
			d.top, d.bottom, d.end = newest, oldest, last
		} else if last || !gap && page.fresh == 0 || oldest.Before(top.Add(-time.Hour)) {
			// An hour more than needed: a write may show up later than its time.
			joined = true
			d.top, d.bottom, d.end, d.gap = newest, oldest, last || end, false
			if bottom.Before(oldest) {
				d.bottom = bottom
			}
		}
		from, all := oldest, false
		if joined {
			from, all = d.bottom, d.end
		}
		d.mu.Unlock()
		if joined && (all || len(d.missing(docs)) == 0) {
			break
		}
		until = before(from, until)
	}
	if !joined {
		// More was written since than one walk reads. What it did not reach may
		// be out of date: the next walk goes on from here.
		d.mu.Lock()
		d.top, d.bottom, d.end, d.gap = newest, oldest, false, false
		maps.DeleteFunc(d.held, func(_ string, h graphDate) bool { return h.updated.Before(oldest) })
		clear(d.asked)
		clear(d.further)
		d.mu.Unlock()
	}
	return left, true
}

// walkFolders looks for the documents a walk did not reach, in their folders. A
// folder of more than one call lists is read back in time, over as many walks
// as it takes. What is still not found then never is: the store lists no more
// than listCap of one second. It is not asked for again.
func (d *graphDates) walkFolders(ctx context.Context, g *gitloomBackend, docs []string, left int) {
	for most := graphFolders; left > 0; left-- {
		missing := d.missing(docs)
		if len(missing) == 0 {
			return
		}
		folders := []string{path.Dir(missing[0])}
		d.mu.Lock()
		until := d.further[folders[0]]
		for _, p := range missing {
			f := path.Dir(p)
			if until.IsZero() && len(folders) < most && d.further[f].IsZero() && !slices.Contains(folders, f) {
				folders = append(folders, f)
			}
		}
		d.mu.Unlock()
		o := g.listing(listCap, until)
		o.Paths = folders
		page, err := d.list(ctx, g, o)
		if err != nil {
			return
		}
		if page.n >= listCap && len(folders) > 1 { // cut off: fewer at a time
			most = len(folders) / 2
			continue
		}
		d.mu.Lock()
		if page.n >= listCap && !page.oldest.IsZero() {
			d.further[folders[0]] = before(page.oldest, until)
		} else {
			delete(d.further, folders[0])
			for _, p := range missing {
				if slices.Contains(folders, path.Dir(p)) {
					d.asked[p] = true // of no account for those that are held now
				}
			}
		}
		d.mu.Unlock()
	}
}

// before is where a listing goes on after a page that was asked for until a
// time: a second on, for the others of that second; then a second less at
// least, so that many of one second do not hold it there.
func before(oldest, until time.Time) time.Time {
	next := oldest.Add(time.Second)
	if !until.IsZero() && !next.Before(until) {
		next = until.Add(-time.Second)
	}
	return next
}

// missing are the documents that are neither held nor asked for in vain.
func (d *graphDates) missing(docs []string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(docs), func(p string) bool {
		_, ok := d.held[p]
		return ok || d.asked[p]
	})
}

type graphPage struct {
	n, fresh       int // fresh were not held, or are written since
	newest, oldest time.Time
}

func (d *graphDates) list(ctx context.Context, g *gitloomBackend, o *gitloom.RecallOptions) (p graphPage, err error) {
	cctx, cancel := context.WithTimeout(ctx, g.cfg.Timeout)
	defer cancel()
	o.IncludeExpired = true // the graph shows them too
	res, err := g.client.Recall(cctx, "", o)
	if err != nil {
		return p, err
	}
	p.n = len(res.Memories)
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, e := range res.Memories {
		created := stamp(e.CreatedAt, e.Created)
		at := firstTime(stamp(e.UpdatedAt, e.Updated), created)
		if !at.IsZero() {
			p.newest = laterOf(p.newest, at)
			if p.oldest.IsZero() || at.Before(p.oldest) {
				p.oldest = at
			}
		}
		h := graphDate{created: created, updated: at,
			merged: slices.Contains(e.Tags, mergedTag) || slices.Contains(e.UserTags, mergedTag), subject: subjectAt(e.Path, e.UserTags),
			tags: slices.Clone(e.UserTags)}
		if _, _, folder := PersonOfPath(e.Path); folder {
			h.created = time.Time{} // moving notes into a person's folder made the document
		}
		if was, ok := d.held[e.Path]; !ok || !was.updated.Equal(at) {
			p.fresh++
		}
		d.held[e.Path] = h
	}
	return p, nil
}

// at is the day a document was made, for one nobody is recorded to have told.
// A merge may have made it anew. The store's occurred_at is no help: it can be
// the day that the memory is about.
func (h graphDate) at(now time.Time) time.Time {
	if h.merged || h.created.After(now) {
		return time.Time{}
	}
	return h.created
}

// toldAt is when somebody last told or corrected what each document says, by docKey, as far
// as it is recorded. A merge or a move hands the records on with their dates.
func (m *Manager) toldAt(docs []string, now time.Time) (map[string]time.Time, error) {
	keys := make([]string, len(docs))
	for i, d := range docs {
		keys[i] = docKey(m.namespace, d)
	}
	rows, err := m.db.MemorySources(keys)
	out := map[string]time.Time{}
	for _, r := range rows {
		var s Source
		if json.Unmarshal([]byte(r.Source), &s) != nil {
			continue
		}
		if at := s.toldAt(); !at.After(now) {
			out[r.Doc] = laterOf(out[r.Doc], at)
		}
	}
	return out, errors.Join(err, m.factsToldAt(docs, now, out))
}

// factsToldAt is toldAt for the documents of structured facts, which have no
// record of their own: the rules hold where each is from.
func (m *Manager) factsToldAt(docs []string, now time.Time, out map[string]time.Time) error {
	f := m.rules()
	if !f.on() || !slices.ContainsFunc(docs, IsFactPath) {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		return err
	}
	for _, doc := range docs {
		var e MemoryEntry
		d := sp.docs[doc]
		q := sp.questions[d.Question]
		if q == nil || json.Unmarshal([]byte(d.Entry), &e) != nil {
			continue
		}
		// The document names the first telling of its value to its boundary.
		for _, v := range q.values {
			same := slices.DeleteFunc(slices.Clone(v.said), func(t telling) bool { return t.Source.Boundary != e.Source.Boundary })
			if len(same) == 0 || same[0].Source.MessageID != e.Source.MessageID || !strings.Contains(e.Content, oneLine(same[0].Text)) {
				continue
			}
			for _, t := range same {
				if at := t.Source.toldAt(); !at.After(now) {
					out[docKey(m.namespace, doc)] = laterOf(out[docKey(m.namespace, doc)], at)
				}
			}
		}
	}
	return nil
}

// file gives the nodes their date and subject. held are the documents the tree
// has, nil when it could not be read.
func (m *Manager) file(ctx context.Context, g *gitloomBackend, nodes []GraphNode, held map[string]bool) {
	docs := make([]string, len(nodes))
	for i, n := range nodes {
		docs[i], _, _ = strings.Cut(n.ID, "#")
	}
	now := time.Now()
	told, err := m.toldAt(docs, now)
	if err != nil {
		m.log.Warn("memory: could not read when the graph's memories were told", zap.Int("nodes", len(nodes)))
	}
	timer := time.NewTimer(graphDatesWait)
	defer timer.Stop()
	select {
	case <-m.walkDates(g, docs):
	case <-timer.C:
	case <-ctx.Done():
	}
	g.dates.mu.Lock()
	defer g.dates.mu.Unlock()
	undated := 0
	for i := range nodes {
		n, doc := &nodes[i], docs[i]
		if _, known := g.asKnown(n.ID, n.Content, time.Time{}); !known || held != nil && !held[doc] {
			continue // forgotten: the node stays as it was, but no more is told of it
		}
		listed := g.dates.held[doc]
		at := firstTime(told[docKey(m.namespace, doc)], listed.at(now))
		if n.At = rfc3339(at); n.At == "" {
			undated++
		}
		n.Subject = firstNonEmpty(listed.subject, subjectAt(doc, nil), folderSubject(doc, n.Category))
		n.Tags = listed.tags
	}
	m.log.Debug("memory: the graph's dates", zap.Int("undated", undated), zap.Int("nodes", len(nodes)))
}

// Filed is the filing of local rows, in their order.
func (r Reader) Filed(rows []store.StoredMemoryEntry) []Filing {
	out := make([]Filing, len(rows))
	if r.closed() {
		return out
	}
	ids := make([]string, len(rows))
	for i, e := range rows {
		ids[i] = e.ID
	}
	now := time.Now()
	told, err := r.m.toldAt(ids, now)
	if err != nil {
		r.m.log.Warn("memory: could not read when the graph's memories were told", zap.Int("nodes", len(rows)))
	}
	for i, e := range rows {
		var tags []string
		_ = json.Unmarshal([]byte(e.Tags), &tags)
		row := graphDate{created: e.CreatedAt, merged: slices.Contains(tags, mergedTag)}
		out[i] = Filing{At: rfc3339(firstTime(told[docKey(r.m.namespace, e.ID)], row.at(now))), Subject: subjectOfRow(e.Category, tags)}
	}
	return out
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

var (
	// datedRe is a name that is only a month or a day.
	datedRe = regexp.MustCompile(`^\d{4}(-\d{2}){0,2}$`)
	// untilRe is what PathFor adds to the name of what ends on a day.
	untilRe = regexp.MustCompile(`-until-\d{4}-\d{2}-\d{2}$`)
)

// subjectAt is what the document at a path is about: whose folder or file it is
// among the people, the projects and the answers. Anywhere else a file's name
// may be only the first word of its text, so there it counts when the memory
// carries it as a tag of its own.
func subjectAt(path string, tags []string) string {
	first, _ := partOf(path)
	if IsLoopLogPath(first) || strings.HasPrefix(first, skillsTier+"/") {
		return ""
	}
	if IsFactPath(first) {
		_, rest, _ := strings.Cut(first, "/"+factDir+"/")
		about, _, inFolder := strings.Cut(rest, "/")
		if !inFolder || about == "it" { // "it" is documents' word for no subject
			return ""
		}
		return subjectWords(about)
	}
	for _, dir := range []string{topicFor("person", time.Time{}), topicFor("project", time.Time{})} {
		if rest, ok := strings.CutPrefix(first, dir+"/"); ok {
			name, _, _ := strings.Cut(rest, "/")
			return subjectWords(strings.TrimSuffix(name, ".md"))
		}
	}
	name := untilRe.ReplaceAllString(strings.TrimSuffix(first[strings.LastIndexByte(first, '/')+1:], ".md"), "")
	if !slices.ContainsFunc(tags, func(t string) bool { return subjectTag(MemoryEntry{Tags: []string{t}}) != "" && slugify(t) == name }) {
		return ""
	}
	return subjectWords(name)
}

// folderSubject is the subject of a node of the graph that is about no one
// thing, so that it is drawn with the others of its kind under a name: the
// nearest folder of its path that is a word (not a number, a month or "it",
// the word for no subject), else its category. The rule for a subject is then:
// the person or project whose folder or file it is, or a tag of its own that
// is the file's name (subjectAt); else this.
func folderSubject(doc, category string) string {
	dirs := strings.Split(path.Dir(doc), "/")
	for i := len(dirs) - 1; i >= 0; i-- {
		if s := subjectWords(dirs[i]); s != "" && s != "." && s != "it" && strings.Trim(s, "0123456789") != "" {
			return s
		}
	}
	return subjectWords(category)
}

// subjectOfRow is what a local row is about: the tag its document would be
// named by. A loop's record and a how-to are about no subject.
func subjectOfRow(category string, tags []string) string {
	if IsLoopLog(MemoryEntry{Category: category}) || strings.EqualFold(category, CategoryHowto) || slices.Contains(tags, "loop") {
		return ""
	}
	tags = slices.DeleteFunc(tags, func(t string) bool { return strings.Contains(t, ":") }) // boundary:, audience: and the like
	return subjectWords(subjectTag(MemoryEntry{Tags: tags}))
}

// subjectWords is a subject as it is shown, the same from a path and from a tag.
func subjectWords(s string) string {
	if s = strings.TrimSpace(s); datedRe.MatchString(s) {
		return ""
	}
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == '-' || r == '_' || r == ' ' }), " ")
}
