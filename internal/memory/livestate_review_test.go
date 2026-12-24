package memory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// A review of KARMAX_MEMORY_LIVE. Each test states what should hold, so one
// that fails is a finding. All names, repositories and numbers are made up.

func addEvent(t *testing.T, m *Manager, item, id, what, how, audience string, at time.Time) {
	t.Helper()
	if err := m.db.WorkTx(func(tx *store.WorkTx) error {
		return tx.AddEvent(store.WorkEventRow{EventID: id, ItemID: item, Boundary: "acme", Audience: audience, At: at.Unix(), Placed: at.Unix(), What: what, Title: "label", How: how, Refs: refsJSON(work.RefPR, "acme/api#12")})
	}); err != nil {
		t.Fatal(err)
	}
}

func noteAt(id, text string, at time.Time) SearchResult {
	return SearchResult{Entry: MemoryEntry{ID: id, Content: text, CreatedAt: at, Source: Internal("test")}}
}

func TestReviewTwoTrackersWithOneKeyAreNotMixedUp(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefTask, "jira/OPS-44", work.Active, liveNoted.Add(-time.Hour), work.AudienceOperator, nil)
	putWork(t, m, "w2", work.RefTask, "linear/issue/OPS-44", work.Done, liveNoted.Add(24*time.Hour), work.AudienceOperator, nil)
	if got := readLive(m, TheOperator, nil, "OPS-44 in Jira is stuck on a review.")[0]; got != "OPS-44 in Jira is stuck on a review." {
		t.Fatalf("two trackers have the key, so nothing is said: %q", got)
	}
}

func TestReviewAPullRequestOnAnotherHostIsNotGitHubs(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(24*time.Hour), work.AudienceOperator, nil)
	if got := readLive(m, TheOperator, nil, "https://git.example.com/acme/api/issues/12 is still open.")[0]; strings.Contains(got, "is merged") {
		t.Fatalf("the state of GitHub's acme/api#12 is told of another host's: %q", got)
	}
}

// record is the real work engine on m's store, with its clock at now.
func record(m *Manager, now time.Time) *work.Engine {
	return work.New(m.db, work.Options{Mode: work.On, Now: func() time.Time { return now }})
}

func TestReviewFinishedWorkIsNotAFinishedPullRequest(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	e, ctx := record(m, liveNoted.Add(24*time.Hour)), context.Background()
	p, err := e.Create(ctx, work.Event{ID: "e1", At: liveNoted.Add(-time.Hour), Arrival: work.Arrival{Accounts: []string{work.AccountKey("github", "acme")}}, Refs: []work.Ref{work.PRRef("acme/api", 12)}, What: "github pull_request opened", Title: "Add the cache"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Finish(ctx, work.Finish{Item: p.Item.ID, By: work.Actor{Kind: work.Operator, Session: "s1"}, Outcome: "review comments sent"}); err != nil {
		t.Fatal(err)
	}
	got := readLive(m, TheOperator, nil, "acme/api#12 is open and waiting for Ravi.")[0]
	if strings.HasPrefix(got, "[Now") {
		t.Fatalf("KARMAX finished its own work on it; the pull request is still open: %q", got)
	}
}

// workroute's fromTracker sets no Outcome, so a closed ticket's item stays open.
func TestReviewAClosedTicketIsNotToldAsOpen(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	e, ctx := record(m, liveNoted.Add(24*time.Hour)), context.Background()
	ev := work.Event{ID: "e1", At: liveNoted.Add(-time.Hour), Arrival: work.Arrival{Accounts: []string{work.AccountKey("github", "acme")}}, Refs: []work.Ref{{Kind: work.RefTask, Key: "jira/OPS-44"}}, What: "jira issue created", Title: "Slow login", Said: &work.Said{Checked: true}}
	if _, err := e.Create(ctx, ev, nil); err != nil {
		t.Fatal(err)
	}
	ev.ID, ev.At, ev.What = "e2", liveNoted.Add(time.Hour), "jira issue closed"
	if _, err := e.Attach(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if got := readLive(m, TheOperator, nil, "OPS-44 is in progress.")[0]; !strings.Contains(got, "OPS-44 is closed since 1 Dec 2026 11:00") {
		t.Fatalf("the closing event is told as open: %q", got)
	}
}

func TestReviewACommentDoesNotRenewAnOldState(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Open, liveNoted.Add(-48*time.Hour), work.AudienceOperator, nil)
	addEvent(t, m, "w1", "ev-c", "github comment created", "fact", work.AudienceOperator, liveNoted.Add(time.Hour))
	got := readLive(m, TheOperator, nil, "acme/api#12 was merged by Asha.")[0]
	if strings.HasPrefix(got, "[Now") {
		t.Fatalf("open since 29 Nov, told as since the comment and as newer than the note: %q", got)
	}
}

// chatmemory/apply.go gives a note with a day the midnight of that day.
func TestReviewANoteOfADayIsNotOlderThanThatMorning(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Open, day.Add(9*time.Hour), work.AudienceOperator, nil)
	r := noteAt("n1", "acme/api#12 was merged.", day.Add(15*time.Hour))
	r.Entry.OccurredAt = day
	if got := m.withLive(context.Background(), TheOperator, []SearchResult{r})[0].Entry.Content; strings.HasPrefix(got, "[Now") {
		t.Fatalf("the note was written at 15:00, the record's event is of 09:00: %q", got)
	}
}

func TestReviewAnUnsureEventSaysNothing(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Active, liveNoted.Add(-48*time.Hour), work.AudienceOperator, nil)
	addEvent(t, m, "w1", "ev-u", "message", string(work.Unsure), "slack:acme/G1", liveNoted.Add(time.Hour))
	for name, who := range map[string]Asker{"group": {Boundary: "acme", Conversation: "slack:acme/G1"}, "operator": TheOperator} {
		if got := readLive(m, who, nil, "acme/api#12 is waiting for review.")[0]; strings.HasPrefix(got, "[Now") {
			t.Errorf("%s: told through an event nobody has settled; the record's View does not: %q", name, got)
		}
	}
}

func TestReviewNobodyKnownIsToldNoState(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	for _, who := range []Asker{{}, {Boundary: "acme"}, {Conversation: "slack:acme/G1"}} {
		if got := readLive(m, who, nil, "acme/api#12 is open.")[0]; got != "acme/api#12 is open." {
			t.Errorf("%+v is told %q", who, got)
		}
	}
}

func TestReviewWhatIsHiddenLooksLikeWhatIsUnknown(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/secret#3", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	got := readLive(m, Asker{Boundary: "acme", Conversation: "slack:acme/G1"}, nil, "acme/secret#3 is open.", "acme/other#4 is open.")
	if strings.Contains(got[0], "[") != strings.Contains(got[1], "[") {
		t.Fatalf("a missing line tells the chat that the record knows the item: %q, %q", got[0], got[1])
	}
}

func TestReviewLoadSaysTheStateToo(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, time.Now().Add(time.Hour), work.AudienceOperator, nil)
	if err := m.Write(fact("api", "acme/api#12 is waiting for review.")); err != nil {
		t.Fatal(err)
	}
	got, err := m.As(TheOperator).Recent(context.Background(), 1)
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	e, err := m.As(TheOperator).Load(context.Background(), got[0].ID)
	if err != nil || e == nil {
		t.Skip("the local store has no Load: ", err)
	}
	if !strings.Contains(e.Content, "[Now") {
		t.Fatalf("the full note says nothing of the newer state: %q", e.Content)
	}
}

func TestReviewTheStoreKeepsTheNoteAsWritten(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, time.Now().Add(time.Hour), work.AudienceOperator, nil)
	const text = "acme/api#12 is waiting for review."
	if err := m.Write(fact("api", text)); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := m.As(TheOperator).Search(context.Background(), Query{Text: "acme/api#12 review", TopK: 3}); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("KARMAX_MEMORY_LIVE", "")
	got, err := m.As(TheOperator).Recent(context.Background(), 5)
	if err != nil || len(got) != 1 || got[0].Content != text {
		t.Fatalf("read with the switch off again: %+v %v", got, err)
	}
}

// Six old values come first; the one note with a wrong state is seventh.
func TestReviewANewerStateIsNotPushedOutByAsOfLines(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	var texts []string
	for i := range 6 {
		texts = append(texts, fmt.Sprintf("The disk on pc%d is at %d%%.", i, 70+i))
	}
	got := readLive(m, TheOperator, nil, append(texts, "acme/api#12 is waiting for review.")...)
	if last := got[len(got)-1]; !strings.HasPrefix(last, "[Now") {
		t.Fatalf("as-of lines used the limit, and the outdated note stands unmarked: %q", last)
	}
}

func TestReviewTwoValuesThatAreAlikeAreTwoThings(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	got := readLive(m, TheOperator, nil, "The disk on pc2 is at 91%.", "The battery of pc3 was at 91%.")
	if !strings.Contains(got[1], "[That was so") {
		t.Fatalf("another machine's 91%% gets no line: %q", got[1])
	}
}

func TestReviewAFailingStoreStillAnswers(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	const text = "acme/api#12 is waiting for review."
	m.db.Close()
	if got := readLive(m, TheOperator, nil, text)[0]; got != text {
		t.Fatalf("a record that cannot be read adds nothing: %q", got)
	}
}

func TestReviewASlowRecordDoesNotHoldTheRead(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	in, out, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		_ = m.db.WorkTx(func(*store.WorkTx) error { close(in); <-out; return nil })
	}()
	<-in
	time.AfterFunc(2*time.Second, func() { close(out) })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	began := time.Now()
	m.withLive(ctx, TheOperator, []SearchResult{note("acme/api#12 is waiting for review.")})
	took := time.Since(began)
	<-done
	if took > time.Second {
		t.Fatalf("the caller had 200 ms, the lines took %v: the read's context is not heeded", took)
	}
}

func TestReviewWhatAReadCosts(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	const n = 20000
	if err := m.db.WorkTx(func(tx *store.WorkTx) error {
		for i := range n {
			id := fmt.Sprintf("w%d", i)
			kind, ref := work.RefPR, fmt.Sprintf("acme/r%d#%d", i%50, i)
			if i%2 == 1 {
				kind, ref = work.RefTask, fmt.Sprintf("tracker/OPS-%d", i)
			}
			if err := tx.PutRef(store.WorkRefRow{Boundary: "acme", Kind: kind, Hash: "h" + id, Ref: ref, ItemID: id, How: "fact", Rev: 1}, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cost := func(what string, most time.Duration, texts ...string) {
		best := time.Hour
		for range 3 {
			began := time.Now()
			readLive(m, TheOperator, nil, texts...)
			best = min(best, time.Since(began))
		}
		t.Logf("%s: %v", what, best)
		if best > most {
			t.Errorf("%s: %v, want at most %v", what, best, most)
		}
	}
	liveTime = 50 * time.Millisecond
	cost("one note, one PR", 50*time.Millisecond, "acme/none#1 is open.")
	var many []string
	for i := range 80 {
		many = append(many, fmt.Sprintf("acme/x%d#1 is open, acme/y%d#2 is open and OPS-9%05d is blocked.", i, i, i))
	}
	cost("80 notes of 3 things (a voice brief)", 100*time.Millisecond, many...)
	cost("a 230 KB note with nothing in it", 100*time.Millisecond, strings.Repeat("Asha and Ravi spoke about the garden and the weather. ", 230*1024/54))
	cost("a 230 KB note on one line", 100*time.Millisecond, strings.Repeat("garden and weather, ", 230*1024/20))
}

func TestReviewARenamedRepositoryIsNotToldByItsOldName(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/old-api#12", work.Open, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	const text = "acme/old-api#12 is blocked."
	if got := readLive(m, TheOperator, nil, text)[0]; !strings.Contains(got, "acme/old-api#12 is open since") {
		t.Fatalf("before the rename: %q", got)
	}
	if err := m.db.WorkTx(func(tx *store.WorkTx) error {
		return tx.AddEvent(store.WorkEventRow{EventID: "e-new", ItemID: "w1", Boundary: "acme", Audience: work.AudienceOperator, At: liveNoted.Add(2 * time.Hour).Unix(),
			What: "github pull_request closed", Title: "label", How: "fact", Refs: refsJSON(work.RefPR, "acme/new-api#12")})
	}); err != nil {
		t.Fatal(err)
	}
	if got := readLive(m, TheOperator, nil, text)[0]; got != text+"\n[That was so as of 1 Dec 2026 10:00; it may have changed.]" {
		t.Fatalf("the item goes on under a new name, so the old name's state is not current: %q", got)
	}
}

func TestReviewAnOldStateToldOnPurposeGetsNoLine(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	for _, text := range []string{"acme/api#12 was open when Ravi left the team.", "acme/api#12 had been blocked until Asha helped."} {
		if got := readLive(m, TheOperator, nil, text)[0]; got != text {
			t.Errorf("history, not a state now: %q", got)
		}
	}
	if got := readLive(m, TheOperator, nil, "acme/api#12 was open when Ravi left. acme/api#12 is waiting for review.")[0]; !strings.HasPrefix(got, "[Now") {
		t.Errorf("the second sentence is about now: %q", got)
	}
}

func TestReviewWhatEachTrackerEventSays(t *testing.T) {
	type ev struct{ what, outcome string }
	for _, c := range []struct {
		name  string
		evs   []ev
		state string
		at    int64 // which event set it, from 1
	}{
		{"opened", []ev{{"github issue opened", ""}, {"github issue labeled", ""}}, "open", 1},
		{"closed issue", []ev{{"github issue opened", ""}, {"github issue closed", ""}}, "closed", 2},
		{"reopened", []ev{{"github issue closed", ""}, {"github issue reopened", ""}}, "open", 2},
		{"closed pull request", []ev{{"github pull_request closed", ""}}, "closed (merged or not, the event does not say)", 1},
		{"told closed, then found merged", []ev{{"github pull_request closed", ""}, {"github author.PullRequest", "merged"}}, "merged", 2},
		{"found merged twice", []ev{{"github author.PullRequest", "merged"}, {"github comment.PullRequest", "merged"}}, "merged", 1},
		{"found closed, then not", []ev{{"github author.PullRequest", "closed"}, {"github mention.PullRequest", ""}}, "", 0},
		{"a notification alone", []ev{{"github mention.PullRequest", ""}}, "", 0},
		{"moved away", []ev{{"github issue opened", ""}, {"github issue transferred", ""}}, "", 0},
		{"jira", []ev{{"jira issue opened", ""}, {"jira issue updated → In Progress", ""}, {"jira issue updated → In Progress", ""}}, "In Progress", 2},
		{"jira without a status", []ev{{"jira issue opened", ""}, {"jira issue updated →", ""}}, "open", 1},
		{"youtrack", []ev{{"youtrack issue created", ""}, {"youtrack issue resolved", ""}}, "resolved", 2},
		{"another webhook", []ev{{"pull request merged", ""}}, "", 0},
	} {
		var s stateNow
		for i, e := range c.evs {
			s = trackerState(s, store.WorkStateRow{EventID: "e", What: e.what, Outcome: e.outcome, At: int64(i + 1)})
		}
		if s.state != c.state || c.at != 0 && s.since.Unix() != c.at {
			t.Errorf("%s: %q since %d, want %q since %d", c.name, s.state, s.since.Unix(), c.state, c.at)
		}
	}
}

func TestReviewAStateOfTheNotesDayIsShownWithItsTime(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	loc := OperatorLocation()
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	for i, c := range []struct {
		at   time.Time
		mark string
	}{{day.Add(-time.Second), "acme"}, {day.Add(23 * time.Hour), liveDayMark}, {day.AddDate(0, 0, 1), liveNowMark}} {
		ref := fmt.Sprintf("acme/api#%d", 20+i)
		putWork(t, m, fmt.Sprintf("w%d", i), work.RefPR, ref, work.Done, c.at, work.AudienceOperator, nil)
		r := noteAt("n1", ref+" is open.", day.Add(15*time.Hour))
		r.Entry.OccurredAt = day
		if got := m.withLive(context.Background(), TheOperator, []SearchResult{r})[0].Entry.Content; !strings.HasPrefix(got, c.mark) {
			t.Errorf("event at %v: want %q first, got %q", c.at, c.mark, got)
		}
	}
}

func TestReviewACutTakesNothingForTheLine(t *testing.T) {
	liveOn(t)
	cut := func(s string) string { return s[:min(len(s), 10)] }
	text := liveNowMark + " a is b.]\n0123456789abc\n" + liveAsOfMark + " 1 Dec.]"
	if got, want := CutBesideLive(text, cut), liveNowMark+" a is b.] 0123456789 "+liveAsOfMark+" 1 Dec.]"; got != want {
		t.Errorf("got %q", got)
	}
	e := note("The disk on pc2 is at 91%.").Entry
	if got := WithAsOf(e, 60); got != e.Content+" (as of 1 Dec 2026)" {
		t.Errorf("%q", got)
	}
	if got := WithAsOf(e, 30); got != e.Content {
		t.Errorf("it does not fit: %q", got)
	}
	t.Setenv("KARMAX_MEMORY_LIVE", "")
	if CutBesideLive(text, cut) != cut(text) || WithAsOf(e, 60) != e.Content {
		t.Error("switched off, both are the plain cut and text")
	}
}

func TestReviewAReaderOfTheTextAsWrittenGetsNoLines(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	const text = "The disk on pc2 is at 91%."
	if got := m.withLive(AsWritten(context.Background()), TheOperator, []SearchResult{note(text)})[0].Entry.Content; got != text {
		t.Fatalf("%q", got)
	}
}
