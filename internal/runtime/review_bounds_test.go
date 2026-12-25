package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
)

// clockBack sets the clock back by d: every end kept in the database is d
// further away than it was.
func (c *chatOf) clockBack(d time.Duration) {
	c.Helper()
	if _, err := c.db.DB().Exec("UPDATE kv_memory SET expires_at = datetime(expires_at, ?) WHERE expires_at IS NOT NULL", fmt.Sprintf("+%d seconds", int(d.Seconds()))); err != nil {
		c.Fatal(err)
	}
}

// fillHour uses up the hour's messages about approvals.
func fillHour(c *chatOf) {
	c.Helper()
	for i := range mostAnHour {
		if _, ok := c.m.takeSlot(); !ok {
			c.Fatal("no slot", i)
		}
	}
}

func shownIn(c *chatOf, id string) bool {
	return strings.Contains(strings.Join(c.sent, "\n"), "Delete "+id)
}

// The hour's bound holds over a start, and ends with the hour.
func TestReviewBoundsControlTheHourHoldsOverAStart(t *testing.T) {
	c := newChat(t)
	fillHour(c)
	c.pending("p", "pay 5", time.Minute)
	c.restart()
	if len(c.sent) != 0 {
		t.Fatalf("past the bound after a start: %q", c.sent)
	}
	c.laterBy(61 * time.Minute)
	c.m.showWaiting()
	if !shownIn(c, "p") {
		t.Errorf("the hour is over and it is not asked: %q", c.sent)
	}
}

// Asked as it was raised: starts within the day do not ask it again, and the
// first look of a start after the day does.
func TestReviewBoundsControlOnceADayOverStarts(t *testing.T) {
	c := newChat(t)
	c.m.handle(shownEvent(c.pending("p", "pay 5", time.Minute)))
	first := len(c.sent)
	for range 4 {
		c.restart()
		if shownIn(c, "p") && first != len(c.sent) {
			first = -1
		}
	}
	if first == -1 {
		t.Errorf("asked again within the day: %q", c.sent)
	}
	c.laterBy(25 * time.Hour)
	c.sent = nil
	c.restart()
	if !shownIn(c, "p") {
		t.Errorf("a day later a start does not ask it: %q", c.sent)
	}
}

// The clock was three days ahead while the hour's messages went, and is put
// right. The bound is for an hour: it must not hold for the three days, in
// which a question grows old without ever being asked.
func TestReviewBoundsTheClockSetBackDoesNotMuteTheChat(t *testing.T) {
	c := newChat(t)
	fillHour(c)
	c.clockBack(72 * time.Hour)
	c.pending("p", "pay 5", time.Minute)
	for range 47 {
		c.laterBy(time.Hour)
		c.m.showWaiting()
	}
	if !shownIn(c, "p") {
		t.Errorf("47 hours after the clock was set back it was never asked: %q", c.sent)
	}
}

// The send timed out and the message never went. It is not sent again within
// the day; after that the look has to ask, without waiting for a start.
func TestReviewBoundsAnUnknownSendIsAskedAgainAfterTheDay(t *testing.T) {
	c := newChat(t)
	post := c.m.post
	c.m.post = func(_, _ string) (string, error) { return "", comms.ErrUnknownOutcome }
	c.m.handle(shownEvent(c.pending("p", "pay 5", time.Minute)))
	c.m.post = post
	c.m.showWaiting()
	if len(c.sent) != 0 {
		t.Fatalf("sent again at once: %q", c.sent)
	}
	c.laterBy(25 * time.Hour)
	c.m.showWaiting()
	if !shownIn(c, "p") {
		t.Errorf("never asked, though a day has passed: %q", c.sent)
	}
}
