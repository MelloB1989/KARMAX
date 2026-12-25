package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Raised while running and shown: no look of the same day sends anything about
// them, not the question, and not a list either; nor does a start repeat one.
func TestReviewLastShownOnceIsQuietForTheDay(t *testing.T) {
	for _, n := range []int{1, 2, 5} {
		c := newChat(t)
		c.m.showWaiting() // the look of a start with nothing waiting
		for i := range n {
			c.m.handle(shownEvent(c.pending(fmt.Sprint("p", i), fmt.Sprint("pay ", i), time.Minute)))
			c.m.showWaiting()
		}
		for range 23 {
			c.laterBy(time.Hour)
			c.m.showWaiting()
		}
		if len(c.sent) != n {
			t.Errorf("%d raised, %d messages in a day: %q", n, len(c.sent), c.sent)
		}
		asked := map[string]int{}
		c.restart()
		for range 5 {
			c.m.showWaiting()
		}
		for _, m := range c.sent {
			for i := range n {
				if strings.Contains(m, fmt.Sprintf("Approval needed: Delete p%d\n", i)) {
					asked[fmt.Sprint(i)]++
				}
			}
		}
		for id, times := range asked {
			if times > 1 {
				t.Errorf("%d raised: p%s asked %d times within the day: %q", n, id, times, c.sent)
			}
		}
	}
}

// Slots kept as usual are not taken for ones of a clock ahead: the eleventh
// message of an hour does not go, however often it is tried.
func TestReviewLastTenAnHour(t *testing.T) {
	c := newChat(t)
	fillHour(c)
	for range 20 {
		if _, ok := c.m.takeSlot(); ok {
			t.Fatal("an eleventh message in the hour")
		}
		if c.m.roomFor(1) {
			t.Fatal("room for an eleventh")
		}
	}
}
