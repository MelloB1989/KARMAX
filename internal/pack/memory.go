package pack

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// TagPinned marks a memory every session of its company starts with. Both
// stores find a memory by its tags; neither can be asked for its pin.
const TagPinned = memory.TagPinned

// Tags are what a memory about an item, a repository and people is filed
// under: "work:" and the item, the item's own refs, "repo:" and "person:".
func Tags(it *work.Item, remote string, people []string) []string {
	var out []string
	if it != nil {
		out = append(out, "work:"+it.ID)
		for _, r := range it.Refs {
			if r.Kind == work.RefPR && r.How != work.Judged {
				out = append(out, r.Kind+":"+r.Key)
			}
		}
	}
	if repo := work.RemoteRepo(remote); repo != "" {
		out = append(out, "repo:"+repo)
	}
	for _, p := range people {
		if t := memory.PersonTag(p); t != "" {
			out = append(out, t)
		}
	}
	var uniq []string
	for _, t := range out {
		if t = strings.ToLower(t); !slices.Contains(uniq, t) {
			uniq = append(uniq, t)
		}
	}
	return uniq // the item's own first: a read takes only so many
}

// maxTags bounds one read: a store takes at most 32 tags.
const maxTags = 32

type memories struct {
	pinned, about []memory.SearchResult
	// since is when memory stopped answering, zero while it does, and from the
	// time of the oldest answer used in its place.
	since, from time.Time
}

type held struct {
	at  time.Time
	res []memory.SearchResult
}

func (b *Builder) memories(ctx context.Context, s Session, v view) (out memories) {
	if b.mem == nil || !s.Asker.Operator && s.Asker.Conversation == "" {
		return out
	}
	about := Tags(v.item, s.Remote, s.People)
	if v.item == nil && !b.has(PartOthers) {
		about = nil // a repository or a person is not what the session is on
	}
	if !b.has(PartMemories) {
		about = nil
	}
	wait := b.o.MemoryWait
	if s.wait > 0 {
		wait = min(wait, s.wait)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	get := func(tags []string) []memory.SearchResult {
		if len(tags) == 0 {
			return nil
		}
		got, since, from := b.tagged(ctx, s, tags[:min(len(tags), maxTags)])
		if !since.IsZero() {
			if out.since.IsZero() || since.Before(out.since) {
				out.since = since
			}
			if !from.IsZero() && (out.from.IsZero() || from.Before(out.from)) {
				out.from = from
			}
		}
		return got
	}
	if b.has(PartRules) {
		out.pinned = slices.DeleteFunc(get([]string{TagPinned}), func(r memory.SearchResult) bool { return !s.owns(r) })
	}
	out.about = slices.DeleteFunc(get(about), func(r memory.SearchResult) bool {
		return !s.owns(r) || slices.ContainsFunc(out.pinned, func(p memory.SearchResult) bool { return p.Entry.ID == r.Entry.ID })
	})
	return out
}

// tagged are the memories under any of tags that s may be told, newest first.
// When memory does not answer in time they are its last answer to the same
// question from the same asker, since is when it stopped, and from when that
// answer was given.
func (b *Builder) tagged(ctx context.Context, s Session, tags []string) (res []memory.SearchResult, since, from time.Time) {
	key := fmt.Sprintf("%v|%s", s.Asker, strings.Join(tags, "\x00"))
	q := b.question(ctx, key, func(ctx context.Context) (memory.Recalled, error) { return b.ask(ctx, s.Asker, tags) })
	var got struct {
		rec memory.Recalled
		err error
	}
	// Whoever comes while one hangs does not wait as long again.
	late := time.NewTimer(max(0, time.Until(q.began.Add(b.o.MemoryWait))))
	defer late.Stop()
	select {
	case <-q.done:
		// Others may wait for the same answer: this one's is its own to change.
		got.rec, got.err = q.rec, q.err
		got.rec.Results = slices.Clone(q.rec.Results)
	case <-late.C:
		got.err = errLate
	case <-ctx.Done():
		got.err = ctx.Err()
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if got.err == nil && got.rec.DegradedSince.IsZero() {
		b.down = time.Time{}
		b.held[key] = held{b.o.Now(), got.rec.Results}
		b.trim(key)
		return b.settle(s, got.rec.Results), since, from
	}
	if got.err == nil {
		// Memory keeps its own last answers, and says how old each is.
		for i, r := range got.rec.Results {
			if r.AsOf.IsZero() {
				continue
			}
			if from.IsZero() || r.AsOf.Before(from) {
				from = r.AsOf
			}
			// The age is in the text too, and would change every minute.
			if strings.HasPrefix(r.Entry.Content, "[") {
				_, got.rec.Results[i].Entry.Content, _ = strings.Cut(r.Entry.Content, "] ")
			}
		}
		return b.settle(s, got.rec.Results), got.rec.DegradedSince, from
	}
	if b.down.IsZero() {
		b.down = b.o.Now()
		b.o.Log.Warn("pack: memory did not answer; using what it last said", zap.Error(got.err))
	}
	last := b.held[key]
	return b.settle(s, last.res), b.down, last.at
}

// question is one read of memory. Sessions that ask the same at once share it,
// and a store that hangs is not asked again until it lets go.
type question struct {
	began time.Time
	done  chan struct{}
	rec   memory.Recalled
	err   error
}

var errLate = errors.New("memory did not answer in time")

// questionLimit is when a read is given up, whoever still waits for it.
const questionLimit = 10 * time.Second

func (b *Builder) question(ctx context.Context, key string, read func(context.Context) (memory.Recalled, error)) *question {
	b.mu.Lock()
	defer b.mu.Unlock()
	if q := b.asked[key]; q != nil {
		return q
	}
	q := &question{began: time.Now(), done: make(chan struct{})}
	b.asked[key] = q
	// The first to ask may leave before the others do.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), questionLimit)
	go func() {
		defer cancel()
		q.rec, q.err = read(ctx)
		b.mu.Lock()
		delete(b.asked, key)
		b.mu.Unlock()
		close(q.done)
	}()
	return q
}

// maxHeld bounds the answers kept.
const maxHeld = 500

func (b *Builder) trim(kept string) {
	if len(b.held) <= maxHeld {
		return
	}
	oldest := kept
	for k, h := range b.held {
		if h.at.Before(b.held[oldest].at) || oldest == kept {
			oldest = k
		}
	}
	delete(b.held, oldest)
}

// perRead is how many memories one read takes: more than fit in the pack, few
// enough that a store sharing one budget between them sends each whole.
const perRead = 20

// ask reads the memories under any of tags. It never asks a question: a
// store given only tags lists by them.
func (b *Builder) ask(ctx context.Context, who memory.Asker, tags []string) (memory.Recalled, error) {
	if b.mem.HasRemote() {
		rec, err := b.mem.Recall(ctx, memory.Query{TopK: perRead, SearchOpts: memory.SearchOpts{Tags: tags}}, who)
		if err != nil || !rec.DegradedSince.IsZero() {
			return rec, err
		}
		if _, healthy, why := b.mem.RemoteStatus(); !healthy {
			// It answered with local rows from before the store took over.
			return memory.Recalled{}, fmt.Errorf("memory: %s", why)
		}
		return rec, nil
	}
	// The local store matches text, tags included. What only mentions a tag
	// is dropped here.
	var out memory.Recalled
	for _, t := range tags {
		rec, err := b.mem.Recall(ctx, memory.Query{Text: t, TopK: 10 * perRead, Exact: true}, who)
		if err != nil {
			return out, err
		}
		for _, r := range rec.Results {
			if slices.ContainsFunc(r.Entry.Tags, func(x string) bool { return strings.EqualFold(strings.TrimSpace(x), t) }) {
				out.Results = append(out.Results, r)
			}
		}
	}
	return out, nil
}

// relatedMark starts what a store adds about other memories. Those are not
// what was asked for, and may be another company's.
const relatedMark = "\n  ↳ "

// settle is keep, newest first.
func (b *Builder) settle(s Session, in []memory.SearchResult) []memory.SearchResult {
	out := b.keep(s, in)
	slices.SortFunc(out, func(x, y memory.SearchResult) int {
		return cmp.Or(memory.EventTime(y.Entry).Compare(memory.EventTime(x.Entry)), cmp.Compare(x.Entry.ID, y.Entry.ID))
	})
	return out
}

// keep is what s may be told, each once. The rule is applied here again
// because Recall applies it only where scopes are on.
func (b *Builder) keep(s Session, in []memory.SearchResult) []memory.SearchResult {
	var out []memory.SearchResult
	seen := map[string]bool{}
	for _, r := range in {
		src := r.Entry.Source
		if r.Entry.ID == "" || seen[r.Entry.ID] || strings.HasPrefix(r.Entry.ID, "n_") || !s.may(src.Audience, src.Boundary) {
			continue
		}
		// One company's memory stays out of a session of another's.
		if s.Asker.Operator && src.Boundary != "" && src.Boundary != s.Boundary && !s.everywhere() {
			continue
		}
		seen[r.Entry.ID] = true
		out = append(out, r)
	}
	return out
}

// owns reports a memory that may be of the session's company: not one whose
// store does not say where it came from, as with scopes off, unless it is filed
// under the session's own item.
func (s Session) owns(r memory.SearchResult) bool {
	return s.everywhere() || !s.Asker.Operator || s.onItem(r) || s.Boundary != "" && r.Entry.Source.Known()
}

func (s Session) onItem(r memory.SearchResult) bool {
	return s.itemTag != "" && slices.ContainsFunc(r.Entry.Tags, func(t string) bool { return strings.EqualFold(t, s.itemTag) })
}

// company names whose a memory is where that does not go without saying.
func (s Session) company(r memory.SearchResult) string {
	switch b := r.Entry.Source.Boundary; {
	case !s.Asker.Operator || s.onItem(r) && !s.everywhere():
		return ""
	case b == "":
		return "(company not known) "
	case s.everywhere():
		return "(" + b + ") "
	}
	return ""
}

// pinnedLine is a pinned memory with all it says: which of a document's facts
// was pinned is not known, and its last one may be about something else.
func (b *Builder) pinnedLine(s Session, r memory.SearchResult) string {
	own, _, _ := strings.Cut(r.Entry.Content, relatedMark)
	t := "- " + s.company(r) + line(reSection.ReplaceAllString("\n"+own, "\n"), 500)
	if s.Asker.Operator {
		t += " (id: " + r.Entry.ID + ")"
	}
	return t
}

var reSection = regexp.MustCompile(`\n## [^\n]*`)

func (b *Builder) memoryLine(s Session, r memory.SearchResult) string {
	t := "- "
	if at := memory.EventTime(r.Entry); !at.IsZero() {
		t += at.In(b.o.Location).Format(time.DateOnly) + " "
	}
	t += s.company(r)
	own, _, _ := strings.Cut(r.Entry.Content, relatedMark)
	text, earlier := newestFact(own)
	t += line(text, 240)
	if earlier > 0 {
		t += fmt.Sprintf(" (+%d earlier)", earlier)
	}
	if s.Asker.Operator {
		t += " (id: " + r.Entry.ID + ")"
	}
	return t
}

// newestFact is the last fact of a document of several, and how many come
// before it. A store adds each new fact about a subject at the end.
func newestFact(doc string) (string, int) {
	parts := strings.Split("\n"+strings.TrimSpace(doc), "\n## ")
	last := parts[len(parts)-1]
	if len(parts) > 1 {
		if head, body, ok := strings.Cut(last, "\n"); ok && strings.TrimSpace(body) != "" {
			last = body
		} else {
			last = head
		}
	}
	n := len(parts) - 1
	if strings.TrimSpace(parts[0]) == "" && n > 0 {
		n--
	}
	return last, n
}

func (b *Builder) newest(s Session, about []memory.SearchResult) Part {
	return fill(PartMemories, "Newest memories about this", capMemories, len(about),
		func(i int) string { return b.memoryLine(s, about[i]) }, searchHint(s, len(about)))
}

// searchHint says where the rest is. A full read may not have been all.
func searchHint(s Session, read int) string {
	t := ""
	if read >= perRead {
		t = ", and maybe older ones"
	}
	if s.Asker.Operator {
		t += " (karmax memory search)"
	}
	return t
}

// The shares of the second part. The rules get what the other two leave.
const (
	capAbout  = 450
	capPinned = 700
)

// rules is the second part: the operator's rules, who they are, and pinned
// memories. Only what a session may see: for somebody else, the last.
func (b *Builder) rules(s Session, pinned []memory.SearchResult) Part {
	pins := fill(PartRules, "Always true", capPinned, len(pinned), func(i int) string { return b.pinnedLine(s, pinned[i]) }, searchHint(s, len(pinned)))
	out := Part{Name: PartRules, Left: pins.Left}
	about := ""
	if s.Asker.Operator && !s.HasAbout {
		if t := prose(b.o.About()); t != "" {
			about = "## The operator\n" + cut(t, capAbout-20) + "\n\n"
		}
	}
	rules := ""
	if s.Asker.Operator && !s.HasRules {
		if lines := strings.Split(prose(b.o.Rules()), "\n"); lines[0] != "" {
			p := fill(PartRules, "The operator's rules", capRules-size(about)-size(pins.Text), len(lines),
				func(i int) string { return cut(lines[i], 400) }, " lines (the operator's rules.md)")
			rules, out.Left = p.Text, out.Left+p.Left
		}
	}
	out.Text = rules + about + pins.Text
	if out.Text == "" {
		return Part{}
	}
	return out
}

// prose is a file's text without credentials, headings of its own rank or
// blank lines.
func prose(s string) string {
	var out []string
	for _, l := range strings.Split(plain(s), "\n") {
		l = strings.TrimRight(l, " \t\r")
		if h := strings.TrimLeft(l, "#"); h != l && strings.HasPrefix(h, " ") {
			l = "**" + strings.TrimSpace(h) + "**"
		}
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
