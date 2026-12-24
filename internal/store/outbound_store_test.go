package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Rows are kept to the second. A send in the very second it is asked from
// counts, wherever in that second the question's time falls, and what is older
// takes no room in the answer.
func TestListOutboundSinceTakesInTheSecondItIsAskedFrom(t *testing.T) {
	s := newTestStore(t)
	base := time.Date(2026, 3, 4, 10, 20, 5, 0, time.UTC)
	put := func(id, direction string, at time.Time) {
		t.Helper()
		if err := s.SaveChannelMessage(StoredChannelMessage{ID: id, ChannelID: "c", ChannelType: "wa", Direction: direction, Content: id}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.exec(`UPDATE channel_messages SET created_at = ? WHERE id = ?`, at.UTC().Format("2006-01-02 15:04:05"), id); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		put(fmt.Sprintf("before-%d", i), "outbound", base.Add(-time.Second))
	}
	put("same", "outbound", base)
	put("theirs", "inbound", base)
	put("next", "outbound", base.Add(time.Second))
	put("later", "outbound", base.Add(time.Minute))
	east := time.FixedZone("east", 5*3600+1800)
	for _, c := range []struct {
		since time.Time
		limit int
		want  string
	}{
		{base, 0, "same next later"},
		{base.Add(700 * time.Millisecond), 0, "same next later"},
		{base.In(east), 0, "same next later"},
		{base, 2, "same next"},
		{base.Add(time.Second), 0, "next later"},
		{base.Add(2 * time.Second), 0, "later"},
		{base.Add(time.Hour), 0, ""},
	} {
		rows, err := s.ListOutboundSince(c.since, c.limit)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.ID)
		}
		if g := strings.Join(got, " "); g != c.want {
			t.Errorf("since %v, at most %d: got %q, want %q", c.since, c.limit, g, c.want)
		}
	}
}
