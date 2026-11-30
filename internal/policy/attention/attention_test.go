package attention

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// fakeClock is the engine's time, moved by the test.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Set(t time.Time)     { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *fakeClock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// outbox is a fake operator channel: it records what was sent, and refuses
// the same words twice the way comms does.
type outbox struct {
	mu   sync.Mutex
	sent []string
}

func (o *outbox) send(text string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, s := range o.sent {
		if s == text {
			return comms.ErrDuplicateSend
		}
	}
	o.sent = append(o.sent, text)
	return nil
}

func (o *outbox) messages() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.sent...)
}

// day is a date in UTC, the test policy's timezone.
func at(hhmm string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", "2026-11-30 "+hhmm)
	if err != nil {
		panic(err)
	}
	return t
}

func testPolicy(cfg policy.Config) policy.Policy {
	cfg.Timezone = "UTC"
	return policy.New(cfg)
}

func openStore(t *testing.T, path string) *store.Store {
	t.Helper()
	s, err := store.New(path, zap.NewNop())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

type rig struct {
	engine *Engine
	clock  *fakeClock
	out    *outbox
	store  *store.Store
}

func newRig(t *testing.T, p policy.Policy, now time.Time) *rig {
	t.Helper()
	return rigOn(t, openStore(t, filepath.Join(t.TempDir(), "karmax.db")), p, now, &outbox{})
}

func rigOn(t *testing.T, s *store.Store, p policy.Policy, now time.Time, out *outbox) *rig {
	clk := &fakeClock{t: now}
	e := New(s, p, out.send, zap.NewNop())
	e.SetClock(clk.Now)
	return &rig{engine: e, clock: clk, out: out, store: s}
}

// chatDM is a person writing to the operator directly, which its source marks
// urgent.
func chatDM(id, sender string, when time.Time) Item {
	return Item{
		ID: id, Source: "gchat", Type: "dm", Subjects: map[string]string{"sender": sender},
		Title: sender + " asked about the release", Body: "⚠️ Urgent — " + sender + " asked about the release",
		At: when, SourceUrgent: true, NeedsYou: true, Asks: true,
	}
}

func TestTheDecisionRules(t *testing.T) {
	p := testPolicy(policy.Config{})
	day := at("12:00")
	cases := []struct {
		name string
		it   Item
		want Level
	}{
		{"a hard-floor approval", Item{Approval: true}, Critical},
		{"a critical mark", Item{Critical: true}, Critical},
		{"backlog, however urgent", Item{Backlog: true, SourceUrgent: true}, Log},
		{"a source's urgent mark", Item{SourceUrgent: true, At: day}, Urgent},
		{"a screener's escalate", Item{Screened: true, Escalate: true, At: day}, Urgent},
		{"screened urgency at the threshold", Item{Screened: true, Urgency: 0.95, At: day}, Urgent},
		{"screened urgency for the digest", Item{Screened: true, Urgency: 0.6, At: day}, Routine},
		{"a notable item", Item{Notable: true}, Routine},
		{"nothing says so", Item{Screened: true, Urgency: 0.1}, Log},
		{"urgent but hours old", Item{SourceUrgent: true, At: day.Add(-5 * time.Hour)}, Routine},
	}
	for _, c := range cases {
		if got := Decide(c.it, p, nil, day).Level; got != c.want {
			t.Errorf("%s: level %s, want %s", c.name, got, c.want)
		}
	}
}

// Held in quiet hours, delivered once at their end, as one message — and a
// restart in between neither loses it nor sends it twice.
func TestQuietHoursHoldAndReleaseExactlyOnceAcrossARestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "karmax.db")
	p := testPolicy(policy.Config{})
	s1 := openStore(t, path)
	out := &outbox{}
	r := rigOn(t, s1, p, at("02:00"), out)

	route := r.engine.Route(chatDM("event:1", "Alex Example", at("02:00")))
	if route.Page || !route.Held || route.Level != Urgent {
		t.Fatalf("an urgent item at 02:00 was %+v, want held urgent", route)
	}
	if !route.DueAt.Equal(at("08:30")) {
		t.Errorf("held until %v, want the end of quiet hours", route.DueAt)
	}
	r.clock.Set(at("03:00"))
	r.engine.Route(Item{ID: "event:2", Source: "github", Type: "push", Title: "main moved", Notable: true})
	r.engine.Sweep()
	if n := len(out.messages()); n != 0 {
		t.Fatalf("sent %d messages during quiet hours", n)
	}

	// The daemon restarts during quiet hours.
	s1.Close()
	s2 := openStore(t, path)
	r2 := rigOn(t, s2, p, at("08:31"), out)
	r2.engine.Sweep()
	r2.engine.Sweep()
	got := out.messages()
	if len(got) != 1 {
		t.Fatalf("sent %d messages at the end of quiet hours, want one: %q", len(got), got)
	}
	needs := strings.Index(got[0], "Needs you")
	handled := strings.Index(got[0], "Handled for you")
	if needs < 0 || handled < needs || !strings.Contains(got[0], "Alex Example") || !strings.Contains(got[0], "main moved") {
		t.Errorf("the digest is not needs-you then handled, one line each:\n%s", got[0])
	}

	// And again: nothing is due twice.
	s2.Close()
	s3 := openStore(t, path)
	r3 := rigOn(t, s3, p, at("19:05"), out)
	r3.engine.Sweep()
	if n := len(out.messages()); n != 1 {
		t.Errorf("after another restart, %d messages; the held items went out twice", n)
	}
}

// A digest claimed but not confirmed sent — the daemon died mid-send — is
// sent on the next sweep, and the channel's refusal of the same words is
// taken as "it went".
func TestADigestInterruptedMidSendIsFinishedNotRepeated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "karmax.db")
	p := testPolicy(policy.Config{})
	out := &outbox{}
	s1 := openStore(t, path)
	r := rigOn(t, s1, p, at("02:00"), out)
	r.engine.Route(chatDM("event:1", "Alex Example", at("02:00")))

	// It went out, and the process died before recording that.
	r.clock.Set(at("08:31"))
	due, _ := s1.DueAttentionItems(r.clock.Now())
	text := Digest(due, p.Location())
	if ok, err := s1.ClaimAttentionFlush(store.AttentionFlush{Key: "digest:x", Content: text}, []string{"event:1"}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	_ = out.send(text)

	s1.Close()
	r2 := rigOn(t, openStore(t, path), p, at("08:32"), out)
	r2.engine.Sweep()
	if n := len(out.messages()); n != 1 {
		t.Fatalf("%d messages; the interrupted digest was sent twice", n)
	}
	if pending, _ := r2.store.PendingAttentionFlushes(); len(pending) != 0 {
		t.Errorf("the digest is still pending after the channel confirmed it")
	}
}

func TestACriticalItemPagesDuringQuietHours(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	route, err := r.engine.Deliver(Item{ID: "approval:1", Source: "proposal", Approval: true, Body: "Approval needed: delete the staging bucket"})
	if err != nil {
		t.Fatal(err)
	}
	if !route.Page || route.Level != Critical {
		t.Fatalf("a hard-floor approval at 03:00 was %+v, want a critical page", route)
	}
	if got := r.out.messages(); len(got) != 1 || !strings.Contains(got[0], "staging bucket") {
		t.Errorf("sent %q, want the approval", got)
	}

	// Urgent and over before quiet hours end: waiting would mean never.
	meeting := Item{ID: "event:standup", Source: "gcal", Type: "starting", SourceUrgent: true,
		At: at("03:10"), Title: "Standup starts in 10 minutes", Body: "Standup starts in 10 minutes"}
	if route, _ := r.engine.Deliver(meeting); !route.Page || route.Level != Critical {
		t.Errorf("an item that expires before quiet hours end was %+v, want a critical page", route)
	}
}

// "Don't ping me for X" lowers the next matching event at once; removing it
// undoes that.
func TestAnExplicitPreferenceDemotesTheNextMatchAndCanBeUndone(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("12:00"))
	pr, err := r.engine.Prefer(PrefSpec{Source: "gchat", SubjectValue: "Alex", Level: "routine", Note: "don't ping me for Alex's messages"})
	if err != nil {
		t.Fatal(err)
	}
	route := r.engine.Route(chatDM("event:1", "Alex Example", at("12:00")))
	if route.Page || route.Level != Routine || route.Pref != pr.ID {
		t.Fatalf("after \"don't ping me\", a DM from Alex was %+v, want routine by the preference", route)
	}
	// Someone else still pages.
	if route := r.engine.Route(chatDM("event:2", "Sam Example", at("12:00"))); !route.Page {
		t.Errorf("a DM from someone else was %+v, want a page", route)
	}
	// Listed, so the operator can find it…
	views, _ := r.engine.Prefs()
	if len(views) != 1 || views[0].ID != pr.ID || views[0].Kind != "yours" {
		t.Fatalf("preferences listed: %+v", views)
	}
	// …and undo it.
	if ok, err := r.engine.Forget(pr.ID); err != nil || !ok {
		t.Fatalf("forget: %v %v", ok, err)
	}
	if route := r.engine.Route(chatDM("event:3", "Alex Example", at("12:00"))); !route.Page {
		t.Errorf("after undoing the preference, a DM from Alex was %+v, want a page", route)
	}
}

func TestAnExplicitPreferenceNeverLowersACriticalItem(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("12:00"))
	if _, err := r.engine.Prefer(PrefSpec{Source: "proposal", Level: "log"}); err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(Item{ID: "approval:1", Source: "proposal", Approval: true}); route.Level != Critical || !route.Page {
		t.Errorf("a hard-floor approval under a \"never tell me\" preference was %+v", route)
	}
	if _, err := r.engine.Prefer(PrefSpec{Source: "x", Level: "critical"}); err == nil {
		t.Error("a preference made something critical")
	}
}

// pageAndIgnore pages a DM from sender and lets the window pass.
func pageAndIgnore(t *testing.T, r *rig, id, sender string) Route {
	t.Helper()
	route, err := r.engine.Deliver(chatDM(id, sender, r.clock.Now()))
	if err != nil {
		t.Fatal(err)
	}
	r.clock.Add(3 * time.Hour)
	r.engine.Sweep()
	return route
}

// One ignored page is not a pattern. Several are, and lower the level of what
// is like them by one — urgent to routine, never further on that evidence.
func TestIgnoredPagesLowerALevelOnlyAfterSeveral(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	limit := r.engine.Policy().IgnoredToDemote()
	for i := 0; i < limit-1; i++ {
		if route := pageAndIgnore(t, r, "event:"+string(rune('a'+i)), "Jo Example"); !route.Page {
			t.Fatalf("page %d was demoted after only %d ignored", i+1, i)
		}
	}
	if route := pageAndIgnore(t, r, "event:last", "Jo Example"); !route.Page {
		t.Fatalf("page %d was demoted early", limit)
	}
	route := r.engine.Route(chatDM("event:next", "Jo Example", r.clock.Now()))
	if route.Page || route.Level != Routine {
		t.Fatalf("after %d ignored pages, the next was %+v, want routine", limit, route)
	}
	views, _ := r.engine.Prefs()
	if len(views) == 0 || views[0].Kind != "learned" {
		t.Errorf("the learned preference is not listed: %+v", views)
	}

	// The evidence fades: months later Jo pages again.
	r.clock.Add(6 * r.engine.Policy().HalfLife())
	if route := r.engine.Route(chatDM("event:later", "Jo Example", r.clock.Now())); !route.Page {
		t.Errorf("faded evidence still demoted: %+v", route)
	}
}

func TestIgnoredCriticalPagesTeachNothing(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	alarm := func(id string) Item {
		return Item{ID: id, Source: "aws", Type: "alarm", Subjects: map[string]string{"alarm": "api-5xx"},
			Critical: true, Body: "api-5xx is firing"}
	}
	for i := 0; i < 3*r.engine.Policy().IgnoredToDemote(); i++ {
		if _, err := r.engine.Deliver(alarm("alarm:" + string(rune('a'+i)))); err != nil {
			t.Fatal(err)
		}
		r.clock.Add(3 * time.Hour)
		r.engine.Sweep()
	}
	if route := r.engine.Route(alarm("alarm:next")); route.Level != Critical || !route.Page {
		t.Errorf("ignored critical pages were learned away: %+v", route)
	}
	prefs, _ := r.store.AttentionPrefs()
	if len(prefs) != 0 {
		t.Errorf("critical pages left learned evidence: %+v", prefs)
	}
}

// A reply about a page is useful evidence, and offsets the ignored ones.
func TestARepliedPageCountsAsUseful(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	if _, err := r.engine.Deliver(chatDM("event:1", "Jo Example", r.clock.Now())); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(10 * time.Minute)
	r.engine.Observe("tell Jo Example the release is Friday", false, r.clock.Now())
	pages, _ := r.store.AttentionPageCounts(at("00:00"))
	if pages[OutcomeUseful] != 1 {
		t.Errorf("outcomes %v, want one useful", pages)
	}
	// Pushed away: the operator's turn records it as a preference, which
	// counts the open page as unwanted — and nothing is guessed from words.
	if _, err := r.engine.Deliver(chatDM("event:2", "Lee Example", r.clock.Now())); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
	r.engine.Observe("don't ping me for this", true, r.clock.Now())
	pages, _ = r.store.AttentionPageCounts(at("00:00"))
	if pages[OutcomeUnwanted] != 0 {
		t.Errorf("outcomes %v: words were read as a preference", pages)
	}
	if _, err := r.engine.Prefer(PrefSpec{Source: "gchat", SubjectValue: "Lee Example", Level: "routine"}); err != nil {
		t.Fatal(err)
	}
	pages, _ = r.store.AttentionPageCounts(at("00:00"))
	if pages[OutcomeUnwanted] != 1 {
		t.Errorf("outcomes %v, want the open page unwanted by the preference", pages)
	}
}

func TestAnEmptyDigestIsNotSent(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("08:00"))
	r.clock.Set(at("08:31"))
	r.engine.Sweep()
	r.clock.Set(at("19:01"))
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 0 {
		t.Errorf("sent %q with nothing held", got)
	}
	// Held, then resolved before the digest: still nothing.
	r.clock.Set(at("20:00"))
	r.engine.Route(Item{ID: "x", Source: "github", Thread: "github:pr-7", Title: "PR 7 waits on review", Notable: true})
	r.engine.Resolve("github:pr-7")
	r.clock.Set(at("08:31").AddDate(0, 0, 1))
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 0 {
		t.Errorf("sent %q for an item resolved before the digest", got)
	}
	if Digest(nil, time.UTC) != "" {
		t.Error("an empty digest has text")
	}
}

// The same item is never delivered twice, and a newer item about the same
// thing replaces a held older one.
func TestDedupeStillHolds(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("12:00"))
	it := chatDM("event:1", "Alex Example", at("12:00"))
	if _, err := r.engine.Deliver(it); err != nil {
		t.Fatal(err)
	}
	route, err := r.engine.Deliver(it)
	if err != nil {
		t.Fatal(err)
	}
	if !route.Duplicate || !route.WasPaged || route.Page {
		t.Errorf("the same item again was %+v, want a duplicate of a page", route)
	}
	if n := len(r.out.messages()); n != 1 {
		t.Errorf("%d messages for one item", n)
	}

	older := Item{ID: "a", Source: "github", Thread: "github:pr-9", Title: "PR 9: checks failing", Notable: true}
	newer := Item{ID: "b", Source: "github", Thread: "github:pr-9", Title: "PR 9: checks passing", Notable: true}
	r.engine.Route(older)
	r.engine.Route(newer)
	r.clock.Set(at("19:01"))
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 2 || strings.Contains(got[1], "failing") || !strings.Contains(got[1], "passing") {
		t.Errorf("the digest carries a superseded item: %q", got)
	}
}

// A component down for less than the grace period never pages; one down
// past it pages once, and its recovery pages because the outage did.
func TestHealthChatterCollapses(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("10:00"))
	grace := r.engine.Policy().HealthGrace()

	// A blip: down and back inside the grace. No page; one digest line.
	r.engine.Health("brain", false, "brain is down")
	r.clock.Add(grace / 2)
	r.engine.Sweep()
	r.engine.Health("brain", true, "brain is back")
	if got := r.out.messages(); len(got) != 0 {
		t.Fatalf("a blip paged: %q", got)
	}
	r.clock.Set(at("19:01"))
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 1 || !strings.Contains(got[0], "brain was down") {
		t.Fatalf("the blip is not a digest line: %q", got)
	}

	// A real outage: one page, however many times it is reported down.
	r.engine.Health("brain", false, "brain is down")
	for i := 0; i < 4; i++ {
		r.clock.Add(grace / 2)
		r.engine.Health("brain", false, "brain is down")
		r.engine.Sweep()
	}
	if got := r.out.messages(); len(got) != 2 || got[1] != "brain is down" {
		t.Fatalf("an outage paged %q, want once", got)
	}
	// Its recovery pages, because the outage did.
	r.engine.Health("brain", true, "brain is back")
	if got := r.out.messages(); len(got) != 3 || got[2] != "brain is back" {
		t.Fatalf("the recovery of a paged outage: %q", got)
	}
}

func TestTheWeeklySummaryJoinsTheDigest(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	if _, err := r.engine.Deliver(chatDM("event:1", "Alex Example", r.clock.Now())); err != nil {
		t.Fatal(err)
	}
	r.engine.Observe("thanks, on it with Alex Example", false, r.clock.Now().Add(time.Minute))
	// The sweep that runs every minute queues the week's summary for the
	// next digest.
	r.clock.Set(at("09:30"))
	r.engine.Sweep()
	r.clock.Set(at("19:01"))
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 2 || !strings.Contains(got[1], "1 page sent, 100% acted on") {
		t.Fatalf("no weekly summary in the digest: %q", got)
	}
	// Once a week.
	r.clock.Set(at("19:01").AddDate(0, 0, 1))
	r.engine.Sweep()
	if n := len(r.out.messages()); n != 2 {
		t.Errorf("the weekly summary came twice in a week")
	}
}
