package memory

// The state now, beside what memory says (KARMAX_MEMORY_LIVE).
//
// Memory rightly holds what was said then. When a memory a reader returns
// speaks of the state of something that keeps changing, the reader puts one
// line beside it:
//
//   - a work item with a number (a PR or issue, a ticket, the item the memory
//     came from) that KARMAX's own record knows something newer about: that
//     state, since when and from which event, before the memory;
//   - otherwise, and for a measured value (a number with a unit: a disk, a
//     balance), a line after it that it was so as of then, naming the tools
//     this session has that only read and can look it up now.
//
// What counts is decided by structure only, never by a model or by names: a
// ref the record knows or a GitHub repository#number in a sentence that
// speaks of a state, a value with a unit where it stands or when. A sentence
// that states a decision, a rule, a limit or something recurring is lasting
// and gets no line. The lines obey the same audience rule as memories do, whatever the
// scopes: the state of an item is told only to whoever may see its newest
// event. Nothing here calls outside KARMAX.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// LiveFromEnv reports KARMAX_MEMORY_LIVE. Unset is off: reads are as before.
func LiveFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("KARMAX_MEMORY_LIVE"))) {
	case "1", "on", "true":
		return true
	}
	return false
}

// The limits of one read: lines, and characters (about 4 to a token).
const (
	liveThingsPerMemory = 3
	liveLinesMost       = 6
	liveLineChars       = 240
	liveCharsMost       = 1000
)

// How the added lines begin, so a memory read twice gets them once.
const (
	liveNowMark  = "[Now, from KARMAX's own record, newer than the memory below:"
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

var (
	// A GitHub pull request or issue: owner/name#12, or its URL.
	livePR = regexp.MustCompile(`(?i)(?:\bgithub\.com/)?\b([a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9._-]{0,99})(?:#|/pull/|/issues/)([0-9]{1,7})\b`)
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
	liveSentence  = regexp.MustCompile(`[.!?;\n]+(?:\s|$)`)
)

// liveThing is one changing thing a memory speaks of.
type liveThing struct {
	kind   string // work.RefPR, work.RefTask, "item" or "measure"
	key    string // the ref, the item id, or the value as written
	system string // whose tools can look it up: "github", a tracker, a channel
}

// stateNow is the newest the record knows about an item.
type stateNow struct {
	name   string
	status work.State
	since  time.Time
	what   string
	event  string
	system string // whose tools can look it up
}

type liveRead struct {
	m       *Manager
	who     Asker
	readers []string
	loc     *time.Location
	*liveBudget
}

// liveBudget is what one read may still add, shared by every search and list
// of that read: WithLiveRead.
type liveBudget struct {
	mu    sync.Mutex
	seen  map[string]bool
	lines int
	chars int
}

type liveReadKey struct{}

// WithLiveRead makes everything read from memory under ctx one read: the
// limit on added lines and characters is for all of it together, and a thing
// gets its line once. Without it each search or list is a read of its own.
func WithLiveRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, liveReadKey{}, &liveBudget{seen: map[string]bool{}})
}

func (m *Manager) liveRead(ctx context.Context, who Asker) *liveRead {
	if !LiveFromEnv() || m == nil || m.db == nil {
		return nil
	}
	b, _ := ctx.Value(liveReadKey{}).(*liveBudget)
	if b == nil {
		b = &liveBudget{seen: map[string]bool{}}
	}
	return &liveRead{m: m, who: who, readers: readersFrom(ctx), loc: OperatorLocation(), liveBudget: b}
}

// withLive puts the state now beside the memories in got. It changes nothing
// while KARMAX_MEMORY_LIVE is unset.
func (m *Manager) withLive(ctx context.Context, who Asker, got []SearchResult) []SearchResult {
	l := m.liveRead(ctx, who)
	if l == nil {
		return got
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range got {
		if got[i].Entry.ID == "" {
			continue // a notice of KARMAX's own, not a memory
		}
		before, after := l.linesFor(got[i].Entry)
		if len(before)+len(after) == 0 {
			continue
		}
		got[i].Entry.Content = besides(before, got[i].Entry.Content, after)
		if got[i].Excerpt != "" {
			got[i].Excerpt = besides(before, got[i].Excerpt, after)
		}
	}
	return got
}

// listedLive is withLive for a list, the newest last: the newest are served
// first.
func (m *Manager) listedLive(ctx context.Context, who Asker, got []MemoryEntry) []MemoryEntry {
	l := m.liveRead(ctx, who)
	if l == nil {
		return got
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(got) - 1; i >= 0; i-- {
		if before, after := l.linesFor(got[i]); len(before)+len(after) > 0 {
			got[i].Content = besides(before, got[i].Content, after)
		}
	}
	return got
}

func besides(before []string, text string, after []string) string {
	parts := append(append(slices.Clone(before), text), after...)
	return strings.Join(parts, "\n")
}

// linesFor is what goes before and after one memory.
func (l *liveRead) linesFor(e MemoryEntry) (before, after []string) {
	if strings.Contains(e.Content, liveNowMark) || strings.Contains(e.Content, liveAsOfMark) {
		return nil, nil // it has its lines already: read twice in one turn
	}
	noted := e.OccurredAt
	if noted.IsZero() {
		noted = e.CreatedAt
	}
	var tools []string
	asOf := false
	for _, t := range liveThings(e) {
		if l.seen[t.kind+" "+t.key] {
			continue
		}
		l.seen[t.kind+" "+t.key] = true
		if t.kind != "measure" {
			now, known, hidden := l.state(t)
			if hidden {
				continue // neither its state nor a tool to look it up
			}
			if known && now.since.After(noted) {
				if line, ok := l.take(l.stateLine(now)); ok {
					before = append(before, line)
				}
				continue
			}
			if !known && t.kind != work.RefPR {
				continue // a key nobody knows the source of
			}
			if !known && !l.who.Operator {
				// A PR the record does not know may be a private repo's:
				// only the operator is pointed at a tool for it.
				t.system = ""
			}
			if known {
				t.system = now.system
			}
		}
		asOf = true
		for _, name := range l.readers {
			if t.system != "" && strings.HasPrefix(strings.ToLower(name), t.system+".") && !slices.Contains(tools, name) {
				tools = append(tools, name)
			}
		}
	}
	if asOf && !noted.IsZero() {
		if line, ok := l.take(l.asOfLine(noted, tools)); ok {
			after = append(after, line)
		}
	}
	return before, after
}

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

func (l *liveRead) when(t time.Time) string {
	return t.In(l.loc).Format("2 Jan 2006 15:04")
}

func (l *liveRead) stateLine(s stateNow) string {
	line := fmt.Sprintf(liveNowMark+" %s is %s since %s", s.name, s.status, l.when(s.since))
	if s.what != "" {
		line += fmt.Sprintf(", from event %q (%s)", s.what, s.event)
	}
	return line + ".]"
}

func (l *liveRead) asOfLine(noted time.Time, tools []string) string {
	line := fmt.Sprintf(liveAsOfMark+" %s; KARMAX knows nothing newer.", l.when(noted))
	if len(tools) > 2 {
		tools = tools[:2]
	}
	switch len(tools) {
	case 0:
	case 1:
		line += " " + tools[0] + " can look it up now."
	default:
		line += " " + strings.Join(tools, " or ") + " can look it up now."
	}
	return line + "]"
}

// liveThings finds the changing things a memory speaks of, in the order
// written, at most liveThingsPerMemory. A sentence that is lasting is left out.
func liveThings(e MemoryEntry) []liveThing {
	var out []liveThing
	add := func(t liveThing) {
		if len(out) < liveThingsPerMemory && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if id := strings.TrimSpace(e.Source.Item); id != "" && !liveLasting.MatchString(e.Content) && liveStateWord.MatchString(e.Content) {
		add(liveThing{kind: "item", key: id})
	}
	for _, s := range liveSentence.Split(e.Content, -1) {
		if strings.TrimSpace(s) == "" || liveLasting.MatchString(s) {
			continue
		}
		if liveStateWord.MatchString(s) {
			for _, m := range livePR.FindAllStringSubmatch(s, -1) {
				if n, err := strconv.Atoi(m[2]); err == nil {
					add(liveThing{kind: work.RefPR, key: work.PRRef(m[1], n).Key, system: "github"})
				}
			}
			for _, m := range liveTicket.FindAllStringSubmatch(s, -1) {
				add(liveThing{kind: work.RefTask, key: m[1]})
			}
		}
		if liveMeasure.MatchString(s) && liveReading.MatchString(s) {
			add(liveThing{kind: "measure", key: strings.TrimSpace(liveMeasure.FindString(s)), system: strings.ToLower(e.Source.Channel)})
		}
	}
	return out
}

// state is the newest the record knows about t that the asker may be told.
// hidden: the record knows t, but not as anything the asker may see; then
// nothing at all is said of it.
func (l *liveRead) state(t liveThing) (out stateNow, known, hidden bool) {
	err := l.m.db.WorkRead(func(tx *store.WorkTx) error {
		var ids []string
		switch t.kind {
		case "item":
			ids = []string{t.key}
		case work.RefPR:
			refs, err := tx.RefsNamed(work.RefPR, t.key, "", 4)
			if err != nil {
				return err
			}
			for _, r := range refs {
				ids = append(ids, r.ItemID)
			}
		case work.RefTask:
			refs, err := tx.RefsNamed(work.RefTask, t.key, t.key, 4)
			if err != nil {
				return err
			}
			for _, r := range refs {
				ids = append(ids, r.ItemID)
			}
		}
		for _, id := range ids {
			s, ok, err := l.itemNow(tx, id, t)
			if err != nil {
				return err
			}
			if !ok {
				hidden = true
			} else if !known || s.since.After(out.since) {
				out, known = s, true
			}
		}
		return nil
	})
	if err != nil {
		l.m.log.Debug("memory: live state unread: " + err.Error())
		return stateNow{}, false, true // unread is not "nothing newer"
	}
	if hidden {
		// One ref may name items in several places; if any is shut to the
		// asker, its line could speak of it.
		return stateNow{}, false, true
	}
	return out, known, false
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

// itemNow reads one item, following joins, and its newest event. Nothing
// unless the asker may see that event.
func (l *liveRead) itemNow(tx *store.WorkTx, id string, t liveThing) (stateNow, bool, error) {
	var it work.Item
	for hops := 0; ; hops++ {
		row, ok, err := tx.Item(id)
		if err != nil || !ok {
			return stateNow{}, false, err
		}
		if err := json.Unmarshal([]byte(row.Doc), &it); err != nil {
			return stateNow{}, false, nil
		}
		if it.JoinedInto == "" || hops >= 4 {
			break
		}
		id = it.JoinedInto
	}
	// The item's own check, apart from the note's: the operator sees all of
	// it; anyone else only an item of their own company, and of it only
	// what was said in their own chat, as the record's View does.
	audience := ""
	if !l.who.Operator {
		if l.who.Boundary == "" || it.Boundary != l.who.Boundary || l.who.Conversation == "" {
			return stateNow{}, false, nil
		}
		audience = workAudience(l.who.Conversation)
	}
	evs, err := tx.Events(it.ID, audience, 1)
	if err != nil || len(evs) == 0 {
		return stateNow{}, false, err
	}
	ev := evs[0]
	s := stateNow{name: t.key, status: it.Status, since: time.Unix(ev.At, 0), what: ev.What, event: ev.EventID, system: t.system}
	if !it.Status.Live() && it.ClosedAt > 0 {
		s.since = time.Unix(it.ClosedAt, 0)
	}
	if t.kind == "item" {
		s.name = "the work item it came from"
	}
	for _, r := range it.Refs {
		if t.kind == "item" && (r.Kind == work.RefPR || r.Kind == work.RefTask) {
			s.name = r.Key
		}
		if r.Kind == work.RefPR && s.system == "" {
			s.system = "github"
		}
		if before, _, ok := strings.Cut(r.Key, "/"); r.Kind == work.RefTask && ok && s.system == "" {
			s.system = strings.ToLower(before)
		}
	}
	return s, true, nil
}
