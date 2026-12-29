package config

import (
	"strings"
	"testing"
	"time"
)

func TestTheClockOfRequestsStandsStillAtNight(t *testing.T) {
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	on := func(s string) time.Time {
		x, err := time.ParseInLocation("2006-01-02 15:04", s, kolkata)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	night := Requests{Zone: "Asia/Kolkata"}
	for _, c := range []struct {
		r      Requests
		from   string
		d      time.Duration
		urgent bool
		want   string
	}{
		{night, "2026-12-28 10:00", time.Hour, false, "2026-12-28 11:00"},
		{night, "2026-12-28 20:30", time.Hour, false, "2026-12-29 08:30"},
		{night, "2026-12-28 20:00", time.Hour, false, "2026-12-28 21:00"},
		{night, "2026-12-28 23:00", time.Hour, false, "2026-12-29 09:00"},
		{night, "2026-12-29 03:00", 4 * time.Hour, false, "2026-12-29 12:00"},
		{night, "2026-12-28 20:00", 14 * time.Hour, false, "2026-12-29 21:00"},
		{night, "2026-12-28 23:00", time.Hour, true, "2026-12-29 00:00"},
		{Requests{Zone: "Asia/Kolkata", QuietFrom: "01:00", QuietTo: "05:00"}, "2026-12-28 23:30", 2 * time.Hour, false, "2026-12-29 05:30"},
		{Requests{Zone: "Asia/Kolkata", QuietFrom: "08:00", QuietTo: "08:00"}, "2026-12-28 23:30", 2 * time.Hour, false, "2026-12-29 01:30"},
	} {
		if got := c.r.After(on(c.from), c.d, c.urgent); !got.Equal(on(c.want)) {
			t.Errorf("%s + %s (urgent %v): %s, want %s", c.from, c.d, c.urgent, got, c.want)
		}
	}
	for from, want := range map[string]string{"2026-12-28 08:59": "2026-12-28 09:00", "2026-12-28 09:00": "2026-12-29 09:00"} {
		if got := night.Digest(on(from)); !got.Equal(on(want)) {
			t.Errorf("digest after %s: %s", from, got)
		}
	}
}

func TestRequestsConfigIsChecked(t *testing.T) {
	for _, bad := range []string{"{quiet_from: 9pm}", "{zone: Nowhere/Land}", "{next_after: 5h}", "{expire: 900h}", "{chat: true}", "{chat_group: soon}", "{chat_to: ['']}"} {
		if _, err := Parse([]byte(awsBase + "requests: " + bad + "\n")); err == nil || !strings.Contains(err.Error(), "requests") {
			t.Errorf("%s: %v", bad, err)
		}
	}
	c, err := Parse([]byte(awsBase + "requests: {next_after: 30m, chat_to: [ada@example.com], chat_group: never}\nprojects: {require_contacts: true}\n"))
	if err != nil || c.Requests.NextAfter != 30*time.Minute || c.Requests.ChatGroup != ChatGroupNever || !c.Requests.InChat("Ada@example.com", "") || c.Requests.InChat("bob", "bob@example.org") || !c.Projects.RequireContacts {
		t.Errorf("%+v %v", c, err)
	}
}
