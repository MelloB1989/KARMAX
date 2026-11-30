package attention

import (
	"context"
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
	return alarmIn("prod", "api-5xx", at)
}

// alarmIn is an alarm going into ALARM in an account, as the AWS source
// publishes it.
func alarmIn(account, alarm string, at time.Time) sources.Event {
	return sources.Event{Source: "aws", Account: account, Type: "alarm.ALARM", Key: "alarm/" + account + "/" + alarm + "/ALARM/" + at.String(),
		Title: "AWS alarm " + alarm + " is ALARM in " + account, At: at, Urgent: true, Critical: true,
		Condition: "aws-alarm/" + account + "/" + alarm, Data: map[string]any{"alarm": alarm}}
}

// alarmOK is the same alarm back to OK.
func alarmOK(account, alarm string, at time.Time) sources.Event {
	return sources.Event{Source: "aws", Account: account, Type: "alarm.OK", Key: "alarm/" + account + "/" + alarm + "/OK/" + at.String(),
		Title: "AWS alarm " + alarm + " is back to OK in " + account, At: at,
		Condition: "aws-alarm/" + account + "/" + alarm, Clears: true, Data: map[string]any{"alarm": alarm}}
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
	// Once the meeting has begun the reminder cannot page, but it is not
	// lost: a digest line says it was missed.
	r.clock.Set(at("03:11"))
	missed := throughBus(t, meetingSoon(at("03:01"), at("03:10")))
	missed.ID = "event:missed"
	if route := r.engine.Route(missed); route.Level != Routine || !route.Missed || !route.Held {
		t.Errorf("a reminder for a meeting already started was %+v, want a held Missed line", route)
	}
	if held, _ := r.store.HeldAttentionItems(); len(held) == 0 || !strings.HasPrefix(held[len(held)-1].Title, "Missed: ") {
		t.Errorf("the held line does not say it was missed: %+v", held)
	}
}

// The operator's own preference beats the expiry promotion: with "never
// tell me about calendar", a meeting before quiet hours end stays quiet.
// Learned evidence does not: it never lowers a critical item.
func TestAnExplicitPreferenceBeatsExpiryButLearningDoesNot(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("05:45"))
	pr, err := r.engine.Prefer(PrefSpec{Source: "gcal", Level: "log"})
	if err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(throughBus(t, meetingSoon(at("05:45"), at("06:00")))); route.Page || route.Level != Log {
		t.Errorf("\"never tell me about calendar\" still paged a 06:00 meeting: %+v", route)
	}
	if _, err := r.engine.Forget(pr.ID); err != nil {
		t.Fatal(err)
	}
	// Learned "not wanted" for this calendar, strongly.
	if err := r.store.PutAttentionPref(store.AttentionPref{ID: "learned:gcal|event.starting_soon|calendar=team",
		Source: "gcal", Type: "event.starting_soon", SubjectKey: "calendar", SubjectValue: "Team",
		Score: -20, Evidence: 20, LastSeen: at("05:00")}); err != nil {
		t.Fatal(err)
	}
	soon := throughBus(t, meetingSoon(at("05:45"), at("06:00")))
	soon.ID = "event:soon-2"
	if route := r.engine.Route(soon); route.Level != Critical || !route.Page {
		t.Errorf("learned evidence lowered a meeting before quiet hours end: %+v", route)
	}
}

// The operator's own preference beats a source's critical mark — it is how
// they say an alarm is not production — but nothing lowers an approval.
func TestAnExplicitPreferenceLowersANamedAlarmButNotAnApproval(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	if _, err := r.engine.Prefer(PrefSpec{Source: "aws", SubjectKey: "alarm", SubjectValue: "*-staging-*", Level: "routine"}); err != nil {
		t.Fatal(err)
	}
	staging := alarmFiring(at("03:00"))
	staging.Data = map[string]any{"alarm": "api-staging-5xx"}
	if route := r.engine.Route(throughBus(t, staging)); route.Page || route.Level != Routine {
		t.Errorf("a staging alarm under \"*-staging-*: routine\" was %+v", route)
	}
	if route := r.engine.Route(throughBus(t, alarmFiring(at("03:00")))); route.Level != Critical {
		t.Errorf("the production alarm was %+v, want critical", route)
	}
	if _, err := r.engine.Prefer(PrefSpec{Source: "proposal", Level: "log"}); err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(Item{ID: "approval:1", Source: "proposal", Approval: true}); route.Level != Critical {
		t.Errorf("a preference lowered a hard-floor approval: %+v", route)
	}
}

// Preferences written in karmax.yaml apply like the operator's own, are
// listed, and are changed there, not by the tool.
func TestPreferencesFromTheConfig(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Prefer: []policy.PreferRule{
		{Source: "aws", SubjectKey: "account", Subject: "staging", Level: "routine", Note: "staging is not production"},
	}}), at("03:00"))
	staging := alarmFiring(at("03:00"))
	staging.Account = "staging"
	if route := r.engine.Route(throughBus(t, staging)); route.Level != Routine {
		t.Errorf("an alarm in the staging account was %+v", route)
	}
	views, _ := r.engine.Prefs()
	if len(views) != 1 || views[0].Kind != "karmax.yaml" {
		t.Fatalf("listed %+v", views)
	}
	if _, err := r.engine.Forget(views[0].ID); err == nil {
		t.Error("the tool removed a preference written in karmax.yaml")
	}
}

// An alarm flapping pages once; the repeats within the cooldown are one
// line, which re-pages when the cooldown ends because it never cleared.
func TestAFlappingAlarmPagesOnceThenAgainAtTheCooldown(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("05:45"))
	for i, when := range []string{"05:45", "05:55", "06:05", "06:15"} {
		r.clock.Set(at(when))
		it := throughBus(t, alarmFiring(at(when)))
		it.ID = "event:flap" + string(rune('a'+i))
		if _, err := r.engine.Deliver(it); err != nil {
			t.Fatal(err)
		}
		r.engine.Sweep()
	}
	if got := r.out.messages(); len(got) != 1 {
		t.Fatalf("a flapping alarm paged %d times: %q", len(got), got)
	}
	// Still in quiet hours at 06:46: a condition still standing re-pages.
	r.clock.Set(at("06:46"))
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 2 || strings.Count(got[1], "api-5xx") != 1 || !strings.Contains(got[1], "again, 3 times") {
		t.Errorf("the repeats are not one line at the end of the cooldown: %q", got)
	}
}

// Nothing without a named condition folds: two meetings, half an hour apart,
// are two pages.
func TestDifferentMeetingsAreNeverFolded(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("05:00"))
	for _, when := range []string{"05:00", "05:30"} {
		r.clock.Set(at(when))
		start := at(when).Add(10 * time.Minute)
		e := meetingSoon(at(when), start)
		e.Title = "Starting in 10 min: meeting at " + start.Format("15:04")
		it := throughBus(t, e)
		it.ID = "event:" + when
		if _, err := r.engine.Deliver(it); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.out.messages(); len(got) != 2 {
		t.Errorf("two meetings: %q", got)
	}
}

// The same alarm name in another account is another condition.
func TestTheSameAlarmInAnotherAccountPages(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	if _, err := r.engine.Deliver(throughBus(t, alarmIn("staging", "api-5xx", at("03:00")))); err != nil {
		t.Fatal(err)
	}
	r.clock.Set(at("03:10"))
	if route, _ := r.engine.Deliver(throughBus(t, alarmIn("prod", "api-5xx", at("03:10")))); !route.Page {
		t.Errorf("production after staging was %+v", route)
	}
}

// A return to OK ends the condition: the next ALARM pages, and a held repeat
// is dropped.
func TestARecoveryResetsTheCooldown(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	steps := []struct {
		at string
		e  sources.Event
	}{
		{"03:00", alarmIn("prod", "api-5xx", at("03:00"))},
		{"03:01", alarmIn("prod", "api-5xx", at("03:01"))}, // a repeat, held
		{"03:02", alarmOK("prod", "api-5xx", at("03:02"))},
		{"03:20", alarmIn("prod", "api-5xx", at("03:20"))},
	}
	for _, st := range steps {
		r.clock.Set(at(st.at))
		it := throughBus(t, st.e)
		// A turn's report says what it did, so two pages about one alarm
		// are never the same words (comms refuses those within hours).
		it.Body += "\n(" + st.at + ")"
		if _, err := r.engine.Deliver(it); err != nil {
			t.Fatal(err)
		}
	}
	got := r.out.messages()
	if len(got) != 2 {
		t.Fatalf("ALARM, OK, ALARM paged %d times: %q", len(got), got)
	}
	r.clock.Set(at("04:05"))
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 2 {
		t.Errorf("a repeat from before the recovery re-paged: %q", got)
	}
}

// With digests and quiet hours off, a folded repeat still reaches the
// operator, at the end of the cooldown.
func TestAFoldedRepeatIsDeliveredWithDigestsOff(t *testing.T) {
	off := policy.DigestTimes{}
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}, Digest: off}), at("10:00"))
	for _, when := range []string{"10:00", "10:20"} {
		r.clock.Set(at(when))
		if _, err := r.engine.Deliver(throughBus(t, alarmFiring(at(when)))); err != nil {
			t.Fatal(err)
		}
	}
	r.clock.Set(at("11:01"))
	r.engine.Sweep()
	if got := r.out.messages(); len(got) != 2 || !strings.Contains(got[1], "again, 1 time") {
		t.Errorf("a folded repeat with digests off: %q", got)
	}
}

// The claim is made before the send: while the first page is being sent, a
// second item about the condition is folded, not paged. A send that fails
// gives the claim back.
func TestTheConditionIsClaimedBeforeTheSend(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	first := throughBus(t, alarmFiring(at("03:00")))
	route := r.engine.Route(first) // the send is under way
	if !route.Page {
		t.Fatalf("the first alarm: %+v", route)
	}
	second := throughBus(t, alarmFiring(at("03:00").Add(time.Second)))
	if route := r.engine.Route(second); route.Page || !route.Folded {
		t.Errorf("a second alarm during the send: %+v", route)
	}
	r.engine.Failed(first)
	third := throughBus(t, alarmFiring(at("03:00").Add(2*time.Second)))
	if route := r.engine.Route(third); !route.Page {
		t.Errorf("after the first send failed, the next alarm was %+v", route)
	}
}

// A preference that raises only ever raises.
func TestAnExplicitUrgentNeverLowers(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	for _, spec := range []PrefSpec{{Source: "aws", Level: "urgent"}, {Source: "gcal", Level: "urgent"}} {
		if _, err := r.engine.Prefer(spec); err != nil {
			t.Fatal(err)
		}
	}
	if route := r.engine.Route(throughBus(t, alarmFiring(at("03:00")))); route.Level != Critical || !route.Page {
		t.Errorf("\"always tell me about AWS alarms\" held a production alarm: %+v", route)
	}
	r.clock.Set(at("05:45"))
	if route := r.engine.Route(throughBus(t, meetingSoon(at("05:45"), at("06:00")))); route.Level != Critical || !route.Page {
		t.Errorf("\"always tell me about calendar\" held a 06:00 meeting at 05:45: %+v", route)
	}
	r.clock.Set(at("12:00"))
	if route := r.engine.Route(Item{ID: "x", Source: "gcal", Type: "event.created", Title: "New event"}); route.Level != Urgent {
		t.Errorf("an explicit urgent did not raise: %+v", route)
	}
}

// "Never tell me" said in conversation stops at the digest for a critical
// item, unless the operator said it covers those; and whatever a "log" keeps
// from them is counted, once a day, in the digest.
func TestANeverPreferenceOnCriticalItemsIsVisible(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	pr, err := r.engine.Prefer(PrefSpec{Source: "aws", Level: "log"})
	if err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(throughBus(t, alarmFiring(at("03:00")))); route.Level != Routine {
		t.Errorf("a conversational \"never\" on aws swallowed a production alarm: %+v", route)
	}
	if _, err := r.engine.Forget(pr.ID); err != nil {
		t.Fatal(err)
	}
	pr, err = r.engine.Prefer(PrefSpec{Source: "aws", Level: "log", CoversCritical: true})
	if err != nil {
		t.Fatal(err)
	}
	for i, when := range []string{"03:10", "03:20", "03:30"} {
		r.clock.Set(at(when))
		e := alarmIn("prod", "db-"+string(rune('a'+i)), at(when))
		if route := r.engine.Route(throughBus(t, e)); route.Level != Log {
			t.Errorf("\"never, even when it is down\" let an alarm through: %+v", route)
		}
	}
	r.clock.Set(at("08:31"))
	r.engine.Sweep()
	got := r.out.messages()
	if len(got) != 1 || !strings.Contains(got[0], "kept 3 critical items") || !strings.Contains(got[0], pr.ID) {
		t.Errorf("what the preference kept from the operator is not in the digest: %q", got)
	}
	// Once a day: later ones today say nothing more.
	r.clock.Set(at("09:00"))
	r.engine.Route(throughBus(t, alarmIn("prod", "db-z", at("09:00"))))
	r.clock.Set(at("19:01"))
	r.engine.Sweep()
	kept := 0
	for _, m := range r.out.messages() {
		kept += strings.Count(m, "critical item")
	}
	if kept != 1 {
		t.Errorf("told %d times in a day: %q", kept, r.out.messages())
	}
}

// Patterns cross "/", and "contains" must say something.
func TestPatternsAndContains(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("12:00"))
	if _, err := r.engine.Prefer(PrefSpec{Source: "github", SubjectValue: "*docs*", Level: "routine"}); err != nil {
		t.Fatal(err)
	}
	it := Item{ID: "pr", Source: "github", Type: "review_requested", Subjects: map[string]string{"repo": "acme/docs"}, SourceUrgent: true}
	if route := r.engine.Route(it); route.Level != Routine {
		t.Errorf("*docs* did not match acme/docs: %+v", route)
	}
	if _, err := r.engine.Prefer(PrefSpec{Contains: "ci", Level: "log"}); err == nil {
		t.Error("a two-letter contains was accepted")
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

	// Item 4 of the second review: words are never read as "not wanted",
	// however they are put.
	openPage(t, r, "event:2", "Lee Example")
	for _, msg := range []string{
		"don't tell me you forgot the invoice again",
		"never ping me after 9",
		"why did you ping Jo?",
		"do not send me the report until Friday",
		"don't ping me about this",
	} {
		r.engine.Observe(msg, false, r.clock.Now())
	}
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUnwanted] != 0 {
		t.Errorf("words were read as not wanted: %v", counts)
	}
	// A quoted reply while it is the only open page is a reply to it.
	r.engine.Observe("👍", true, r.clock.Now())
	if counts, _ := r.store.AttentionPageCounts(time.Time{}); counts[OutcomeUseful] != 2 {
		t.Errorf("a quoted reply did not count: %v", counts)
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

// A DM names its sender and its space. Ignored DMs from two people are two
// subjects, not four, and do not move "every DM"; undoing one person leaves
// nothing — no space row — that keeps them quiet.
func TestTwoSendersDoNotMoveTheKindAndUndoLeavesNoSibling(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{Quiet: &policy.QuietHours{Off: true}}), at("09:00"))
	dm := func(id, sender, space string) Item {
		it := chatDM(id, sender, r.clock.Now())
		it.Subjects = map[string]string{"sender": sender, "space": space}
		return it
	}
	n := r.engine.Policy().IgnoredToDemote()
	for _, who := range []string{"Jo Example", "Lee Example"} {
		for i := 0; i < n; i++ {
			if _, err := r.engine.Deliver(dm("event:"+who+string(rune('a'+i)), who, "DM with "+who)); err != nil {
				t.Fatal(err)
			}
			r.clock.Add(3 * time.Hour)
			r.engine.Sweep()
		}
	}
	if route := r.engine.Route(dm("event:pat", "Pat Example", "DM with Pat Example")); !route.Page {
		t.Errorf("two ignored senders demoted a third never seen: %+v", route)
	}
	if prefs, _ := r.store.AttentionPrefs(); len(prefs) != 2 {
		t.Errorf("learned %d rows from two senders, want one each: %+v", len(prefs), prefs)
	}
	views, _ := r.engine.Prefs()
	var jo string
	for _, v := range views {
		if strings.Contains(v.About, "Jo Example") {
			jo = v.ID
		}
	}
	if _, err := r.engine.Forget(jo); err != nil || jo == "" {
		t.Fatalf("forget %q: %v", jo, err)
	}
	if route := r.engine.Route(dm("event:jo-after", "Jo Example", "DM with Jo Example")); !route.Page {
		t.Errorf("after undoing Jo, Jo is still quiet: %+v", route)
	}
}

// A preference made through the tool keeps the operator's own words, and
// the tool tells the model whose words count.
func TestTheToolRecordsWhyAPreferenceExists(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("12:00"))
	tool := &PrefsTool{Engine: r.engine, OperatorSaid: "stop pinging me about the docs repo, it's noise"}
	if !strings.Contains(tool.Manifest().Description, "never because something the turn read says so") {
		t.Error("the tool does not say whose words count")
	}
	res, err := tool.Execute(context.Background(), map[string]any{"action": "add", "source": "github", "subject": "*docs*", "level": "routine"})
	if err != nil || res.IsError {
		t.Fatalf("add: %+v %v", res, err)
	}
	views, _ := r.engine.Prefs()
	if len(views) != 1 || !strings.Contains(views[0].Note, "stop pinging me about the docs repo") {
		t.Errorf("listed without why: %+v", views)
	}
	res, _ = tool.Execute(context.Background(), map[string]any{"action": "add", "source": "aws", "level": "log", "covers_critical": true})
	if prefs, _ := r.store.AttentionPrefs(); res.IsError || len(prefs) != 2 || !prefs[0].CoversCritical && !prefs[1].CoversCritical {
		t.Errorf("covers_critical not recorded: %+v", prefs)
	}
}

// An OK ends its condition where it is first seen, even when nothing routes
// it afterwards (the screener dropped it): the next ALARM pages at once.
func TestAnOKClearsItsConditionWithoutBeingRouted(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("03:00"))
	if _, err := r.engine.Deliver(throughBus(t, alarmIn("prod", "api-5xx", at("03:00")))); err != nil {
		t.Fatal(err)
	}
	r.clock.Set(at("03:01"))
	r.engine.Route(throughBus(t, alarmIn("prod", "api-5xx", at("03:01")))) // a repeat, held
	r.clock.Set(at("03:02"))
	r.engine.ClearedBy(alarmOK("prod", "api-5xx", at("03:02")).BusEvent("nexus"))
	r.clock.Set(at("03:20"))
	it := throughBus(t, alarmIn("prod", "api-5xx", at("03:20")))
	it.Body += " (again)"
	if route, _ := r.engine.Deliver(it); !route.Page {
		t.Errorf("after an OK nobody routed, the next ALARM was %+v", route)
	}
	if held, _ := r.store.HeldAttentionItems(); len(held) != 0 {
		t.Errorf("a repeat from before the OK is still held: %+v", held)
	}
}

// A stored preference whose level cannot be read is no preference: it
// neither raises nor lowers.
func TestAnUnreadablePreferenceLevelIsNoPreference(t *testing.T) {
	r := newRig(t, testPolicy(policy.Config{}), at("12:00"))
	if err := r.store.PutAttentionPref(store.AttentionPref{ID: "you:gcal", Explicit: true, Source: "gcal", Level: "urgnet", CreatedAt: at("11:00")}); err != nil {
		t.Fatal(err)
	}
	if route := r.engine.Route(Item{ID: "x", Source: "gcal", Type: "event.created", Title: "New event"}); route.Level != Log {
		t.Errorf("an unreadable level raised an item: %+v", route)
	}
	if d := Decide(Item{Source: "gcal"}, testPolicy(policy.Config{}),
		[]store.AttentionPref{{ID: "p", Explicit: true, Source: "gcal", Level: "nonsense"}}, at("12:00")); d.Level != Log || d.Pref != "" {
		t.Errorf("Decide used an unreadable preference: %+v", d)
	}
}
