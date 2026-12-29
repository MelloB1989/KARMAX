// Package workfold writes what lasts of finished work to memory.
//
// An item that has been done for 10 quiet minutes is folded: the decision
// model says whether anything about it lasts. If not, the item goes to
// folded with no memory. If so, the folder claims it (folding), writes one
// memory tagged work:<id>, and marks it folded only once an exact read of
// the store shows that memory. One item a minute at most.
//
// A crash at any step leaves one memory, never two: before judging, the
// folder looks for a memory tagged with this closing of the item, and
// finishes from there. An item reopened during the fold stops it. When it is
// done again its fact is written anew, in the place of the earlier one: what
// it said before is not true beside what it says now.
//
// An item that cannot be finished, as memory refuses it or does not show it,
// is tried less and less often and never holds up the others.
package workfold

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/work"
)

// Channel is the Source.Channel of a folded memory.
const Channel = "work"

// Items is the part of the record of work the folder uses.
type Items interface {
	List(ctx context.Context, q work.Query) ([]work.Item, error)
	Get(ctx context.Context, id string) (work.Item, error)
	Events(ctx context.Context, id, audience string, limit int) ([]work.EventLine, error)
	StartFold(ctx context.Context, item string) (work.Item, error)
	FinishFold(ctx context.Context, item string) (work.Item, error)
}

// Held is a memory found by tag.
type Held struct {
	Handle string
	Tags   []string
	// Shown: an exact read of the store shows it, not only the outbox.
	Shown bool
}

// Memory is the part of memory the folder writes through.
type Memory interface {
	Save(ctx context.Context, e memory.MemoryEntry) (memory.Saved, error)
	// Said is the item's own fact in the memory at a handle, "" when it cannot
	// be told from the others.
	Said(ctx context.Context, handle, item string) (string, error)
	// Replace puts e in the place of the fact was in the memory at a handle,
	// and keeps the memory's other facts.
	Replace(ctx context.Context, handle, was string, e memory.MemoryEntry) (memory.Saved, error)
	// Tagged is every memory held or queued with this tag.
	Tagged(ctx context.Context, tag string) ([]Held, error)
}

// Verdict is the model's answer for one item.
type Verdict struct {
	Lasts bool
	Fact  string
	Why   string
	// Howto is the procedure the item carried out, when it will be done again;
	// nil for none. It is kept whether or not a fact lasts.
	Howto *memory.Howto
}

// Judge decides whether anything about a finished item lasts. earlier is what
// memory says of the item from the last time it was done, "" for nothing: then
// Fact takes its place, and Lasts false leaves it as it is.
type Judge interface {
	Lasts(ctx context.Context, it work.Item, events []work.EventLine, earlier string) (Verdict, error)
}

// Config tunes the folder. Zero fields take the defaults.
type Config struct {
	Quiet time.Duration // done this long before folding (10m)
	Every time.Duration // at most one fold per this (1m)
	Now   func() time.Time
}

// Result is one step.
type Result struct {
	Folded, Remembered, Stopped, Waiting int
	// Item is the item this step worked on, "" when none was due.
	Item string
}

// ErrNoModel: without a judge nothing is folded.
var ErrNoModel = errors.New("workfold: no model")

// Folder folds finished items into memory.
type Folder struct {
	cfg   Config
	items Items
	judge Judge
	mem   Memory
	log   *zap.Logger
	last  time.Time
	// waits are the items that could not be finished, and when to try again.
	waits map[string]wait
	// crash, in tests, fails a named step as a crash would.
	crash func(step string) error
}

type wait struct {
	until time.Time
	after time.Duration
}

const (
	firstWait = 10 * time.Minute
	lastWait  = 6 * time.Hour
)

// New makes a folder. A nil judge folds nothing.
func New(cfg Config, items Items, judge Judge, mem Memory, log *zap.Logger) *Folder {
	if cfg.Quiet <= 0 {
		cfg.Quiet = 10 * time.Minute
	}
	if cfg.Every <= 0 {
		cfg.Every = time.Minute
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if log == nil {
		log = zap.NewNop()
	}
	return &Folder{cfg: cfg, items: items, judge: judge, mem: mem, log: log, waits: map[string]wait{}}
}

// Tag is the tag of an item's memory, in small letters as the store keeps
// tags: it looks for them letter by letter.
func Tag(item string) string { return "work:" + strings.ToLower(item) }

// closingTag marks the memory of one closing of an item, so a crash is told
// from a reopened item done again.
func closingTag(it work.Item) string {
	return "work-closed:" + strings.ToLower(it.ID) + ":" + strconv.FormatInt(it.ClosedAt, 10)
}

func (f *Folder) hit(step string) error {
	if f.crash != nil {
		return f.crash(step)
	}
	return nil
}

// Step folds at most one item: one in folding that waits for its memory to
// be shown, else the oldest done one quiet long enough. It does nothing
// within a minute of the last fold.
func (f *Folder) Step(ctx context.Context) (Result, error) {
	var res Result
	now := f.cfg.Now()
	if !f.last.IsZero() && now.Sub(f.last) < f.cfg.Every {
		return res, nil
	}
	if f.judge == nil {
		return res, nil
	}
	it, ok, err := f.next(ctx, now)
	if err != nil || !ok {
		return res, err
	}
	res.Item = it.ID
	f.last = now
	err = f.fold(ctx, it, &res)
	if err == nil && res.Waiting == 0 {
		delete(f.waits, it.ID)
		return res, nil
	}
	w := f.waits[it.ID]
	if err == nil && w.after == 0 {
		// Only on its way to the store: a minute is enough the first time.
		f.waits[it.ID] = wait{until: now.Add(f.cfg.Every), after: firstWait / 2}
		return res, nil
	}
	w.after = min(max(2*w.after, firstWait), lastWait)
	w.until = now.Add(w.after)
	f.waits[it.ID] = w
	return res, err
}

func (f *Folder) waiting(item string, now time.Time) bool { return now.Before(f.waits[item].until) }

// next is the item to work on: one already folding (ours, from before a
// crash or still waiting for its read) first, then the oldest quiet done one.
func (f *Folder) next(ctx context.Context, now time.Time) (work.Item, bool, error) {
	folding, err := f.items.List(ctx, work.Query{States: []work.State{work.Folding}, Limit: 50})
	if err != nil {
		return work.Item{}, false, err
	}
	for _, it := range folding {
		if f.waiting(it.ID, now) {
			continue
		}
		held, err := f.held(ctx, it)
		if err != nil {
			return work.Item{}, false, err
		}
		if held != nil {
			return it, true, nil
		}
	}
	done, err := f.items.List(ctx, work.Query{States: []work.State{work.Done}, Limit: 500})
	if err != nil {
		return work.Item{}, false, err
	}
	var pick *work.Item
	cut := now.Add(-f.cfg.Quiet).Unix()
	for i := range done {
		it := &done[i]
		if it.UpdatedAt > cut || f.waiting(it.ID, now) {
			continue
		}
		if pick == nil || it.UpdatedAt < pick.UpdatedAt {
			pick = it
		}
	}
	if pick == nil {
		return work.Item{}, false, nil
	}
	return *pick, true, nil
}

// held is the memory written for this closing of the item, if there is one.
func (f *Folder) held(ctx context.Context, it work.Item) (*Held, error) {
	hs, err := f.mem.Tagged(ctx, closingTag(it))
	if err != nil || len(hs) == 0 {
		return nil, err
	}
	return &hs[0], nil
}

func (f *Folder) fold(ctx context.Context, it work.Item, res *Result) error {
	held, err := f.held(ctx, it)
	if err != nil {
		return err
	}
	if held != nil {
		// Written before a crash, or still on its way: finish from there.
		return f.finish(ctx, it, held.Handle, res)
	}
	if it.Status != work.Done {
		return nil
	}
	events, err := f.items.Events(ctx, it.ID, "", 30)
	if err != nil {
		return err
	}
	events = slices.DeleteFunc(events, func(e work.EventLine) bool { return e.How == work.Unsure }) // nobody has said it is this work
	old, earlier, err := f.earlier(ctx, it)
	if err != nil {
		return err
	}
	v, err := f.judge.Lasts(ctx, it, events, earlier)
	if err != nil {
		return fmt.Errorf("workfold: judging %s: %w", it.ID, err)
	}
	fact := strings.TrimSpace(v.Fact)
	if v.Lasts && fact != "" && (safety.Mask(fact) != fact || len(safety.Secrets(fact)) > 0) {
		f.log.Warn("workfold: the fact would keep a secret; folding without it", zap.String("item", it.ID))
		v.Lasts = false
	}
	if it, err = f.items.StartFold(ctx, it.ID); err != nil {
		if errors.Is(err, work.ErrState) {
			res.Stopped++
			return nil
		}
		return err
	}
	if err := f.hit("after-claim"); err != nil {
		return err
	}
	// Before the fact, whose memory is what tells a restart that this closing
	// is written. Saved twice, a how-to is still one.
	if err := f.howto(ctx, it, v.Howto); err != nil {
		return err
	}
	if !v.Lasts || fact == "" || fact == earlier {
		return f.done(ctx, it, res, earlier != "")
	}
	handle, already, err := f.write(ctx, it, old, earlier, fact, v.Why)
	if err != nil {
		return err
	}
	if already {
		// Memory said it before this item did: there is nothing to wait for.
		return f.done(ctx, it, res, true)
	}
	if err := f.hit("after-save"); err != nil {
		return err
	}
	return f.finish(ctx, it, handle, res)
}

// HowtoMemory is a Memory that keeps procedures; ManagerMemory is one.
type HowtoMemory interface {
	SaveHowto(ctx context.Context, h memory.Howto, e memory.MemoryEntry) (memory.Saved, error)
}

// howto keeps the procedure an item carried out. One that memory refuses, or
// that would hold a secret, is left out and does not stop the fold.
func (f *Folder) howto(ctx context.Context, it work.Item, h *memory.Howto) error {
	mem, ok := f.mem.(HowtoMemory)
	if h == nil || !ok || !memory.HowtosFromEnv() {
		return nil
	}
	if text := h.Text() + "\n" + strings.Join(h.Examples, "\n"); safety.Mask(text) != text || len(safety.Secrets(text)) > 0 {
		f.log.Warn("workfold: the how-to would keep a secret; folding without it", zap.String("item", it.ID))
		return nil
	}
	_, err := mem.SaveHowto(ctx, *h, f.entry(it, ""))
	var refused *memory.HowtoError
	if errors.As(err, &refused) {
		f.log.Warn("workfold: how-to left out", zap.String("item", it.ID), zap.Error(err))
		return nil
	}
	return err
}

// entry is what an item teaches, told by the item.
func (f *Folder) entry(it work.Item, content string) memory.MemoryEntry {
	at := time.Unix(it.ClosedAt, 0)
	if it.ClosedAt == 0 {
		at = f.cfg.Now()
	}
	return memory.MemoryEntry{Role: Channel, Content: content, Category: "project", Importance: 3, OccurredAt: at,
		Tags: []string{Channel},
		Source: memory.Source{Channel: Channel, Boundary: it.Boundary, Audience: it.Audience, Item: it.ID,
			MessageID: it.ClosedBy, At: at, Operator: true}}
}

// earlier is the memory of the item's last closing and what it says there.
func (f *Folder) earlier(ctx context.Context, it work.Item) (handle, said string, err error) {
	hs, err := f.mem.Tagged(ctx, Tag(it.ID))
	if err != nil {
		return "", "", err
	}
	for _, h := range hs {
		if said, err := f.mem.Said(ctx, h.Handle, it.ID); err != nil || said != "" {
			return h.Handle, said, err
		}
	}
	return "", "", nil
}

// write saves the item's fact, in the place of what it said when it was last
// done. same means another memory already says it.
func (f *Folder) write(ctx context.Context, it work.Item, old, earlier, fact, why string) (handle string, same bool, err error) {
	e := f.entry(it, fact)
	e.Tags = []string{Tag(it.ID), closingTag(it), Channel}
	var saved memory.Saved
	if earlier != "" {
		saved, err = f.mem.Replace(ctx, old, earlier, e)
	} else {
		saved, err = f.mem.Save(ctx, e)
	}
	if err != nil {
		return "", false, err
	}
	if saved.State == memory.SaveSame {
		return saved.Of, true, nil
	}
	f.log.Info("workfold: remembered", zap.String("item", it.ID), zap.String("why", why))
	return saved.ID, false, nil
}

// finish marks the item folded once an exact read shows its memory.
func (f *Folder) finish(ctx context.Context, it work.Item, handle string, res *Result) error {
	shown, err := f.shown(ctx, it, handle)
	if err != nil {
		return err
	}
	if !shown {
		res.Waiting++
		return nil
	}
	if err := f.hit("before-finish"); err != nil {
		return err
	}
	if it.Status == work.Done {
		// Found after a crash put the item back to done: claim it again.
		if _, err := f.items.StartFold(ctx, it.ID); err != nil {
			if errors.Is(err, work.ErrState) {
				res.Stopped++
				return nil
			}
			return err
		}
	}
	return f.done(ctx, it, res, true)
}

func (f *Folder) shown(ctx context.Context, it work.Item, handle string) (bool, error) {
	for _, tag := range []string{closingTag(it), Tag(it.ID)} {
		hs, err := f.mem.Tagged(ctx, tag)
		if err != nil {
			return false, err
		}
		for _, h := range hs {
			if h.Handle == handle {
				return h.Shown, nil
			}
		}
	}
	return false, nil
}

func (f *Folder) done(ctx context.Context, it work.Item, res *Result, remembered bool) error {
	if _, err := f.items.FinishFold(ctx, it.ID); err != nil {
		if errors.Is(err, work.ErrState) {
			// Reopened meanwhile, or the fold took too long: stop.
			res.Stopped++
			return nil
		}
		return err
	}
	res.Folded++
	if remembered {
		res.Remembered++
	}
	return nil
}

// ManagerMemory is Memory over the memory manager.
type ManagerMemory struct{ M *memory.Manager }

func (m ManagerMemory) Save(ctx context.Context, e memory.MemoryEntry) (memory.Saved, error) {
	return m.M.Save(ctx, e)
}

func (m ManagerMemory) Replace(ctx context.Context, handle, was string, e memory.MemoryEntry) (memory.Saved, error) {
	return m.M.ReplaceFact(memory.WithEveryMemory(ctx), handle, was, e)
}

func (m ManagerMemory) Said(ctx context.Context, handle, item string) (string, error) {
	facts, err := m.M.FactsFrom(ctx, handle, func(s memory.Source) bool { return s.Channel == Channel && s.Item == item })
	if err != nil || len(facts) == 0 {
		return "", err
	}
	return facts[len(facts)-1], nil
}

// SaveHowto keeps a procedure.
func (m ManagerMemory) SaveHowto(ctx context.Context, h memory.Howto, e memory.MemoryEntry) (memory.Saved, error) {
	return m.M.SaveHowto(ctx, h, e)
}

func (m ManagerMemory) Tagged(ctx context.Context, tag string) ([]Held, error) {
	got, err := m.M.Recall(ctx, memory.Query{Text: tag, TopK: 10, SearchOpts: memory.SearchOpts{TagsAll: []string{tag}}},
		memory.Asker{Operator: true})
	if err != nil {
		return nil, err
	}
	var out []Held
	for _, r := range got.Results {
		out = append(out, Held{Handle: r.Entry.ID, Tags: r.Entry.Tags, Shown: m.M.Shown(ctx, r.Entry.ID)})
	}
	return out, nil
}
