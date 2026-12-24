package memory

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// A second review of KARMAX_MEMORY_LIVE. Each test states what should hold, so
// one that fails is a finding. All names and numbers are made up.

// told06 puts events about one ref in the record, an hour apart from the
// note's time on, and returns what a note about it is shown as.
func told06(t *testing.T, kind, ref, text string, what ...string) string {
	t.Helper()
	m := localManager(t)
	putWorkIn(t, m, "acme", "w1", kind, ref, work.Active, liveNoted.Add(-time.Hour), work.AudienceOperator, nil)
	if err := m.db.WorkTx(func(tx *store.WorkTx) error {
		for i, w := range what {
			at := liveNoted.Add(time.Duration(i+1) * time.Hour).Unix()
			if err := tx.AddEvent(store.WorkEventRow{EventID: "e" + string(rune('1'+i)), ItemID: "w1", Boundary: "acme",
				Audience: work.AudienceOperator, At: at, Placed: at, What: w, Title: "x", How: "fact", Refs: refsJSON(kind, ref)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return readLive(m, TheOperator, nil, text)[0]
}

// A tracker's event has the time it came in (workroute/facts.go), so one
// delivered late or again sorts last. A thing is opened only once.
func TestReview06ALateOpenedDoesNotReopen(t *testing.T) {
	liveOn(t)
	for _, c := range []struct{ kind, ref, closed, opened string }{
		{work.RefPR, "acme/api#12", "github pull_request closed", "github pull_request opened"},
		{work.RefTask, "jira/OPS-44", "jira issue updated → Done", "jira issue opened"},
	} {
		key := c.ref[strings.Index(c.ref, "/")*map[bool]int{true: 1}[c.kind == work.RefTask]:]
		got := told06(t, c.kind, c.ref, strings.TrimPrefix(key, "/")+" is waiting for review.", c.closed, c.opened)
		if strings.Contains(got, "is open since") {
			t.Errorf("closed, then its 'opened' came late: %q", got)
		}
	}
}

// store/work_refs_named.go leaves out every event with " comment " in it.
func TestReview06AStatusNamedForACommentIsAState(t *testing.T) {
	liveOn(t)
	got := told06(t, work.RefTask, "jira/OPS-44", "OPS-44 is stuck.",
		"jira issue updated → In Progress", "jira issue updated → Awaiting comment from customer")
	if strings.Contains(got, "is In Progress since") {
		t.Errorf("an older status is told as the one now: %q", got)
	}
}

// YouTrack's events carry an action and no state: what follows "resolved" may
// have reopened it.
func TestReview06AResolvedYouTrackIssueThatWentOn(t *testing.T) {
	liveOn(t)
	got := told06(t, work.RefTask, "youtrack/OPS-44", "OPS-44 is stuck.",
		"youtrack issue created", "youtrack issue resolved", "youtrack issue updated")
	if strings.Contains(got, "is resolved since") {
		t.Errorf("an update after 'resolved' leaves the state in doubt: %q", got)
	}
}

func TestReview06APullRequestReopenedAndTwoCompanies(t *testing.T) {
	liveOn(t)
	got := told06(t, work.RefPR, "acme/api#12", "acme/api#12 is closed.", "github pull_request closed", "github pull_request reopened")
	if !strings.Contains(got, "acme/api#12 is open since") {
		t.Errorf("reopened: %q", got)
	}
	got = told06(t, work.RefPR, "acme/api#12", "other/api#12 is open.", "github pull_request closed")
	if strings.HasPrefix(got, "[Now") {
		t.Errorf("another repository's #12: %q", got)
	}
	m := localManager(t)
	putWorkIn(t, m, "acme", "w1", work.RefTask, "jira/OPS-44", work.Active, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	putWorkIn(t, m, "globex", "w2", work.RefTask, "jira/OPS-44", work.Done, liveNoted.Add(2*time.Hour), work.AudienceOperator, nil)
	const text = "OPS-44 is stuck."
	for name, who := range map[string]Asker{"operator": TheOperator, "one company's chat": {Boundary: "acme", Conversation: "slack:acme/G1"}} {
		if got := readLive(m, who, nil, text)[0]; got != text {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Switched off: the same texts, even ones that look like the added lines, and
// no query, which a store whose record table is gone would show by an error.
func TestReview06OffChangesNothing(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_LIVE", "")
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	texts := []string{"acme/api#12 is open.", "Disk is at 91% now.", liveNowMark + " x]\nacme/api#12 is open.", "a\n" + liveAsOfMark + " x]"}
	if got := readLive(m, TheOperator, []string{"github.get"}, texts...); !reflect.DeepEqual(got, texts) {
		t.Errorf("%q", got)
	}
	for _, s := range texts {
		if got := CutBesideLive(s, strings.ToUpper); got != strings.ToUpper(s) {
			t.Errorf("cut: %q", got)
		}
		if got := WithAsOf(note(s).Entry, 500); got != s {
			t.Errorf("short list: %q", got)
		}
	}
	if m.liveRead(WithLiveRead(context.Background()), TheOperator) != nil {
		t.Error("a read is set up")
	}
	if n := testing.AllocsPerRun(100, func() { m.withLive(context.Background(), TheOperator, nil) }); n > 2 {
		t.Errorf("%v allocations", n)
	}
}
