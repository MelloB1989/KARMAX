package memory

// The state now, beside what memory says (KARMAX_MEMORY_LIVE).
//
// Memory rightly holds what was said then. When a memory a reader returns
// speaks of the state of something that keeps changing, the reader puts one
// line beside it. A wrong state is worse than none, so:
//
//   - the state of a pull request, an issue or a ticket is told only when its
//     tracker told KARMAX's own record: a settled event about exactly that
//     ref which says the state (trackerState). Where KARMAX's own work on it
//     stands is not its state. When it is newer than the memory it comes
//     before it, with since when and from which event. Events are ordered by
//     the tracker's own time, and one that did not prove who sent it says
//     nothing;
//   - otherwise, and for a measured value (a number with a unit: a disk, a
//     balance), a line after it that it was so as of then, naming the tools
//     this session has that only read and can look it up now;
//   - a key that several trackers have, or a state of the past told on
//     purpose, gets no line.
//
// What counts is decided by structure only, never by a model or by names: a
// ref the record knows or a repository#number in a sentence that speaks of a
// state, a value with a unit where it stands or when. A sentence that states
// a decision, a rule, a limit or something recurring is lasting and gets no
// line. An event is told only to whoever may see it, whatever the scopes, and
// what is hidden looks like what is unknown. Nothing here calls outside
// KARMAX, and all of it has liveTime: a read that is out of time is answered
// without lines.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"github.com/MelloB1989/karmax/internal/work"
)

// LiveFromEnv reports KARMAX_MEMORY_LIVE. Unset is off: reads are as before.
func LiveFromEnv() bool {
	return switches.On("KARMAX_MEMORY_LIVE")
}

// The limits of one read: lines, characters (about 4 to a token), and refs
// looked up. A sentence longer than liveSentenceMost is no sentence.
const (
	liveThingsPerMemory = 3
	liveLinesMost       = 6
	liveLineChars       = 240
	liveCharsMost       = 1000
	liveLookedUpMost    = 24
	liveSentenceMost    = 2000
)

// liveTime is the most one read spends on its lines. Tests change it.
var liveTime = 50 * time.Millisecond

// How the added lines begin, so a memory read twice gets them once.
const (
	liveNowMark  = "[Now, from KARMAX's own record, newer than the memory below:"
	liveDayMark  = "[From KARMAX's own record, of the same day as the memory below:"
	liveAsOfMark = "[That was so as of"
)

type readersKey struct{}

// WithReaders names the tools offered to this session that only read, so a
// line can say which of them can look a thing up now. Without it no tool is
// named.
func WithReaders(ctx context.Context, names []string) context.Context {
	return context.WithValue(ctx, readersKey{}, slices.Clone(names))
}

func readersFrom(ctx context.Context) []string {
	names, _ := ctx.Value(readersKey{}).([]string)
	return names
}

type asWrittenKey struct{}

// AsWritten makes reads under ctx return memories without added lines, for a
// reader that works on their text.
func AsWritten(ctx context.Context) context.Context {
	return context.WithValue(ctx, asWrittenKey{}, true)
}

var (
	// A pull request or issue: owner/name#12, or its URL. A host makes it that
	// host's; without one it is GitHub's.
	livePR = regexp.MustCompile(`(?i)(?:\b([a-z0-9-]+(?:\.[a-z0-9-]+)+)(?::[0-9]+)?/)?\b([a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9._-]{0,99})(?:#|/pull/|/issues/)([0-9]{1,7})\b`)
	// A tracker's key, ABC-123. Counted only when the record knows it.
	liveTicket = regexp.MustCompile(`\b([A-Z][A-Z0-9]{1,9}-[0-9]{1,7})\b`)
	// A value with a unit: a share, a size, a temperature or money.
	liveMeasure = regexp.MustCompile(`(?i)(?:[₹$€£]\s?[0-9][0-9,]*(?:\.[0-9]+)?|\b(?:rs\.?|inr|usd|eur|gbp)\s?[0-9][0-9,]*(?:\.[0-9]+)?|\b[0-9]+(?:\.[0-9]+)?\s?(?:%|(?:gb|gib|tb|tib|mb|mib)\b|°[cf]\b))`)
	// What makes a sentence lasting rather than a reading: a decision, a
	// rule, a limit, a name, or something that recurs.
	liveLasting = regexp.MustCompile(`(?i)\b(?:decid\w*|decision|agreed|chose|rule|policy|always|never|must|should|limit\w*|threshold|quota|target|budget|plan\w*|max(?:imum)?|min(?:imum)?|cap|keep\w*|alert (?:when|if|at)|named?|called|per|a (?:day|week|month|year)|every|each|daily|weekly|monthly|yearly|annual\w*|nightly)\b`)
	// What makes a value a reading: where it stands, or when it was so.
	liveReading = regexp.MustCompile(`(?i)\b(?:at|was|were|came to|reached|hit|rose to|fell to|dropped to|down to|up to|stands at|now|currently|today|yesterday|tonight|this (?:morning|afternoon|evening|week)|on (?:mon|tues|wednes|thurs|fri|satur|sun)day|used|free|left|remaining|full)\b|\b[0-9]{1,2}:[0-9]{2}\b|\b20[0-9]{2}-[0-9]{2}-[0-9]{2}\b`)
	// What makes a mention of a work item speak of its state.
	liveStateWord = regexp.MustCompile(`(?i)\b(?:open|opened|closed|merged|review\w*|waiting|blocked|stuck|fail\w*|pass\w*|approved|draft|pending|done|progress|still|fixed|resolved|reopened|landed|shipped|broken)\b`)
	// What tells of a state of the past on purpose: "was open when Ravi left".
	livePast = regexp.MustCompile(`(?i)\b(?:was|were|had been|used to be)\b.*\b(?:when|while|before|until|at the time|back then|in those days)\b`)
)

// liveThing is one changing thing a memory speaks of.
type liveThing struct {
	kind   string // work.RefPR, work.RefTask, "item" or "measure"
	key    string // the ref, the item id, or the memory and the value
	system string // whose tools can look it up: "github", a tracker, a channel
}

// stateNow is what the tracker last said of a thing.
type stateNow struct {
	state    string // "" when the record holds none
	since    time.Time
	reported bool // since is when it was first seen so, not when it was made so
	doubted  bool // it was updated since, and the tracker gave no state
	what     string
	event    string
}

type liveRead struct {
	m       *Manager
	who     Asker
	readers []string
	loc     *time.Location
	*liveBudget
}

// liveBudget is what one read may still add, shared by every search of that
// read: WithLiveRead.
type liveBudget struct {
	mu     sync.Mutex
	seen   map[liveThing]bool
	lines  int
	chars  int
	looked int
	spent  time.Duration
}

type liveReadKey struct{}

// WithLiveRead makes everything read from memory under ctx one read: the
// limit on added lines and characters is for all of it together, and a thing
// gets its line once. Without it each search is a read of its own.
func WithLiveRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveReadKey{}, &liveBudget{seen: map[liveThing]bool{}})
}

// liveRead is nil when nothing is to be added: switched off, a reader of the
// text as written, or a caller nobody knows.
func (m *Manager) liveRead(ctx context.Context, who Asker) *liveRead {
	if !LiveFromEnv() || m == nil || m.db == nil || ctx.Value(asWrittenKey{}) != nil {
		return nil
	}
	if !who.Operator && (who.Boundary == "" || who.Conversation == "") {
		return nil
	}
	b, _ := ctx.Value(liveReadKey{}).(*liveBudget)
	if b == nil {
		b = &liveBudget{seen: map[liveThing]bool{}}
	}
	return &liveRead{m: m, who: who, readers: readersFrom(ctx), loc: OperatorLocation(), liveBudget: b}
}

// withLive puts the state now beside the memories in got. It changes nothing
// while KARMAX_MEMORY_LIVE is unset.
func (m *Manager) withLive(ctx context.Context, who Asker, got []SearchResult) []SearchResult {
	l := m.liveRead(ctx, who)
	if l == nil || len(got) == 0 {
		return got
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, liveTime-l.spent)
	defer cancel()
	lines, err := l.linesFor(ctx, got)
	l.spent += time.Since(began)
	if err != nil {
		m.log.Debug("memory: read without live lines: " + err.Error())
		return got
	}
	for i, a := range lines {
		if len(a.before)+len(a.after) == 0 {
			continue
		}
		got[i].Entry.Content = besides(a.before, got[i].Entry.Content, a.after)
		if got[i].Excerpt != "" {
			got[i].Excerpt = besides(a.before, got[i].Excerpt, a.after)
		}
	}
	return got
}

func besides(before []string, text string, after []string) string {
	parts := append(append(slices.Clone(before), text), after...)
	return strings.Join(parts, "\n")
}

// liveLine is an added line wherever it stands in a text: to where it ends
// itself, else to where take cut it short, else to the end of the text's line.
var liveLine = regexp.MustCompile(`\s*(?:(?:` + regexp.QuoteMeta(liveNowMark) + `|` + regexp.QuoteMeta(liveDayMark) + `)` +
	`(?:[^\n]{0,240}?\([^()\n]*\)\.\]|[^\n]{0,240}?…|[^\n]*)|` +
	regexp.QuoteMeta(liveAsOfMark) + `(?:[^\n\]]{0,240}\.\]|[^\n]{0,240}?…|[^\n]*))\s*`)

// errOnlyLive refuses a text that is nothing but added lines.
var errOnlyLive = errors.New("memory: this is only KARMAX's own record beside a memory, not a memory")

// withoutLive takes the added lines out of a text that is written back, with
// the switch off too: they were true of one read, and would be kept for good.
func withoutLive(text string) string {
	if !liveLine.MatchString(text) {
		return text
	}
	return strings.TrimSpace(liveLine.ReplaceAllStringFunc(text, func(line string) string {
		if strings.Contains(line, "\n") {
			return "\n"
		}
		return " "
	}))
}

// CutBesideLive cuts a memory's text with cut and keeps the lines added to it
// whole beside it, so that a line never takes the memory's own room.
func CutBesideLive(text string, cut func(string) string) string {
	if !LiveFromEnv() {
		return cut(text)
	}
	var before, after []string
	for strings.HasPrefix(text, liveNowMark) || strings.HasPrefix(text, liveDayMark) {
		line, rest, _ := strings.Cut(text, "\n")
		before, text = append(before, line), rest
	}
	if i := strings.LastIndex(text, "\n"+liveAsOfMark); i >= 0 && !strings.Contains(text[i+1:], "\n") {
		text, after = text[:i], []string{text[i+1:]}
	}
	return strings.Join(append(append(before, cut(text)), after...), " ")
}

// WithAsOf is a memory's text for a short list, which gives it most bytes and
// has no room for a line: the day it was so is added when the text speaks of
// something that changes and both fit whole.
func WithAsOf(e MemoryEntry, most int) string {
	if !LiveFromEnv() {
		return e.Content
	}
	from, _, _ := notedAt(e, OperatorLocation())
	mark := " (as of " + from.In(OperatorLocation()).Format("2 Jan 2006") + ")"
	if from.IsZero() || len(e.Content)+len(mark) > most || strings.Contains(e.Content, liveAsOfMark) ||
		!slices.ContainsFunc(liveThings(context.Background(), e), func(t liveThing) bool { return t.kind != work.RefTask }) {
		return e.Content // a ticket's key alone may be anything: UTF-8
	}
	return strings.TrimRight(e.Content, " \n") + mark
}

// notedAt is when a memory was so. One that has only a day may be of any time
// of it: from is where the day starts for the operator and to where it ends.
func notedAt(e MemoryEntry, loc *time.Location) (from, to time.Time, day bool) {
	at := EventTime(e)
	if e.OccurredAt.IsZero() {
		return at, at, false
	}
	for _, z := range []*time.Location{loc, time.UTC} {
		if t := at.In(z); t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
			y, m, d := t.Date()
			return time.Date(y, m, d, 0, 0, 0, 0, loc), time.Date(y, m, d+1, 0, 0, 0, 0, loc), true
		}
	}
	return at, at, false
}

type linesOf struct{ before, after []string }

// linesFor is what goes before and after each memory. States come first for
// the read's limit, then what was so as of then.
func (l *liveRead) linesFor(ctx context.Context, got []SearchResult) ([]linesOf, error) {
	if l.full() {
		return nil, nil
	}
	things := make([][]liveThing, len(got))
	var ask []liveThing
	for i := range got {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := got[i].Entry
		if e.ID == "" || strings.Contains(e.Content, liveNowMark) || strings.Contains(e.Content, liveDayMark) || strings.Contains(e.Content, liveAsOfMark) {
			continue // a notice of KARMAX's own, or it has its lines already
		}
		for _, t := range liveThings(ctx, e) {
			if l.seen[t] {
				continue
			}
			if t.kind == work.RefPR || t.kind == work.RefTask {
				if l.looked >= liveLookedUpMost {
					continue
				}
				l.looked++
				ask = append(ask, t)
			}
			l.seen[t] = true
			things[i] = append(things[i], t)
		}
	}
	rows, err := l.ask(ctx, ask)
	if err != nil {
		return nil, err
	}
	out := make([]linesOf, len(got))
	asOf := make([][]liveThing, len(got))
	for i, ts := range things {
		from, to, day := notedAt(got[i].Entry, l.loc)
		for _, t := range ts {
			if t.kind == work.RefPR || t.kind == work.RefTask {
				now, one := l.state(&t, rows)
				if !one {
					continue
				}
				mark := ""
				switch {
				case now.state == "" || from.IsZero():
				case day && !now.since.Before(to), !day && now.since.After(to):
					mark = liveNowMark
				case day && !now.since.Before(from):
					mark = liveDayMark
				}
				if mark != "" {
					if line, ok := l.take(l.stateLine(mark, t, now)); ok {
						out[i].before = append(out[i].before, line)
					}
					continue
				}
			}
			asOf[i] = append(asOf[i], t)
		}
	}
	for i, ts := range asOf {
		from, _, day := notedAt(got[i].Entry, l.loc)
		if len(ts) == 0 || from.IsZero() {
			continue
		}
		if line, ok := l.take(l.asOfLine(from, day, ts)); ok {
			out[i].after = []string{line}
		}
	}
	return out, ctx.Err()
}

func (l *liveRead) full() bool { return l.lines >= liveLinesMost || l.chars >= liveCharsMost }

// take counts a line against the limits of the read.
func (l *liveRead) take(line string) (string, bool) {
	if utf8.RuneCountInString(line) > liveLineChars {
		line = string([]rune(line)[:liveLineChars-1]) + "…"
	}
	if l.lines >= liveLinesMost || l.chars+len(line) > liveCharsMost {
		return "", false
	}
	l.lines++
	l.chars += len(line)
	return line, true
}

func (l *liveRead) stateLine(mark string, t liveThing, s stateNow) string {
	if s.doubted {
		return fmt.Sprintf("%s %s was %s (as of %s) and was updated since; the record does not say to what. From event %q (%s).]", mark, t.key, s.state, s.since.In(l.loc).Format("2 Jan 2006 15:04"), s.what, s.event)
	}
	since := " since "
	if s.reported {
		since = ", first reported "
	}
	return fmt.Sprintf("%s %s is %s%s%s, from event %q (%s).]", mark, t.key, s.state, since, s.since.In(l.loc).Format("2 Jan 2006 15:04"), s.what, s.event)
}

func (l *liveRead) asOfLine(noted time.Time, day bool, ts []liveThing) string {
	form := "2 Jan 2006 15:04"
	if day {
		form = "2 Jan 2006"
	}
	var tools []string
	for _, t := range ts {
		for _, name := range l.readers {
			if t.system != "" && strings.HasPrefix(strings.ToLower(name), t.system+".") && !slices.Contains(tools, name) && len(tools) < 2 {
				tools = append(tools, name)
			}
		}
	}
	line := fmt.Sprintf(liveAsOfMark+" %s; it may have changed.", noted.In(l.loc).Format(form))
	if len(tools) > 0 {
		line += " " + strings.Join(tools, " or ") + " can look it up now."
	}
	return line + "]"
}

// liveThings finds the changing things a memory speaks of, in the order
// written, at most liveThingsPerMemory. A sentence that is lasting is left out.
func liveThings(ctx context.Context, e MemoryEntry) []liveThing {
	var out []liveThing
	add := func(t liveThing) {
		if len(out) < liveThingsPerMemory && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if id := strings.TrimSpace(e.Source.Item); id != "" && len(e.Content) <= liveSentenceMost &&
		!liveLasting.MatchString(e.Content) && !livePast.MatchString(e.Content) && liveStateWord.MatchString(e.Content) {
		add(liveThing{kind: "item", key: id})
	}
	liveSentences(e.Content, func(s string) bool {
		if ctx.Err() != nil || len(out) >= liveThingsPerMemory {
			return false
		}
		if !strings.ContainsAny(s, "0123456789") || liveLasting.MatchString(s) {
			return true
		}
		if liveStateWord.MatchString(s) && !livePast.MatchString(s) {
			for _, m := range livePR.FindAllStringSubmatchIndex(s, -1) {
				if t, ok := prThing(s, m); ok {
					add(t)
				}
			}
			for _, m := range liveTicket.FindAllStringSubmatch(s, -1) {
				add(liveThing{kind: work.RefTask, key: m[1]})
			}
		}
		if liveMeasure.MatchString(s) && liveReading.MatchString(s) {
			add(liveThing{kind: "measure", key: e.ID + " " + strings.TrimSpace(liveMeasure.FindString(s)), system: strings.ToLower(e.Source.Channel)})
		}
		return true
	})
	return out
}

// prThing is the ref a match of livePR names, as workroute writes it. False
// for the end of a longer path, whose host or owner is not known.
func prThing(s string, m []int) (liveThing, bool) {
	n, err := strconv.Atoi(s[m[6]:m[7]])
	if err != nil {
		return liveThing{}, false
	}
	repo := s[m[4]:m[5]]
	if m[2] < 0 {
		if m[0] > 0 && strings.IndexByte("/.@-_", s[m[0]-1]) >= 0 {
			return liveThing{}, false
		}
	} else if h := strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(s[m[2]:m[3]]), "api."), "www."); h != "github.com" {
		return liveThing{kind: work.RefPR, key: work.PRRef(h+"/"+repo, n).Key}, true
	}
	return liveThing{kind: work.RefPR, key: work.PRRef(repo, n).Key, system: "github"}, true
}

// liveSentences gives each sentence of text to use until it returns false. A
// sentence ends at .!?; or a new line with a space or the end after it. One
// that is too long is taken by its lines, and a line too long is left out.
func liveSentences(text string, use func(string) bool) {
	const ends, space = ".!?;\n", " \t\n\r\f"
	give := func(s string) bool {
		if len(s) <= liveSentenceMost {
			return use(s)
		}
		for line := range strings.SplitSeq(s, "\n") {
			if len(line) <= liveSentenceMost && !use(line) {
				return false
			}
		}
		return true
	}
	start := 0
	for i := 0; i < len(text); i++ {
		if strings.IndexByte(ends, text[i]) >= 0 && (i+1 == len(text) || strings.IndexByte(space, text[i+1]) >= 0) {
			if !give(text[start:i]) {
				return
			}
			start = i + 1
		}
	}
	give(text[start:])
}

// ask reads what trackers said of ts, all in one query.
func (l *liveRead) ask(ctx context.Context, ts []liveThing) ([]store.WorkStateRow, error) {
	if len(ts) == 0 {
		return nil, nil
	}
	q := store.WorkStateQuery{All: l.who.Operator}
	if !q.All {
		q.Boundary, q.Audience = l.who.Boundary, workAudience(l.who.Conversation)
	}
	for _, t := range ts {
		if t.kind == work.RefPR {
			q.PRs = append(q.PRs, t.key)
		} else {
			q.Tasks = append(q.Tasks, t.key)
		}
	}
	return l.m.db.WorkStates(ctx, q)
}

// state is what the tracker last said of t, from rows, the oldest first. one
// is false when nothing at all is to be said: a key that no tracker is known
// to have, or that several have, or one only unproved events speak of.
func (l *liveRead) state(t *liveThing, rows []store.WorkStateRow) (out stateNow, one bool) {
	type place struct{ boundary, ref string }
	var from *place
	seen := l.who.Operator // others are pointed at no tool for what may be private
	forged, known := false, false
	repo, number, _ := strings.Cut(t.key, "#")
	for _, r := range inTrackersOrder(rows) {
		ref := strings.ToLower(r.Ref)
		if r.Kind != t.kind || t.kind == work.RefPR && ref != t.key || t.kind == work.RefTask && !strings.HasSuffix(ref, "/"+strings.ToLower(t.key)) {
			continue
		}
		if r.EventID == "" && !l.who.Operator {
			continue // what the asker may not see is as if it were not there
		}
		if p := (place{r.Boundary, ref}); t.kind == work.RefTask {
			if from != nil && *from != p {
				return stateNow{}, false
			}
			from = &p
			t.system, _, _ = strings.Cut(ref, "/")
		}
		if r.EventID == "" {
			continue
		}
		refs, said := saidRefs(r)
		if said != nil && !said.Checked {
			forged = true
			continue
		}
		about := false
		for _, e := range refs {
			if e.Kind != t.kind {
				continue
			}
			about = about || strings.EqualFold(e.Key, r.Ref)
			if other, n, ok := strings.Cut(strings.ToLower(e.Key), "#"); ok && t.kind == work.RefPR && n == number && other != repo {
				out = stateNow{} // the same number under a newer name: renamed
			}
		}
		if !about {
			continue
		}
		seen, known = true, true
		// A webhook's event from before this was kept may be anybody's.
		if said != nil || !byWebhook(r.What) {
			out = trackerState(out, r)
		} else if now := trackerState(out, r); now.state != out.state {
			// It is not told, but the state before it is not the one now. The
			// next proved event says the state again. One known to be unproved
			// does not get here: an outsider's post takes nothing away.
			out.doubted = out.state != ""
		}
	}
	if forged && !known {
		return stateNow{}, false
	}
	if !seen {
		t.system = ""
	}
	return out, t.kind == work.RefPR || from != nil
}

// saidRefs are the refs r's event is about and what its tracker said, nil when
// the event does not have it.
func saidRefs(r store.WorkStateRow) (refs []work.SaidRef, said *work.Said) {
	_ = json.Unmarshal([]byte(r.EventRefs), &refs)
	for _, e := range refs {
		said = cmp.Or(said, e.Said)
	}
	return refs, said
}

// byWebhook reports whether what is an event that came to tracker's webhooks.
// The others were read from the tracker by KARMAX itself.
func byWebhook(what string) bool {
	_, rest, _ := strings.Cut(what, " ")
	kind, _, _ := strings.Cut(rest, " ")
	return kind == "issue" || kind == "pull_request"
}

// inTrackersOrder are rows by the time their tracker gives, which becomes
// their time; a row without one keeps the time it came in. A thing is opened
// once, so that comes first, however late it arrived.
func inTrackersOrder(rows []store.WorkStateRow) []store.WorkStateRow {
	type placed struct {
		row   store.WorkStateRow
		order int
	}
	all := make([]placed, len(rows))
	for i, r := range rows {
		// A clock a day ahead of ours is not believed.
		if _, said := saidRefs(r); said != nil && said.At > 0 && said.At <= r.At+24*60*60 {
			r.At = said.At
		}
		all[i].row = r
		_, rest, _ := strings.Cut(r.What, " ")
		_, action, _ := strings.Cut(rest, " ")
		switch {
		case !byWebhook(r.What):
			if r.Outcome != "" {
				all[i].order = 2
			}
		case action == "opened" || action == "created":
			all[i].order = -1
		case action == "closed" || action == "resolved":
			all[i].order = 1
		case action == "reopened":
			all[i].order = 3
		}
	}
	slices.SortStableFunc(all, func(a, b placed) int {
		if (a.order < 0) != (b.order < 0) {
			return cmp.Compare(a.order, b.order)
		}
		return cmp.Or(cmp.Compare(a.row.At, b.row.At), cmp.Compare(a.order, b.order))
	})
	out := make([]store.WorkStateRow, len(all))
	for i := range all {
		out[i] = all[i].row
	}
	return out
}

// trackerState is the state after r, an event about the ref itself. Only these
// say one: "github issue|pull_request", "jira issue" and "youtrack issue" with
// the action below, and a GitHub notification that found it merged or closed.
// One that leaves the state in doubt makes it unknown; any other changes nothing.
func trackerState(was stateNow, r store.WorkStateRow) stateNow {
	set := func(state string, reported bool) stateNow {
		if state == was.state {
			was.doubted = false
			return was // since the first that said so
		}
		return stateNow{state: state, since: time.Unix(r.At, 0), reported: reported, what: r.What, event: r.EventID}
	}
	source, rest, _ := strings.Cut(r.What, " ")
	kind, action, _ := strings.Cut(rest, " ")
	if kind != "issue" && kind != "pull_request" {
		switch {
		case source != "github":
			return was
		case r.Outcome == "merged":
			return set("merged", true)
		case r.Outcome == "closed" && !strings.HasPrefix(was.state, "closed"):
			return set("closed", true)
		case r.Outcome == "" && strings.HasPrefix(was.state, "closed"):
			return stateNow{} // it did not find it closed: reopened, or not read
		}
		return was
	}
	switch action {
	case "opened", "created", "reopened":
		return set("open", false)
	case "closed":
		if kind == "pull_request" {
			return set("closed (merged or not, the event does not say)", false)
		}
		return set("closed", false)
	case "resolved":
		return set("resolved", false)
	case "deleted", "transferred":
		return stateNow{}
	}
	if to, ok := strings.CutPrefix(action, "updated → "); ok && source == "jira" {
		if to = strings.Join(strings.Fields(to), " "); to == "" || utf8.RuneCountInString(to) > 40 {
			return stateNow{}
		}
		return set(to, false)
	}
	if source == "youtrack" {
		// Its rules send what they like: a state's name, or only that it changed.
		_, said := saidRefs(r)
		if said != nil && said.State != "" && utf8.RuneCountInString(said.State) <= 40 {
			return set(strings.Join(strings.Fields(said.State), " "), false)
		}
		was.doubted = was.state != ""
	}
	return was
}

// workAudience is the audience key the record stores for a conversation: a
// long one is cut and told apart by a hash, as work.short does.
func workAudience(conversation string) string {
	if c := strings.TrimSpace(conversation); len(c) <= 190 {
		return c
	} else {
		sum := sha256.Sum256([]byte(c))
		return strings.ToValidUTF8(c[:150], "") + "~" + hex.EncodeToString(sum[:16])
	}
}
