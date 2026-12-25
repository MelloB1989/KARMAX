package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// quietStore is a store as a live one may be after months: 145 approvals
// wait, the oldest from months ago, 9 of the last 7 days, 2 of the last two.
func quietStore(t *testing.T) (*chatOf, []string) {
	c := newChat(t) // on the hard floor: each is shown with its code
	var recent []string
	for i := range 145 {
		age := time.Duration(150-i) * 24 * time.Hour // months old
		switch {
		case i >= 143:
			age = time.Duration(145-i)*20*time.Hour + time.Hour // 21h and 1h: the last two days
			recent = append(recent, fmt.Sprintf("q%03d", i))
		case i >= 136:
			age = time.Duration(146-i) * 18 * time.Hour // 3 to 7 days
		}
		c.pending(fmt.Sprintf("q%03d", i), fmt.Sprintf("pay %d", i), age)
	}
	return c, recent
}

// restart is a new process over the same store: the codes given before die.
func (c *chatOf) restart() {
	approvalCodes.forget()
	m := newOperatorMirror(zap.NewNop(), c.m.send, nil, c.m.policy)
	m.db, m.post = c.db, c.m.post
	c.m = m
	c.sent = nil
	if c.m.showWaiting() {
		for range 3 {
			c.m.showNextWaiting()
		}
	}
}

// laterBy moves the store's clock: what was asked and what was claimed that
// much earlier.
func (c *chatOf) laterBy(d time.Duration) {
	c.Helper()
	if _, err := c.db.DB().Exec("UPDATE proposals SET created_at = datetime(created_at, ?)", fmt.Sprintf("-%d seconds", int(d.Seconds()))); err != nil {
		c.Fatal(err)
	}
	if _, err := c.db.DB().Exec("UPDATE kv_memory SET expires_at = datetime(expires_at, ?) WHERE expires_at IS NOT NULL", fmt.Sprintf("-%d seconds", int(d.Seconds()))); err != nil {
		c.Fatal(err)
	}
}

func TestARestartAsksOnlyWhatIsRecentAndNothingTwiceADay(t *testing.T) {
	c, recent := quietStore(t)
	c.restart()
	old := 0
	for _, m := range c.sent {
		if strings.Contains(m, "older questions are in the app") {
			old++
			if !strings.Contains(m, "143 older questions") || !strings.Contains(m, `"drop the old questions"`) {
				t.Errorf("the line on the old ones: %q", m)
			}
		}
		for i := range 143 {
			if strings.Contains(m, fmt.Sprintf("pay %d\n", i)) || strings.Contains(m, fmt.Sprintf("Delete q%03d", i)) {
				t.Errorf("an old one was asked: %q", m)
			}
		}
		if len(m) > 1200 {
			t.Errorf("a long message after a start: %d characters", len(m))
		}
	}
	if old != 1 || !strings.Contains(strings.Join(c.sent, "\n"), "Delete "+recent[0]) {
		t.Errorf("first start sent %q", c.sent)
	}
	// Two more starts within the day ask nothing.
	for range 2 {
		c.restart()
		if len(c.sent) != 0 {
			t.Errorf("a start within a day sent %q", c.sent)
		}
	}
	// A day on, the one still of the last two days is asked again with a new
	// code; the other is two days old and stays in the app; the old line is
	// never sent again.
	c.laterBy(25 * time.Hour)
	c.restart()
	all := strings.Join(c.sent, "\n")
	if strings.Contains(all, "older questions") || strings.Contains(all, "Delete "+recent[0]) || !strings.Contains(all, "Delete "+recent[1]) ||
		!strings.Contains(all, "yes "+answerCode(c.get(recent[1]))) {
		t.Errorf("a day later sent %q", c.sent)
	}
	for i := range 145 {
		if p := c.get(fmt.Sprintf("q%03d", i)); p.Status != "pending" {
			t.Errorf("%s is %s, untouched no more", p.ID, p.Status)
		}
	}
}

func TestNoRecentQuestionNoMessageButTheOneLine(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	c.restart()
	if len(c.sent) != 0 {
		t.Errorf("nothing waits, sent %q", c.sent)
	}
	c.pending("old", "pay 5", 30*24*time.Hour)
	c.restart()
	if len(c.sent) != 1 || !strings.HasPrefix(c.sent[0], "1 older question is in the app") {
		t.Errorf("sent %q", c.sent)
	}
	c.restart()
	if len(c.sent) != 0 {
		t.Errorf("the line again: %q", c.sent)
	}
}

// Old ones close only by the operator's own words, as expired, and they are
// told how many.
func TestTheOperatorDropsTheOldQuestions(t *testing.T) {
	c, recent := quietStore(t)
	c.m.dropOld(operatorAnswer{text: "drop old ones please"})
	if p := c.get("q000"); p.Status != "pending" {
		t.Fatalf("other words closed them: %s", p.Status)
	}
	c.sent = nil
	if n := c.m.dropOld(operatorAnswer{text: "Drop the old questions."}); n != 143 {
		t.Errorf("dropped %d", n)
	}
	if len(c.sent) != 1 || !strings.Contains(c.sent[0], "143") {
		t.Errorf("told %q", c.sent)
	}
	for i := range 143 {
		if p := c.get(fmt.Sprintf("q%03d", i)); p.Status != "expired" {
			t.Errorf("%s is %s", p.ID, p.Status)
		}
	}
	for _, id := range recent {
		if p := c.get(id); p.Status != "pending" {
			t.Errorf("a recent one is %s", p.Status)
		}
	}
}

// A plain yes counts only what was asked in the last two days, and an old one
// takes its own code.
func TestAnOldQuestionTakesItsCode(t *testing.T) {
	c := newChat(t)
	c.floor = store.FloorOff
	old := c.pending("old", "pay 5", 5*24*time.Hour)
	c.m.handle(shownEvent(old))
	if ok, told := c.says(old, "yes"); ok || !strings.Contains(told, "two days") {
		t.Errorf("a plain yes approved an old one: %s", told)
	}
	if ok, told := c.says(old, "yes "+answerCode(old)); !ok {
		t.Errorf("its code: %s", told)
	}
	c = newChat(t)
	c.floor = store.FloorOff
	stale := c.pending("stale", "pay 5", 5*24*time.Hour)
	c.m.handle(shownEvent(stale))
	c.ago(time.Hour)
	fresh := c.pending("fresh", "pay 6", time.Second)
	c.m.handle(shownEvent(fresh))
	c.ago(time.Minute)
	if ok, told := c.says(fresh, "yes"); !ok {
		t.Errorf("an old one shown too made a plain yes ask which: %s", told)
	}
}

// A raw chat id in a title is the person's name in the chat.
func TestTitlesNameThePersonNotTheID(t *testing.T) {
	c := newChat(t)
	if _, err := c.db.UpsertContacts([]store.Contact{{Phone: "15550100777", Name: "Ravi"}}); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"Reply to 15550100777@s.whatsapp.net - the meeting": "Reply to Ravi - the meeting",
		"Reply to (123456789012345@lid) - the rent":         "Reply to (someone) - the rent",
		"Post in 120363000000000000@g.us":                   "Post in a group",
	} {
		if got := c.m.named(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	p := c.pending("p", "pay 5", time.Hour)
	if _, err := c.db.DB().Exec("UPDATE proposals SET title = ? WHERE id = 'p'", "Reply to 15550100777@s.whatsapp.net about the long thing that goes on and on"); err != nil {
		t.Fatal(err)
	}
	c.m.handle(shownEvent(c.get(p.ID)))
	if all := strings.Join(c.sent, "\n"); strings.Contains(all, "@s.whatsapp.net") || !strings.Contains(all, "Ravi") {
		t.Errorf("sent %q", c.sent)
	}
}

func (c *chatOf) get(id string) store.StoredProposal {
	c.Helper()
	p, err := c.db.GetProposal(id)
	if err != nil || p == nil {
		c.Fatal(id, err)
	}
	return *p
}
