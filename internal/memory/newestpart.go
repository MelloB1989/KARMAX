package memory

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/withheld"
	"go.uber.org/zap"
)

// A question about now is answered by the newest paragraph
// (KARMAX_MEMORY_NEWEST_PART). The store fits a long file into its share of
// the answer by the sentences that match the question best, whatever their
// date, so the paragraph that says how things are now may be missing from what
// is shown. For a question about the present, a read also shows, right after
// each of the newestFiles best files, the newest dated paragraph of that file
// that is about the matter and still holds, unless it is shown already.
//
// The text comes from the index of KARMAX_MEMORY_FIND, so it costs no call to
// the store, and without that switch this one does nothing. It goes through
// the gate of everything else a read adds. An answer grows by at most
// newestGrowth characters: older notes that KARMAX_MEMORY_FIND added make room,
// and a paragraph for which there is no room is left out.

const (
	// newestFiles is how many of the best files are looked at.
	newestFiles = 3
	// newestPartChars is the most one paragraph may take, its heading included.
	newestPartChars = 600
	// newestGrowth is the most an answer may grow by.
	newestGrowth = 600
	// newestTries is how many paragraphs of a file are put to the gate for one
	// who may not read everything: the newest they may read is shown.
	newestTries = 6
)

// NewestPart is how KARMAX_MEMORY_NEWEST_PART is set.
type NewestPart int

const (
	NewestPartOff NewestPart = iota
	NewestPartShadow
	NewestPartOn
)

// NewestPartFromEnv is KARMAX_MEMORY_NEWEST_PART: shadow or on, else off.
func NewestPartFromEnv() NewestPart {
	switch switches.Level("KARMAX_MEMORY_NEWEST_PART") {
	case "shadow":
		return NewestPartShadow
	case "on":
		return NewestPartOn
	}
	return NewestPartOff
}

const monthNames = `(jan(uary)?|feb(ruary)?|mar(ch)?|apr(il)?|may|june?|july?|aug(ust)?|sept?(ember)?|oct(ober)?|nov(ember)?|dec(ember)?)`

var (
	// Words are matched in lower case, with one space between them and one at
	// each end.
	nowWords = regexp.MustCompile(` (now|still|current|currently|latest|newest|today|nowadays|status|presently|anymore|any more|at the moment|at present|these days|so far|as of now|up to date|where is|where are|where s|wheres|` +
		`abhi|filhal|philhal|aajkal|aaj kal|aaj|kahan|kidhar|ab (tak|bhi|kya|kahan|kaun|kaise)) `)
	pastWords = regexp.MustCompile(` (was|were|did|had|used to|ago|previously|formerly|originally|yesterday|back then|at that time|history|` +
		`last (week|month|year|quarter|summer|winter|spring|autumn|time|night)|` +
		`tha|thi|pehle|pahle|pichle|pichhle|pichli) `)
	// A day or a month the question names. "may" and "march" alone are words.
	pastMonth = regexp.MustCompile(` ((in|during|since|from|of|last|until|till|before|by) ` + monthNames + `|\d{1,2}(st|nd|rd|th)? (of )?` + monthNames + `|` + monthNames + ` \d{1,4}(st|nd|rd|th)?|` + monthNames + ` (mein|me|ko|tak|se)) `)
	pastDate  = regexp.MustCompile(`(^|[\s(])(\d{4}-\d{2}(-\d{2})?|\d{1,2}[/.]\d{1,2}[/.]\d{2,4}|(19|20)\d{2})($|[\s?.,;:!)])`)
)

// spaced is a text's words in lower case between single spaces.
func spaced(text string) string {
	return " " + strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ") + " "
}

// asksNow reports a question about how things are now, in English or
// Hinglish. One that names a day or asks what was is about the past, whatever
// else it says.
func asksNow(question string) bool {
	q := spaced(question)
	return nowWords.MatchString(q) && !pastWords.MatchString(q) && !pastMonth.MatchString(q) && !pastDate.MatchString(question)
}

// nowStop are words of a question about now that name no matter.
var nowStop = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`now still current currently latest newest today nowadays status state presently
		present anymore moment days far date update updates right going happening doing tell know please
		abhi ab filhal philhal aaj kal aajkal kahan kaha kidhar kya hai hain ho raha rahi rahe ka ki ke ko mein se par pe
		kaun kab kaise aur bhi tak nahi nahin hua hui hue gaya gayi wala wali batao bata mujhe`) {
		nowStop[w] = true
	}
}

// topicWords are the words of a question that name what it is about.
func topicWords(question string) []string {
	return slices.DeleteFunc(findWords(question), func(w string) bool { return nowStop[w] })
}

// hasTopic reports a word of topic among words, in the singular or the plural.
func hasTopic(topic []string, words map[string]int) bool {
	return slices.ContainsFunc(topic, func(w string) bool {
		return words[w] > 0 || len(w) > 3 && (words[w+"s"] > 0 || words[strings.TrimSuffix(w, "s")] > 0)
	})
}

// headingOf is a section's heading without its day.
func headingOf(header string) string {
	return strings.TrimSpace(strings.TrimLeft(headerDayRe.ReplaceAllString(header, ""), " —–-:"))
}

// dated is the day of a paragraph and, when its source gives one for that same
// day, the time: the day its heading names, else when it was said, as it also is
// for a plan, whose heading names a day to come. A paragraph with neither has no
// date of its own; when its file changed says nothing.
func (n *findNote) dated(loc *time.Location) (at time.Time, precise bool) {
	if n.headerDay.IsZero() || n.headerDay.After(wallNow()) {
		return n.saidCache, n.precise
	}
	if n.precise && n.saidCache.In(loc).Format(time.DateOnly) == n.headerDay.Format(time.DateOnly) {
		return n.saidCache, true
	}
	return n.headerDay, false
}

// newestPart is one paragraph that a read may show.
type newestPart struct {
	n   *findNote
	at  time.Time
	day string // of at, where the operator is
}

// aboutNow are the dated paragraphs of a file that are about the matter, the
// newest first. Of one day, the later said is newer when the time of each is
// known, else the one further down, as a file grows at its end.
func (f *finder) aboutNow(doc, question string, topic []string) []newestPart {
	f.mu.RLock()
	defer f.mu.RUnlock()
	if len(f.docs[doc]) < 2 {
		return nil // all there is was found
	}
	notes := make([]*findNote, len(f.docs[doc]))
	for i, k := range f.docs[doc] {
		notes[i] = f.notes[k]
	}
	return newestAbout(notes, question, topic, f.known)
}

// newestAbout is aboutNow for the paragraphs of any one text. known is a
// number's scope only when it is a scope.
func newestAbout(notes []*findNote, question string, topic []string, known func(numRef) numRef) []newestPart {
	loc := OperatorLocation()
	refs := numRefs(question)
	about, headings := map[*findNote]bool{}, map[string]bool{}
	for _, n := range notes {
		heading := headingOf(n.header)
		if len(refs) > 0 { // another number is another matter
			about[n] = slices.ContainsFunc(refs, func(q numRef) bool {
				return slices.ContainsFunc(n.refs, func(r numRef) bool { return sameThing(q, known(r), n.text()) })
			})
			continue
		}
		if about[n] = hasTopic(topic, n.words); !about[n] {
			in := map[string]int{}
			for _, w := range findWords(heading) {
				in[w]++
			}
			about[n] = hasTopic(topic, in)
		}
		if about[n] && heading != "" {
			headings[heading] = true
		}
	}
	var out []newestPart
	timed := map[string]bool{} // days of which every paragraph has its time
	for _, n := range notes {
		at, precise := n.dated(loc)
		if at.IsZero() || !about[n] && !headings[headingOf(n.header)] {
			continue
		}
		p := newestPart{n, at, at.In(loc).Format(time.DateOnly)}
		if was, ok := timed[p.day]; ok {
			precise = precise && was
		}
		timed[p.day] = precise
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b newestPart) int {
		if c := strings.Compare(b.day, a.day); c != 0 {
			return c
		}
		if timed[a.day] {
			if c := b.at.Compare(a.at); c != 0 {
				return c
			}
		}
		return b.n.seq - a.n.seq
	})
	return out
}

// oneSpaced is text with single spaces, to look for a paragraph in an excerpt.
func oneSpaced(text string) string { return strings.Join(strings.Fields(text), " ") }

// newestParts are, by the place of its file in results, the paragraph a read
// adds for each of the best files, after every rule. kept are the files of
// which the gate withheld something.
func (m *Manager) newestParts(ctx context.Context, q Query, who Asker, g gate, results []SearchResult) (parts map[int]SearchResult, kept []string, err error) {
	f := m.find
	f.mu.RLock()
	ready := f.ready
	f.mu.RUnlock()
	topic := topicWords(q.Text)
	if !ready || !asksNow(q.Text) || len(topic) == 0 {
		return nil, nil, nil
	}
	first, shown := map[string]int{}, map[string]string{}
	var docs []string
	for i, r := range results {
		doc, _, _ := strings.Cut(r.Entry.ID, "#")
		if _, ok := first[doc]; !ok {
			if len(docs) == newestFiles || isNote(doc) || strings.HasPrefix(doc, outboxID) || IsFactPath(doc) || IsLoopLogPath(doc) {
				continue
			}
			first[doc], docs = i, append(docs, doc)
		}
		text, _, _ := strings.Cut(WithoutFactMeta(r.Entry.Content), relationMark)
		shown[doc] += " " + oneSpaced(text)
	}
	over, err := m.overIn(docs, who)
	if err != nil {
		return nil, nil, err
	}
	tries := 1
	judged := !who.Operator && g.scopes != ScopesOff
	var known factSources
	if !who.Operator {
		tries = newestTries
	}
	if judged {
		if known, err = m.factSources(docs); err != nil {
			return nil, nil, err
		}
	}
	var tried []SearchResult
	for _, doc := range docs {
		n := 0
		for _, p := range f.aboutNow(doc, q.Text, topic) {
			if text := oneSpaced(p.n.text()); strings.Contains(shown[doc], text) || strings.Contains(shown[doc], withheld.Mask(text)) {
				break // the newest there is, or than which this asker may read none newer
			}
			if over(p.n) {
				continue
			}
			// A paragraph of unknown source is withheld, and the gate would ask
			// the store for its file first.
			if judged && len(known[docKey(m.namespace, doc)][p.n.fact]) == 0 {
				continue
			}
			text := joinFacts([]docFact{{header: p.n.header, body: p.n.body}})
			if now, ok := m.remote.asKnown(doc, text, p.n.docUpdated); !ok || now != text || len(f.stillHeld([]*findNote{p.n})) == 0 {
				continue // forgotten or changed here since it was indexed
			}
			tried = append(tried, SearchResult{Entry: MemoryEntry{ID: doc, Namespace: m.remote.cfg.Namespace, Role: RoleGitLoom,
				Content: text, CreatedAt: p.at, OccurredAt: p.at}, Excerpt: text})
			if n++; n == tries {
				break
			}
		}
	}
	if len(tried) == 0 {
		return nil, nil, nil
	}
	// The gate judges the whole paragraph, as it knows a fact by its words; it
	// is masked and cut to size after.
	passed, kept, err := m.gated(ctx, q, who, g, tried)
	if err != nil {
		return nil, nil, err
	}
	parts = map[int]SearchResult{}
	var at []int
	var picked []SearchResult
	for _, r := range passed {
		i := first[r.Entry.ID]
		if r.past || slices.Contains(at, i) {
			continue
		}
		at, picked = append(at, i), append(picked, r)
	}
	if m.Facts() == FactsMark { // one sentence of several may be outdated
		if err := m.mark(picked, who, q.Text, 1); err != nil {
			return nil, nil, err
		}
	}
	loc := OperatorLocation()
	for i, r := range picked {
		text := withheld.Mask(WithoutFactMeta(r.Entry.Content))
		if fs := splitFacts(text); len(fs) > 0 && headerDay(fs[0].header, loc).IsZero() {
			fs[0].header = strings.TrimSuffix(r.Entry.OccurredAt.In(loc).Format(time.DateOnly)+" — "+fs[0].header, " — ")
			text = joinFacts(fs)
		}
		r.Entry.Content = text
		r.Excerpt = truncate(text, 200)
		parts[at[i]] = r
	}
	return parts, kept, nil
}

// overIn tells which paragraphs of these files no longer hold: said to be over,
// past the end they were given, or outdated in every sentence.
func (m *Manager) overIn(docs []string, who Asker) (func(*findNote) bool, error) {
	f := m.rules()
	rules, err := f.plain(m, who)
	if err != nil {
		return nil, err
	}
	ends, ended := map[string]bool{}, map[sentence]ending(nil)
	if f.on() {
		keys := make([]string, len(docs))
		for i, d := range docs {
			keys[i] = docKey(m.namespace, d)
		}
		rows, err := m.db.SaidIn(keys)
		if err != nil {
			return nil, err
		}
		now := f.now().UnixMilli()
		for _, r := range rows {
			if r.Until > 0 && r.Until <= now {
				ends[r.Doc+"\x00"+r.Fact] = true
			}
		}
		if f.Mode == FactsMark {
			if ended, err = m.endings(docs, who); err != nil {
				return nil, err
			}
		}
	}
	return func(n *findNote) bool {
		doc := docKey(m.namespace, n.doc)
		text := n.text()
		if strings.HasPrefix(text, noLonger) || strings.HasPrefix(text, earlierUntil) ||
			ends[doc+"\x00"+n.fact] || !rules.since(doc, text).IsZero() {
			return true
		}
		if len(ended) == 0 {
			return false
		}
		return !slices.ContainsFunc(Sentences(text), func(s string) bool {
			_, _, over := endingOf(ended, doc, n.fact, s)
			return !over
		})
	}, nil
}

// samePart reports a note, which KARMAX_MEMORY_FIND may have cut, that says the
// words of a part.
func samePart(note, part string) bool {
	fs := splitFacts(note)
	if len(fs) != 1 {
		return false
	}
	start, cut := strings.CutSuffix(oneSpaced(fs[0].text()), "…")
	return start == part || cut && strings.HasPrefix(part, start)
}

// dayShown is the day of a note as a reader sees it: that of its heading, else
// when it was said.
func dayShown(r SearchResult, loc *time.Location) string {
	at := r.Entry.OccurredAt
	if fs := splitFacts(r.Entry.Content); len(fs) > 0 {
		if d := headerDay(fs[0].header, loc); !d.IsZero() {
			at = d
		}
	}
	if at.IsZero() {
		return ""
	}
	return at.In(loc).Format(time.DateOnly)
}

// cutText is text in at most n bytes, whole letters only.
func cutText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	n -= len("…")
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

// fitNewest puts each part right after its file and makes room for it among
// more, the notes KARMAX_MEMORY_FIND adds. A note that is the part itself goes.
// Then go, the oldest first, those older than the part: of the same file until
// the answer is no longer than it was, of other files only while it is more
// than newestGrowth longer. The first of more stays, and so does what names a
// number the question names. A part for which there is still no room is left
// out.
func fitNewest(question string, results, more []SearchResult, parts map[int]SearchResult) (_, _ []SearchResult, shown []SearchResult, grown int) {
	gone := map[int]bool{}
	refs := numRefs(question)
	loc := OperatorLocation()
	days := make([]string, len(more)) // of each note, "" for none
	for i, x := range more {
		days[i] = dayShown(x, loc)
	}
	may := func(i int) bool {
		return i > 0 && !gone[i] && !slices.ContainsFunc(refs, func(q numRef) bool {
			return slices.ContainsFunc(numRefs(more[i].Entry.Content), func(n numRef) bool { return n.num == q.num })
		})
	}
	put := map[int]SearchResult{}
	for at := range results {
		part, ok := parts[at]
		if !ok {
			continue
		}
		whole := oneSpaced(splitFacts(part.Entry.Content)[0].text())
		part.Entry.Content = cutText(part.Entry.Content, newestPartChars)
		part.Excerpt = truncate(part.Entry.Content, 200)
		now, drop := grown+len(part.Entry.Content), []int{}
		var older []int
		for i, x := range more {
			if gone[i] {
				continue
			}
			same := x.Entry.ID == part.Entry.ID
			if same && samePart(x.Entry.Content, whole) {
				now, drop = now-len(x.Entry.Content), append(drop, i)
			} else if may(i) && days[i] != "" && days[i] < dayShown(part, loc) {
				older = append(older, i)
			}
		}
		slices.SortStableFunc(older, func(a, b int) int { return strings.Compare(days[a], days[b]) })
		for _, same := range []bool{true, false} {
			room := newestGrowth
			if same {
				room = 0
			}
			for _, i := range older {
				if now > room && (more[i].Entry.ID == part.Entry.ID) == same {
					now, drop = now-len(more[i].Entry.Content), append(drop, i)
				}
			}
		}
		if now > newestGrowth {
			continue
		}
		grown = now
		for _, i := range drop {
			gone[i] = true
		}
		put[at], shown = part, append(shown, part)
	}
	if len(put) == 0 {
		return results, more, nil, 0
	}
	all := make([]SearchResult, 0, len(results)+len(put))
	for i, r := range results {
		all = append(all, r)
		if p, ok := put[i]; ok {
			all = append(all, p)
		}
	}
	var left []SearchResult
	for i, x := range more {
		if !gone[i] {
			left = append(left, x)
		}
	}
	return all, left, shown, grown
}

// withNewest is a read's results and the notes KARMAX_MEMORY_FIND adds to them,
// with the newest paragraphs in their place. In shadow it only logs what it
// would do, by path and count.
func (m *Manager) withNewest(ctx context.Context, q Query, who Asker, g gate, results, more []SearchResult) (_, _ []SearchResult, kept []string) {
	if m.newest == NewestPartOff {
		return results, more, nil
	}
	start := time.Now()
	parts, kept, err := m.newestParts(ctx, q, who, g, results)
	if err != nil {
		m.log.Warn("memory: newest part: could not judge what it would show; it shows nothing", zap.Error(err))
		return results, more, nil
	}
	if len(parts) == 0 {
		if m.newest == NewestPartShadow {
			kept = nil
		}
		return results, more, kept
	}
	all, left, shown, grown := fitNewest(q.Text, results, more, parts)
	paths := make([]string, len(shown))
	for i, p := range shown {
		paths[i] = p.Entry.ID
	}
	about := []zap.Field{zap.Strings("paths", paths), zap.Int("parts", len(shown)), zap.Int("dropped", len(more)-len(left)),
		zap.Int("chars", grown), zap.Duration("took", time.Since(start))}
	if m.newest == NewestPartShadow {
		m.log.Info("memory: newest part (shadow): would add", about...)
		return results, more, nil
	}
	m.log.Debug("memory: newest part: added", about...)
	return all, left, kept
}
