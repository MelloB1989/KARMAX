package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// A second review of KARMAX_MEMORY_LIVE. Each test states what should hold, so
// one that fails is a finding. All names and numbers are made up.

var day06 = regexp.MustCompile(`\d+ \w+ \d{4} \d\d:\d\d`)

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

// said06 is one event: what it is, when it came and what its tracker said, in
// hours after the note.
type said06 struct {
	what     string
	came, at int // at 0: the tracker gave no time
	state    string
	forged   bool
	old      bool // kept before trackers' words were
}

func toldOf06(t *testing.T, kind, ref, text string, evs ...said06) string {
	t.Helper()
	m := localManager(t)
	putWorkIn(t, m, "acme", "w1", "thread", "x", work.Active, liveNoted.Add(-time.Hour), work.AudienceOperator, nil)
	if err := m.db.WorkTx(func(tx *store.WorkTx) error {
		if err := tx.PutRef(store.WorkRefRow{Boundary: "acme", Kind: kind, Hash: "h", Ref: ref, ItemID: "w1", How: "fact", Rev: 1}, 0); err != nil {
			return err
		}
		for i, e := range evs {
			r := work.SaidRef{Ref: work.Ref{Kind: kind, Key: ref}, Said: &work.Said{State: e.state, Checked: !e.forged}}
			if e.at != 0 {
				r.Said.At = liveNoted.Add(time.Duration(e.at) * time.Hour).Unix()
			}
			if e.old {
				r.Said = nil
			}
			refs, _ := json.Marshal([]work.SaidRef{r})
			at := liveNoted.Add(time.Duration(e.came) * time.Hour).Unix()
			if err := tx.AddEvent(store.WorkEventRow{EventID: fmt.Sprint("e", i), ItemID: "w1", Boundary: "acme", Audience: work.AudienceOperator,
				At: at, Placed: at, What: e.what, Title: "x", How: "fact", Refs: string(refs)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return readLive(m, TheOperator, nil, text)[0]
}

func TestReview06TheTrackersOwnTimeDecides(t *testing.T) {
	liveOn(t)
	const pr, ticket, asOf = "acme/api#12 is stuck.", "OPS-44 is stuck.", "[That was so as of"
	const opened, closed, reopened = "github pull_request opened", "github pull_request closed", "github pull_request reopened"
	for name, c := range map[string]struct {
		ref, want string
		evs       []said06
	}{
		"closed came after the reopening":    {"", "is open since 1 Dec 2026 12:00", []said06{{what: reopened, came: 3, at: 2}, {what: closed, came: 4, at: 1}}},
		"a reopening from before a close":    {"", "is closed (merged or not, the event does not say) since 1 Dec 2026 13:00", []said06{{what: closed, came: 4, at: 3}, {what: reopened, came: 5, at: 2}}},
		"all at one time":                    {"", "is closed", []said06{{what: closed, came: 1, at: 1}, {what: opened, came: 2, at: 1}}},
		"all at one time, with a reopened":   {"", "is open since", []said06{{what: reopened, came: 1, at: 1}, {what: closed, came: 1, at: 1}, {what: opened, came: 2, at: 1}}},
		"no times":                           {"", "is closed", []said06{{what: closed, came: 1}, {what: opened, came: 2}}},
		"no times, reopened":                 {"", "is open since 1 Dec 2026 12:00", []said06{{what: closed, came: 1}, {what: reopened, came: 2}, {what: opened, came: 3}}},
		"a clock years ahead":                {"", "is open since 1 Dec 2026 12:00", []said06{{what: closed, came: 1, at: 99999}, {what: reopened, came: 2}}},
		"a status from before the last":      {"jira/OPS-44", "is Done since 1 Dec 2026 13:00", []said06{{what: "jira issue updated → Done", came: 3, at: 3}, {what: "jira issue updated → In Progress", came: 4, at: 1}}},
		"youtrack, another state":            {"youtrack/OPS-44", "is Reopened since 1 Dec 2026 12:00", []said06{{what: "youtrack issue resolved", came: 1}, {what: "youtrack issue updated", came: 2, state: "Reopened"}}},
		"youtrack, no state":                 {"youtrack/OPS-44", "was resolved (as of 1 Dec 2026 11:00)", []said06{{what: "youtrack issue resolved", came: 1}, {what: "youtrack issue updated", came: 2}}},
		"youtrack, an older update":          {"youtrack/OPS-44", "is resolved since", []said06{{what: "youtrack issue resolved", came: 2, at: 2}, {what: "youtrack issue updated", came: 3, at: 1}}},
		"forged":                             {"", "", []said06{{what: closed, came: 1, forged: true}}},
		"a forged ticket":                    {"jira/OPS-44", "", []said06{{what: "jira issue updated → Done", came: 1, forged: true}}},
		"forged after a proved one":          {"", "is open since 1 Dec 2026 11:00", []said06{{what: opened, came: 1}, {what: closed, came: 2, forged: true}}},
		"kept while off, after a proved one": {"", "was open (as of 1 Dec 2026 11:00)", []said06{{what: opened, came: 1}, {what: closed, came: 2, old: true}}},
		"kept while off, then a proved one":  {"", "is closed (merged or not, the event does not say) since 1 Dec 2026 13:00", []said06{{what: opened, came: 1}, {what: closed, came: 2, old: true}, {what: closed, came: 3}}},
		"proved again as it was":             {"", "is open since", []said06{{what: opened, came: 1}, {what: closed, came: 2, old: true}, {what: reopened, came: 3}}},
		"kept while off, the same state":     {"", "is closed (merged or not, the event does not say) since 1 Dec 2026 11:00", []said06{{what: closed, came: 1}, {what: closed, came: 2, old: true}}},
		"kept while off, a label":            {"", "is open since 1 Dec 2026 11:00", []said06{{what: opened, came: 1}, {what: "github pull_request labeled", came: 2, old: true}}},
		"kept while off, from before":        {"", "is closed (merged or not, the event does not say) since 1 Dec 2026 13:00", []said06{{what: opened, came: 1, old: true}, {what: closed, came: 3}}},
		"an outsider's, then a proved one":   {"", "is open since", []said06{{what: closed, came: 1}, {what: closed, came: 2, forged: true}, {what: reopened, came: 3}}},
		"nobody knows if it was proved":      {"", asOf, []said06{{what: closed, came: 1, old: true}}},
	} {
		kind, ref, text := work.RefPR, "acme/api#12", pr
		if c.ref != "" {
			kind, ref, text = work.RefTask, c.ref, ticket
		}
		// The table's days are in UTC, the lines in the operator's own zone.
		want := day06.ReplaceAllStringFunc(c.want, func(d string) string {
			at, err := time.Parse("2 Jan 2006 15:04", d)
			if err != nil {
				t.Fatal(err)
			}
			return at.In(OperatorLocation()).Format("2 Jan 2006 15:04")
		})
		got := toldOf06(t, kind, ref, text, c.evs...)
		if want == "" && got != text || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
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
