package attention

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
)

// throughBus is a source's event as the turn reads it: published, stored as
// JSON on the bus, read back, and made an attention item.
func throughBus(t *testing.T, e sources.Event) Item {
	t.Helper()
	evt := e.BusEvent("nexus")
	raw, err := json.Marshal(evt.Payload)
	if err != nil {
		t.Fatal(err)
	}
	evt.Payload = nil
	if err := json.Unmarshal(raw, &evt.Payload); err != nil {
		t.Fatal(err)
	}
	it := ItemFromEvent(evt)
	it.Body = "⚠️ Urgent — " + e.Title
	return it
}

func alarmFiring(at time.Time) sources.Event {
	return sources.Event{Source: "aws", Account: "prod", Type: "alarm.ALARM", Key: "alarm/api-5xx/" + at.String(),
		Title: "AWS alarm api-5xx is ALARM in prod", At: at, Urgent: true, Critical: true,
		Data: map[string]any{"alarm": "api-5xx"}}
}

func meetingSoon(now, start time.Time) sources.Event {
	return sources.Event{Source: "gcal", Account: "ops@example.com", Type: "event.starting_soon",
		Key: "gcal|soon|" + start.String(), Title: "Starting in 10 min: Standup", At: now, Urgent: true,
		Expires: start, Data: map[string]any{"calendar": "Team"}}
}

// Item 1: an alarm in ALARM at night pages at once, through the real path.
func TestAnAlarmFiringAtNightPagesThroughTheEventPath(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	route, err := r.engine.Deliver(throughBus(t, alarmFiring(at("02:59"))))
	if err != nil {
		t.Fatal(err)
	}
	if !route.Page || route.Level != Critical {
		t.Fatalf("an alarm firing at 03:00 was %+v, want a critical page", route)
	}
	if got := r.out.messages(); len(got) != 1 || !strings.Contains(got[0], "api-5xx") {
		t.Errorf("sent %q", got)
	}
	// And a reminder for a meeting before quiet hours end.
	if route := r.engine.Route(throughBus(t, meetingSoon(at("03:00"), at("03:10")))); route.Level != Critical {
		t.Errorf("a 03:10 meeting reminder at 03:00 was %+v, want critical", route)
	}
	// Once the meeting has begun the reminder is not news.
	r.clock.Set(at("03:11"))
	if route := r.engine.Route(throughBus(t, meetingSoon(at("03:01"), at("03:10")))); route.Level != Log {
		t.Errorf("a reminder for a meeting already started was %+v, want log", route)
	}
}

// Item 2: expiry beats preferences, the operator's own included.
func TestExpiryBeatsPreferences(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	if _, err := r.engine.Prefer(PrefSpec{Source: "gcal", Level: "routine"}); err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(throughBus(t, meetingSoon(at("03:00"), at("03:10")))); route.Level != Critical || !route.Page {
		t.Errorf("a preference sent a 03:10 meeting to the digest: %+v", route)
	}
	// By day the preference holds.
	r.clock.Set(at("12:00"))
	if route := r.engine.Route(throughBus(t, meetingSoon(at("12:00"), at("12:10")))); route.Level != Routine {
		t.Errorf("by day, the preference was ignored: %+v", route)
	}
}

// Item 3: an outage recorded by an earlier process that ended while the
// daemon was away neither pages "down" nor swallows the next real outage.
func TestAStaleHealthRecordIsReconciledAfterARestart(t *testing.T) {
	path := t.TempDir() + "/karmax.db"
	p := testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}})
	out := &outbox{}
	s1 := openStore(t, path)
	r1 := rigOn(t, s1, p, at("10:00"), out)
	r1.engine.Health("brain", false, "brain is down")
	s1.Close() // restarted within the grace period

	r2 := rigOn(t, openStore(t, path), p, at("11:00"), out)
	r2.engine.Sweep()
	if got := out.messages(); len(got) != 0 {
		t.Fatalf("a restart paged an outage nobody has seen since: %q", got)
	}
	// The first reading finds it up: the old outage is closed, quietly.
	r2.engine.Health("brain", true, "brain is back")
	if got := out.messages(); len(got) != 0 {
		t.Fatalf("an unpaged outage's recovery paged: %q", got)
	}
	// A real outage later pages.
	r2.clock.Set(at("14:00"))
	r2.engine.Health("brain", false, "brain is down again")
	r2.clock.Add(p.HealthGrace() + time.Minute)
	r2.engine.Health("brain", false, "brain is down again")
	r2.engine.Sweep()
	if got := out.messages(); len(got) != 1 || got[0] != "brain is down again" {
		t.Errorf("the next real outage: %q", got)
	}
}

// Item 4: a page that could not be sent is not a page: no evidence, and it
// is retried through the digest.
func TestAFailedSendIsNotAPageAndIsRetried(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	down := errors.New("whatsapp is down")
	r.engine.SetSender(func(string) error { return down })
	for i := 0; i < 2*r.engine.Policy().IgnoredToDemote(); i++ {
		if _, err := r.engine.Deliver(chatDM("event:"+string(rune('a'+i)), "Jo Example", r.clock.Now())); err == nil {
			t.Fatal("a failed send reported success")
		}
		r.clock.Add(3 * time.Hour)
		r.engine.Sweep()
	}
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); len(counts) != 0 {
		t.Errorf("failed sends were recorded as pages: %v", counts)
	}
	if prefs, _ := r.store.AttentionPrefs(); len(prefs) != 0 {
		t.Errorf("failed sends taught something: %+v", prefs)
	}
	// The channel comes back: what failed is delivered, once, as a digest.
	r.engine.SetSender(r.out.send)
	r.clock.Add(2 * time.Hour) // past any backoff
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 1 || strings.Count(got[0], "Jo Example") != 2*r.engine.Policy().IgnoredToDemote() {
		t.Errorf("the failed pages were not delivered once: %q", got)
	}
	// And a fresh DM from Jo still pages: nothing was learned.
	if route := r.engine.Route(chatDM("event:new", "Jo Example", r.clock.Now())); !route.Page {
		t.Errorf("after failed sends, a DM from Jo was %+v", route)
	}
}

// Item 4, health: a down page that could not be sent is retried.
func TestAHealthPageThatFailedIsRetried(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	r.engine.SetSender(func(string) error { return errors.New("down") })
	r.engine.Health("brain", false, "brain is down")
	r.clock.Add(r.engine.Policy().HealthGrace() + time.Minute)
	r.engine.Sweep()
	r.engine.SetSender(r.out.send)
	r.clock.Add(2 * time.Hour)
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 1 || !strings.Contains(got[0], "brain") {
		t.Errorf("the failed down page was not retried: %q", got)
	}
}

// A digest that keeps failing is retried with backoff, not every minute.
func TestAFailingDigestBacksOff(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("02:00"))
	r.engine.Route(chatDM("event:1", "Alex Example", at("02:00")))
	tries := 0
	r.engine.SetSender(func(string) error { tries++; return errors.New("down") })
	r.clock.Set(at("08:30"))
	for i := 0; i < 60; i++ {
		r.clock.Add(time.Minute)
		r.engine.Sweep()
	}
	if tries > 7 {
		t.Errorf("a failing digest was tried %d times in an hour", tries)
	}
}

func openPage(t *testing.T, r *rig, id, sender string) {
	t.Helper()
	if _, err := r.engine.Deliver(chatDM(id, sender, r.clock.Now())); err != nil {
		t.Fatal(err)
	}
	r.clock.Add(time.Minute)
}

// Item 5: only a message that quotes a page, names its subject, or tells
// KARMAX to stop paging is feedback.
func TestUnrelatedMessagesAreNoEvidence(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	openPage(t, r, "event:1", "Jo Example")
	for _, msg := range []string{
		"can you check my spam folder for the bank's invoice",
		"book the dentist, it's not important which day",
		"remind me to buy milk",
		"joke of the day please", // "jo" inside a word
	} {
		r.engine.Observe(msg, false, r.clock.Now())
	}
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUseful]+counts[OutcomeUnwanted] != 0 {
		t.Fatalf("unrelated messages counted: %v", counts)
	}
	r.engine.Observe("ok, tell Jo Example I'll look tonight", false, r.clock.Now())
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUseful] != 1 {
		t.Errorf("a reply naming the sender did not count: %v", counts)
	}

	openPage(t, r, "event:2", "Lee Example")
	r.engine.Observe("don't ping me about this", false, r.clock.Now())
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUnwanted] != 1 {
		t.Errorf("telling KARMAX to stop did not count: %v", counts)
	}
	openPage(t, r, "event:3", "Sam Example")
	r.engine.Observe("👍", true, r.clock.Now())
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUseful] != 2 {
		t.Errorf("a quoted reply did not count: %v", counts)
	}
	if AddressesPaging("not needed, irrelevant, useless spam", false) {
		t.Error("bare words were read as pushing the paging away")
	}
}

// Item 6: what one sender's ignored pages taught is about that sender.
// Silence after a page that asks nothing teaches nothing. A whole kind moves
// only when several distinct subjects agree, and undoing it undoes it.
func TestLearningStaysWithTheSubject(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	n := r.engine.Policy().IgnoredToDemote()
	for i := 0; i < n; i++ {
		pageAndIgnore(t, r, "event:jo"+string(rune('a'+i)), "Jo Example")
	}
	if route := r.engine.Route(chatDM("event:jo-next", "Jo Example", r.clock.Now())); route.Page {
		t.Errorf("Jo is still paged after %d ignored: %+v", n, route)
	}
	if route := r.engine.Route(chatDM("event:sam", "Sam Example", r.clock.Now())); !route.Page {
		t.Errorf("Jo's silence demoted Sam: %+v", route)
	}

	// Reminders ask nothing: their silence is no evidence.
	for i := 0; i < 2*n; i++ {
		it := throughBus(t, meetingSoon(r.clock.Now(), r.clock.Now().Add(10*time.Minute)))
		it.ID = "event:cal" + string(rune('a'+i))
		if _, err := r.engine.Deliver(it); err != nil {
			t.Fatal(err)
		}
		r.clock.Add(3 * time.Hour)
		r.engine.Sweep()
	}
	cal := throughBus(t, meetingSoon(r.clock.Now(), r.clock.Now().Add(10*time.Minute)))
	cal.ID = "event:cal-next"
	if route := r.engine.Route(cal); !route.Page {
		t.Errorf("unanswered reminders demoted reminders: %+v", route)
	}

	// Two more senders ignored: the kind moves for someone never seen.
	for _, who := range []string{"Lee Example", "Kim Example"} {
		for i := 0; i < n; i++ {
			pageAndIgnore(t, r, "event:"+who+string(rune('a'+i)), who)
		}
	}
	if route := r.engine.Route(chatDM("event:new-person", "Pat Example", r.clock.Now())); route.Page {
		t.Errorf("three senders ignored did not move the kind: %+v", route)
	}
	views, _ := r.engine.Prefs()
	var kindID string
	for _, v := range views {
		if strings.HasPrefix(v.ID, kindPrefPrefix) {
			kindID = v.ID
			if !strings.Contains(v.About, "every gchat dm") {
				t.Errorf("the kind is listed as %q", v.About)
			}
		}
	}
	if kindID == "" {
		t.Fatalf("the kind-wide preference is not listed: %+v", views)
	}
	// Undo it: everyone pages again, the senders it was learned from too.
	if ok, err := r.engine.Forget(kindID); err != nil || !ok {
		t.Fatalf("forget %s: %v %v", kindID, ok, err)
	}
	for _, who := range []string{"Pat Example", "Jo Example", "Lee Example"} {
		if route := r.engine.Route(chatDM("event:after-"+who, who, r.clock.Now())); !route.Page {
			t.Errorf("after undoing it, %s was %+v", who, route)
		}
	}
	if views, _ := r.engine.Prefs(); len(views) != 0 {
		t.Errorf("still in force after undo: %+v", views)
	}
}

// Undoing one subject is not undone by its kind.
func TestUndoingASubjectIsNotOverruledByItsKind(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	n := r.engine.Policy().IgnoredToDemote()
	for _, who := range []string{"Jo Example", "Lee Example", "Kim Example", "Ash Example"} {
		for i := 0; i < n; i++ {
			pageAndIgnore(t, r, "event:"+who+string(rune('a'+i)), who)
		}
	}
	if ok, err := r.engine.Forget(learnedID(store.AttentionPref{Source: "gchat", Type: "dm", SubjectKey: "sender", SubjectValue: "Jo Example"})); err != nil || !ok {
		t.Fatalf("forget: %v %v", ok, err)
	}
	if route := r.engine.Route(chatDM("event:jo-after", "Jo Example", r.clock.Now())); !route.Page {
		t.Errorf("undoing Jo was overruled by the kind: %+v", route)
	}
}

// Item 7: two notices with one title are two lines, not one superseding the
// other.
func TestDistinctItemsWithOneTitleAreBothDelivered(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("02:00"))
	for _, body := range []string{"the data volume", "the log volume"} {
		r.engine.Route(Item{ID: "notice:" + body, Source: "app.notification", Type: "alert",
			Title: "Disk 90% full — " + body, Thread: "notice:" + body, SourceUrgent: true, NeedsYou: true})
	}
	r.clock.Set(at("08:31"))
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 1 || !strings.Contains(got[0], "data volume") || !strings.Contains(got[0], "log volume") {
		t.Errorf("a notice was lost: %q", got)
	}
}

// Item 8: a digest whose key is already taken leaves its items held for the
// next sweep, rather than all day.
func TestATakenDigestKeyLeavesItemsForTheNextSweep(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("02:00"))
	r.engine.Route(chatDM("event:1", "Alex Example", at("02:00")))
	r.clock.Set(at("08:31"))
	key := "digest:" + r.clock.Now().UTC().Format(time.RFC3339Nano)
	if ok, err := r.store.ClaimAttentionFlush(store.AttentionFlush{Key: key, Content: "an earlier digest"}, nil); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	r.engine.Sweep()
	r.clock.Add(time.Minute)
	r.engine.Sweep()
	var found bool
	for _, m := range r.out.messages() {
		found = found || strings.Contains(m, "Alex Example")
	}
	if !found {
		t.Errorf("the held item was not delivered after its key was taken: %q", r.out.messages())
	}
}

// Replies that arrived while the daemon was down are read before a page is
// called ignored.
func TestARestartDoesNotCallPagesIgnoredBeforeRepliesAreRead(t *testing.T) {
	path := t.TempDir() + "/karmax.db"
	p := testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}})
	out := &outbox{}
	s1 := openStore(t, path)
	r1 := rigOn(t, s1, p, at("09:00"), out)
	if _, err := r1.engine.Deliver(chatDM("event:1", "Jo Example", at("09:00"))); err != nil {
		t.Fatal(err)
	}
	s1.Close()
	// Back at 12:00; the reply was sent at 09:30, while it was down.
	r2 := rigOn(t, openStore(t, path), p, at("12:00"), out)
	r2.engine.Sweep()
	r2.engine.Observe("tell Jo Example yes", false, at("09:30"))
	if counts, _ := r2.store.AttentionPageCounts(time.Time{}); counts[OutcomeUseful] != 1 {
		t.Errorf("the backlogged reply was not read as one: %v", counts)
	}
}

// The ItemFromEvent route marks who asks.
func TestAPersonsMessageAsksAndAnAlarmDoesNot(t *testing.T) {
	dm := throughBus(t, sources.Event{Source: "gchat", Account: "me@example.com", Type: "dm", Key: "m1",
		Title: "Jo Example wrote", Urgent: true, Data: map[string]any{"sender_name": "Jo Example"}})
	if !dm.Asks {
		t.Error("a DM does not ask")
	}
	if throughBus(t, alarmFiring(at("09:00"))).Asks {
		t.Error("an alarm asks")
	}
	_ = bus.EventWebhookFired
}
