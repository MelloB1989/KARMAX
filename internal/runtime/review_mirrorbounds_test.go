package runtime

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Review: the hour's messages are sent, then the clock is set back a little.
// They are still of this hour, so no more may go.
func TestReviewMirrorAClockSetBackKeepsTheHoursBound(t *testing.T) {
	for _, back := range []time.Duration{30 * time.Second, 5 * time.Minute} {
		t.Run(back.String(), func(t *testing.T) {
			c := newChat(t)
			for i := range mostAnHour {
				if _, ok := c.m.takeSlot(); !ok {
					t.Fatal("no slot", i)
				}
			}
			// The clock goes back: every end is that much further off.
			if _, err := c.db.DB().Exec("UPDATE kv_memory SET expires_at = datetime(expires_at, ?)", fmt.Sprintf("+%d seconds", int(back.Seconds()))); err != nil {
				t.Fatal(err)
			}
			more := 0
			for range mostAnHour {
				if _, ok := c.m.takeSlot(); ok {
					more++
				}
			}
			if more != 0 {
				t.Errorf("%d more messages in the same hour", more)
			}
		})
	}
}

// Review: one question left open for three days, with a look and a start at
// every hour, or looks alone: never twice within a day.
func TestReviewMirrorAnOpenQuestionComesOnceADay(t *testing.T) {
	for _, starts := range []bool{false, true} {
		t.Run(fmt.Sprint("starts ", starts), func(t *testing.T) {
			c := newChat(t)
			c.m.handle(shownEvent(c.pending("p", "pay 5", time.Minute)))
			var at []int
			if len(c.sent) == 1 {
				at = append(at, 0)
			}
			for h := 1; h <= 72; h++ {
				c.laterBy(time.Hour)
				c.sent = nil
				if starts {
					c.restart()
				}
				c.m.showWaiting()
				c.m.showWaiting()
				for _, text := range c.sent {
					if strings.Contains(text, "Delete p") {
						at = append(at, h)
					}
				}
			}
			t.Logf("shown at hours %v", at)
			for i := 1; i < len(at); i++ {
				if at[i]-at[i-1] < 24 {
					t.Errorf("shown at hours %v", at)
				}
			}
		})
	}
}

// Review: the first start on a database whose questions carry no marks yet.
func TestReviewMirrorAFirstStart(t *testing.T) {
	for _, n := range []int{1, 5, 40} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			c := newChat(t)
			for i := range n {
				c.pending(fmt.Sprintf("p%02d", i), fmt.Sprint("pay ", i), time.Hour)
			}
			c.restart()
			first := len(c.sent)
			c.restart()
			t.Logf("%d open: %d messages at the first start, %d at the next", n, first, len(c.sent))
			if first > 2 {
				t.Errorf("%d messages", first)
			}
		})
	}
}
