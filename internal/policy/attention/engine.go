package attention

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Engine routes what is bound for the operator by its level, holds what
// waits, delivers digests, and learns from the operator's reactions. Its state
// is in the store, so a restart loses nothing and sends nothing twice. Safe
// for concurrent use. A nil Engine is not usable; callers keep their old path
// without one.
type Engine struct {
	store  *store.Store
	policy policy.Policy
	log    *zap.Logger

	sendMu sync.RWMutex
	send   func(text string) error

	mu  sync.Mutex // serialises sweeps and health transitions
	now func() time.Time

	// warned are the unreadable preferences already logged.
	warnMu sync.Mutex
	warned map[string]bool

	// learnMu serialises outcomes and what they teach: Observe runs on
	// conversation workers, the sweep on its own.
	learnMu sync.Mutex

	// Owned by the sweep (under mu).
	firstSweep time.Time
	// retry is when a digest whose send failed may be tried again, and how
	// many times it has failed: a channel that is down is not hammered once
	// a minute, each failure raising an alert of its own.
	retry map[string]retryState
	// observed is the components whose state was reported since this
	// process started: a component recorded down by an earlier one is not
	// paged about until it is seen to be down now.
	observed map[string]bool
}

type retryState struct {
	at    time.Time
	fails int
}

// Retry backoff for a digest that could not be sent.
const (
	retryFirst = time.Minute
	retryMax   = time.Hour
)

// unconfirmedAfter is how long a page may stay unconfirmed before the sweep
// takes it for lost — the daemon stopped mid-send — and holds it for the
// next digest instead.
const unconfirmedAfter = 10 * time.Minute

// New builds an engine. send delivers a message to the operator; nil keeps
// everything in the store (and so holds digests until one is installed).
func New(s *store.Store, p policy.Policy, send func(string) error, log *zap.Logger) *Engine {
	if log == nil {
		log = zap.NewNop()
	}
	return &Engine{store: s, policy: p, send: send, log: log, now: time.Now,
		retry: map[string]retryState{}, observed: map[string]bool{}, warned: map[string]bool{}}
}

// SetSender installs what delivers a message to the operator.
func (e *Engine) SetSender(send func(string) error) {
	e.sendMu.Lock()
	e.send = send
	e.sendMu.Unlock()
}

func (e *Engine) sender() func(string) error {
	e.sendMu.RLock()
	defer e.sendMu.RUnlock()
	return e.send
}

// SetClock replaces the clock, for tests.
func (e *Engine) SetClock(now func() time.Time) { e.now = now }

// Policy is the policy the engine applies.
func (e *Engine) Policy() policy.Policy { return e.policy }

// configPrefPrefix names a preference written in karmax.yaml.
const configPrefPrefix = "karmax.yaml:"

// configPrefs are the policy's preferences as explicit ones.
func (e *Engine) configPrefs() []store.AttentionPref {
	var out []store.AttentionPref
	for i, r := range e.policy.Preferences() {
		out = append(out, store.AttentionPref{
			ID: fmt.Sprintf("%s%d", configPrefPrefix, i+1), Explicit: true,
			Source: r.Source, Type: r.Type, SubjectKey: r.SubjectKey, SubjectValue: r.Subject,
			Contains: r.Contains, Level: r.Level, Note: r.Note,
		})
	}
	return out
}

// allPrefs are the stored preferences and those in karmax.yaml. An explicit
// one whose level cannot be read is no preference at all — never a raise,
// never a lowering — and is logged once.
func (e *Engine) allPrefs() []store.AttentionPref {
	prefs, err := e.store.AttentionPrefs()
	if err != nil {
		e.log.Warn("could not read attention preferences; deciding without them", zap.Error(err))
	}
	prefs = append(prefs, e.configPrefs()...)
	out := prefs[:0]
	for _, pr := range prefs {
		if pr.Explicit && !validPrefLevel(pr.Level) {
			e.warnMu.Lock()
			if !e.warned[pr.ID] {
				e.warned[pr.ID] = true
				e.log.Warn("attention: a preference has a level that cannot be read; it is ignored",
					zap.String("preference", pr.ID), zap.String("level", pr.Level))
			}
			e.warnMu.Unlock()
			continue
		}
		out = append(out, pr)
	}
	return out
}

// Decide is Decide with every preference and the engine's clock.
func (e *Engine) Decide(it Item) Decision {
	return Decide(it, e.policy, e.allPrefs(), e.now())
}

// Route is what happens to an item.
type Route struct {
	Decision
	// Page: deliver it now, then call Paged.
	Page bool
	// Held until DueAt, for quiet hours to end or a digest.
	Held  bool
	DueAt time.Time
	// Duplicate: this item was routed before. WasPaged says whether it
	// reached the operator on its own then, so a follow-up to it can too.
	// Unconfirmed: it was routed to page but never confirmed sent — a turn
	// retried after a crash — so whoever sends it now confirms it.
	Duplicate   bool
	WasPaged    bool
	Unconfirmed bool
	// Folded: a critical page about the same subject went out within the
	// cooldown, so this one is a digest line counting the repeats.
	Folded bool
}

// Route decides an item's level and records what happens to it: a page the
// caller delivers now and then confirms with Paged (or hands back with
// Failed), an item held for later, or a record. The same item ID is routed
// once; a second call reports it as a duplicate.
func (e *Engine) Route(it Item) Route {
	now := e.now()
	if it.ID == "" {
		it.ID = "item:" + now.UTC().Format(time.RFC3339Nano)
	}
	if prev, ok, err := e.store.GetAttentionItem(it.ID); err == nil && ok {
		lvl, _ := ParseLevel(prev.Level)
		return Route{Decision: Decision{Level: lvl, Reason: prev.Reason}, Duplicate: true,
			WasPaged:    prev.Status == store.AttentionPaged || prev.Status == store.AttentionPaging,
			Unconfirmed: prev.Status == store.AttentionPaging}
	}
	d := e.Decide(it)
	r := Route{Decision: d}
	if d.Missed {
		it.Title = "Missed: " + it.Title
	}
	if it.Condition != "" && it.Clears {
		e.Cleared(it.Condition)
	}
	if d.Level == Critical && !it.Approval && it.Condition != "" {
		// The claim is made before the send, so two items about one
		// condition cannot both page while the first is being sent.
		claimed, c, err := e.store.ClaimAttentionCondition(it.Condition, it.ID, now, e.policy.CriticalCooldown())
		if err == nil && !claimed {
			// The same condition again — an alarm flapping — inside the
			// cooldown. The first page said it; this is held as one line
			// counting the repeats, and re-pages when the cooldown ends
			// unless the condition clears first.
			at := c.PagedAt.In(e.policy.Location()).Format("15:04")
			r.Folded = true
			r.Decision = Decision{Level: Critical, Reason: fmt.Sprintf("paged at %s; again %d time%s since", at, c.Repeats, plural(c.Repeats))}
			d = r.Decision
			it.Title = fmt.Sprintf("%s — again, %d time%s since the page at %s, and not cleared", it.Title, c.Repeats, plural(c.Repeats), at)
			it.Thread = repeatThread(it.Condition)
			inserted, err := e.store.AddAttentionItem(store.AttentionItem{
				ID: it.ID, Level: d.Level.String(), Source: it.Source, Type: it.Type, Subjects: it.Subjects,
				Title: oneLine(it.Title, titleLimit), Body: it.Body, Thread: it.Thread, NeedsYou: true,
				Reason: d.Reason, Status: store.AttentionHeld, CreatedAt: now, DueAt: c.PagedAt.Add(e.policy.CriticalCooldown()),
			})
			if err != nil || !inserted {
				return Route{Decision: d, Duplicate: !inserted && err == nil}
			}
			_, _ = e.store.CloseAttentionThread(it.Thread, it.ID, store.AttentionSuperseded)
			r.Held, r.DueAt = true, c.PagedAt.Add(e.policy.CriticalCooldown())
			e.log.Info("attention folded a repeat of a condition", zap.String("item", it.ID), zap.String("condition", it.Condition))
			return r
		}
	}
	status := store.AttentionLogged
	switch d.Level {
	case Critical:
		r.Page, status = true, store.AttentionPaging
	case Urgent:
		if end := e.policy.QuietEnd(now); !end.IsZero() {
			r.Held, r.DueAt, status = true, end, store.AttentionHeld
		} else {
			r.Page, status = true, store.AttentionPaging
		}
	case Routine:
		due := e.policy.NextDigest(now)
		if due.IsZero() {
			// No digests: what is routine waits only for quiet hours, and is
			// otherwise recorded.
			due = e.policy.QuietEnd(now)
		}
		if !due.IsZero() {
			r.Held, r.DueAt, status = true, due, store.AttentionHeld
		}
	}
	if d.Level == Log {
		if it.Critical && d.Pref != "" {
			e.noteSwallowed(d.Pref, it, now)
		}
		// A record is the turn's own log and the app; a row per routine
		// event would only grow the table.
		e.log.Debug("attention: recorded only", zap.String("item", it.ID), zap.String("reason", d.Reason))
		return r
	}
	inserted, err := e.store.AddAttentionItem(store.AttentionItem{
		ID: it.ID, Level: d.Level.String(), Source: it.Source, Type: it.Type, Subjects: it.Subjects,
		Title: oneLine(it.Title, titleLimit), Body: it.Body, Thread: it.Thread, NeedsYou: it.NeedsYou,
		Reason: d.Reason, Status: status, CreatedAt: now, DueAt: r.DueAt,
	})
	if err != nil {
		// A store that cannot record is no reason to withhold a page; a held
		// item that cannot be kept is paged instead of lost, unless routine.
		e.log.Warn("attention: could not record an item", zap.String("item", it.ID), zap.Error(err))
		if r.Held && d.Level >= Urgent {
			return Route{Decision: d, Page: true}
		}
		return Route{Decision: d}
	}
	if !inserted {
		return Route{Decision: d, Duplicate: true}
	}
	if it.Thread != "" {
		// What is newer about the same thing replaces what was waiting.
		if _, err := e.store.CloseAttentionThread(it.Thread, it.ID, store.AttentionSuperseded); err != nil {
			e.log.Debug("attention: could not supersede a thread", zap.Error(err))
		}
	}
	e.log.Info("attention routed an item", zap.String("item", it.ID), zap.String("level", d.Level.String()),
		zap.Bool("page", r.Page), zap.Bool("held", r.Held), zap.String("reason", d.Reason))
	return r
}

func repeatThread(condition string) string { return "repeat:" + condition }

// Cleared ends a condition: its next return pages, and a repeat waiting to
// re-page is moot. Call it where the clearing event is first seen, whatever
// becomes of it after: an OK the screener drops still ends the outage.
func (e *Engine) Cleared(condition string) {
	if condition == "" {
		return
	}
	if err := e.store.ClearAttentionCondition(condition); err != nil {
		e.log.Debug("attention: could not clear a condition", zap.Error(err))
	}
	e.Resolve(repeatThread(condition))
}

// ClearedBy ends the condition an event reports cleared, if it does.
func (e *Engine) ClearedBy(evt bus.Event) {
	if src, ok := sources.FromBusEvent(evt); ok && src.Clears {
		e.Cleared(src.Condition)
	}
}

// noteSwallowed tells the operator what a "never tell me" preference cost
// them: the first critical item it keeps from them in a day puts a line in
// the next digest, naming the preference and how to undo it, and later ones
// that day add to its count while it waits.
func (e *Engine) noteSwallowed(prefID string, it Item, now time.Time) {
	var about string
	for _, pr := range e.allPrefs() {
		if pr.ID == prefID {
			about = describePref(pr)
		}
	}
	id := "swallowed:" + prefID + ":" + now.In(e.policy.Location()).Format("2006-01-02")
	n := 1
	if prev, ok, err := e.store.GetAttentionItem(id); err != nil {
		return
	} else if ok {
		if prev.Status != store.AttentionHeld {
			return // told once today already
		}
		if c, err := strconv.Atoi(prev.Body); err == nil {
			n = c + 1
		}
	}
	undo := "say so to undo it (attention.preferences remove " + prefID + ")"
	if strings.HasPrefix(prefID, configPrefPrefix) {
		undo = "it is in karmax.yaml under policy.prefer"
	}
	title := fmt.Sprintf("Your preference “%s” kept %d critical item%s from you today, the latest: %s — %s",
		about, n, plural(n), oneLine(it.Title, 100), undo)
	if n > 1 {
		_ = e.store.RewordAttentionItem(id, oneLine(title, titleLimit), strconv.Itoa(n))
		return
	}
	due := e.policy.NextDigest(now)
	if due.IsZero() {
		due = e.policy.QuietEnd(now)
	}
	if due.IsZero() {
		due = now
	}
	if _, err := e.store.AddAttentionItem(store.AttentionItem{
		ID: id, Level: Routine.String(), Source: "karmax", Type: "preference", Title: oneLine(title, titleLimit),
		Body: "1", NeedsYou: true, Reason: "a preference kept a critical item from you", Status: store.AttentionHeld,
		CreatedAt: now, DueAt: due,
	}); err != nil {
		e.log.Debug("attention: could not note a swallowed item", zap.Error(err))
	}
}

// titleLimit is how long a digest line may be.
const titleLimit = 240

// Paged confirms that a page reached the operator: only now is it a page,
// whose outcome is read and learned from.
func (e *Engine) Paged(it Item, d Decision) {
	if err := e.store.SetAttentionItemStatus(it.ID, store.AttentionPaged, time.Time{}); err != nil {
		e.log.Warn("attention: could not confirm a page", zap.String("item", it.ID), zap.Error(err))
	}
	if err := e.store.RecordAttentionPage(store.AttentionPage{
		ID: "page:" + it.ID, ItemID: it.ID, Source: it.Source, Type: it.Type, Subjects: it.Subjects,
		Title: oneLine(it.Title, titleLimit), Level: d.Level.String(), Reason: d.Reason, Asks: it.Asks, SentAt: e.now(),
	}); err != nil {
		e.log.Warn("attention: could not record a page", zap.String("item", it.ID), zap.Error(err))
	}
}

// Failed hands back a page that could not be sent. It is not a page — no
// evidence of anything — and it is held for the next sweep's digest, which
// retries until the channel takes it.
func (e *Engine) Failed(it Item) {
	if err := e.store.SetAttentionItemStatus(it.ID, store.AttentionHeld, e.now()); err != nil {
		e.log.Warn("attention: could not hold a page that failed", zap.String("item", it.ID), zap.Error(err))
	}
	if it.Condition != "" {
		// It did not page: the next item about the condition may.
		_ = e.store.ReleaseAttentionCondition(it.Condition, it.ID)
	}
}

// Deliver routes an item and, when it pages, sends its body (or title) to
// the operator: confirmed when the send succeeds, held for retry when it
// fails.
func (e *Engine) Deliver(it Item) (Route, error) {
	r := e.Route(it)
	if !r.Page {
		return r, nil
	}
	text := strings.TrimSpace(it.Body)
	if text == "" {
		text = strings.TrimSpace(it.Title)
	}
	send := e.sender()
	if send == nil || text == "" {
		e.Failed(it)
		return r, errors.New("attention: nothing to send the page with")
	}
	if err := send(text); err != nil && !errors.Is(err, comms.ErrDuplicateSend) {
		e.Failed(it)
		return r, err
	}
	e.Paged(it, r.Decision)
	return r, nil
}

// Resolve closes what is held about a thread: it stopped mattering before it
// was delivered.
func (e *Engine) Resolve(thread string) {
	if _, err := e.store.CloseAttentionThread(thread, "", store.AttentionResolved); err != nil {
		e.log.Debug("attention: could not resolve a thread", zap.String("thread", thread), zap.Error(err))
	}
}

// Sweep does what time makes due: digests and the end of quiet hours,
// components down past their grace, pages nobody answered, and the week's
// summary. The runtime calls it every minute and once at start.
func (e *Engine) Sweep() {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	e.sweepHealth(now)
	e.sweepIgnored(now)
	e.queueWeekly(now)
	e.flush(now)
}

// flush delivers what is due as one message, exactly once.
//
// The digest is claimed in the store — its text recorded and its items moved
// out of the held set, in one transaction — before it is sent, and marked
// sent after. A restart between the two finds it pending and sends it again;
// comms refuses the same words to the same person twice, which is what makes
// that resend safe.
func (e *Engine) flush(now time.Time) {
	send := e.sender()
	if send == nil {
		return
	}
	if lost, err := e.store.UnconfirmedAttentionPages(now.Add(-unconfirmedAfter)); err == nil {
		for _, it := range lost {
			_ = e.store.SetAttentionItemStatus(it.ID, store.AttentionHeld, now)
		}
	}
	// A digest this process failed to send is certainly unsent: when its
	// retry is due, its items rejoin what is held, so one message carries
	// everything rather than one per sweep the channel was down for. (One
	// left pending by an earlier process may have gone out before it
	// stopped: that one is resent as it was, for comms to recognise.)
	var carried retryState
	for key, r := range e.retry {
		if now.Before(r.at) {
			continue
		}
		if ok, err := e.store.ReleaseAttentionFlush(key); err == nil && ok {
			if r.fails > carried.fails {
				carried = r
			}
		}
		delete(e.retry, key)
	}
	due, err := e.store.DueAttentionItems(now)
	if err != nil {
		e.log.Warn("attention: could not read held items", zap.Error(err))
		return
	}
	// While a digest waits out its backoff the channel is failing: what
	// falls due joins it when it is retried, rather than trying the channel
	// again (and alerting again) every minute.
	waiting := false
	for _, r := range e.retry {
		waiting = waiting || now.Before(r.at)
	}
	if text := Digest(due, e.policy.Location()); text != "" && !waiting {
		ids := make([]string, 0, len(due))
		for _, it := range due {
			ids = append(ids, it.ID)
		}
		// Named for the sweep that made it: each claim is its own digest.
		key := "digest:" + now.UTC().Format(time.RFC3339Nano)
		claimed, err := e.store.ClaimAttentionFlush(store.AttentionFlush{Key: key, Content: text, CreatedAt: now}, ids)
		if claimed && carried.fails > 0 {
			// It carries what failed before: it keeps their backoff.
			carried.at = now
			e.retry[key] = carried
		}
		switch {
		case err != nil:
			e.log.Warn("attention: could not claim a digest; retried next sweep", zap.Error(err))
		case !claimed:
			e.log.Warn("attention: a digest's key was taken; its items stay held for the next sweep", zap.String("digest", key))
		}
	}
	pending, err := e.store.PendingAttentionFlushes()
	if err != nil {
		e.log.Warn("attention: could not read pending digests", zap.Error(err))
		return
	}
	for _, f := range pending {
		if r, ok := e.retry[f.Key]; ok && now.Before(r.at) {
			continue
		}
		if err := send(f.Content); err != nil && !errors.Is(err, comms.ErrDuplicateSend) {
			r := e.retry[f.Key]
			r.fails++
			wait := retryFirst << (r.fails - 1)
			if wait > retryMax || wait <= 0 {
				wait = retryMax
			}
			r.at = now.Add(wait)
			e.retry[f.Key] = r
			e.log.Warn("attention: could not send a digest; retrying later", zap.String("digest", f.Key),
				zap.Duration("in", wait), zap.Error(err))
			continue
		}
		delete(e.retry, f.Key)
		if err := e.store.FinishAttentionFlush(f.Key, now); err != nil {
			e.log.Warn("attention: could not record a digest sent", zap.String("digest", f.Key), zap.Error(err))
		}
		e.log.Info("attention sent a digest", zap.String("digest", f.Key))
	}
}

// Digest is held items as one message: what needs the operator first, then
// what was handled for them, one line each. Empty when there is nothing.
func Digest(items []store.AttentionItem, loc *time.Location) string {
	var needs, handled []string
	for _, it := range items {
		line := "• " + digestLine(it, loc)
		if it.NeedsYou {
			needs = append(needs, line)
		} else {
			handled = append(handled, line)
		}
	}
	if len(needs)+len(handled) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("🗂 While you were away")
	if n := len(needs) + len(handled); n > 1 {
		fmt.Fprintf(&b, " — %d items", n)
	}
	b.WriteString("\n")
	if len(needs) > 0 {
		b.WriteString("\nNeeds you:\n" + strings.Join(needs, "\n") + "\n")
	}
	if len(handled) > 0 {
		b.WriteString("\nHandled for you:\n" + strings.Join(handled, "\n") + "\n")
	}
	return strings.TrimSpace(b.String())
}

func digestLine(it store.AttentionItem, loc *time.Location) string {
	title := strings.TrimSpace(it.Title)
	if title == "" {
		title = oneLine(it.Body, 160)
	}
	if it.Type == "weekly" {
		return title
	}
	var tags []string
	if it.Source != "" && !strings.Contains(strings.ToLower(title), strings.ToLower(it.Source)) {
		tags = append(tags, it.Source)
	}
	if !it.CreatedAt.IsZero() && loc != nil {
		tags = append(tags, it.CreatedAt.In(loc).Format("15:04"))
	}
	if len(tags) > 0 {
		return title + " (" + strings.Join(tags, " · ") + ")"
	}
	return title
}

// oneLine is s on one line, at most n bytes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n]) + "…"
}
