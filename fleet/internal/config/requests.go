package config

import (
	"cmp"
	"fmt"
	"time"
)

// Requests is the clock of what people are asked (POST /v1/requests).
type Requests struct {
	// NextAfter is how long a request waits before the next contact is asked too; default 1h.
	NextAfter time.Duration `yaml:"next_after"`
	// OperatorsAfter is how long it waits before every operator is; default 4h.
	OperatorsAfter time.Duration `yaml:"operators_after"`
	// The clock stands still from QuietFrom to QuietTo (default 21:00 and 08:00) but for what is urgent. The same time
	// twice is never.
	QuietFrom string `yaml:"quiet_from"`
	QuietTo   string `yaml:"quiet_to"`
	// Zone is the time zone of these hours, as in Asia/Kolkata; default fleetd's own.
	Zone string `yaml:"zone"`
	// DigestAt is when the updates of a day are told, all in one; default 09:00.
	DigestAt string `yaml:"digest_at"`
	// Expire ends a request that names no deadline; default 336h (14 days).
	Expire time.Duration `yaml:"expire"`
	// Chat sends requests to people's chats too, through KARMAX (karmax.asks); off unless set.
	Chat bool `yaml:"chat"`
}

// MostExpire is the longest deadline: the inbox keeps an item for 30 days.
const MostExpire = 29 * 24 * time.Hour

// Filled is r with its defaults.
func (r Requests) Filled() Requests {
	r.NextAfter, r.OperatorsAfter = cmp.Or(r.NextAfter, time.Hour), cmp.Or(r.OperatorsAfter, 4*time.Hour)
	r.QuietFrom, r.QuietTo = cmp.Or(r.QuietFrom, "21:00"), cmp.Or(r.QuietTo, "08:00")
	r.DigestAt, r.Expire = cmp.Or(r.DigestAt, "09:00"), cmp.Or(r.Expire, 14*24*time.Hour)
	return r
}

func (r Requests) check() error {
	r = r.Filled()
	for name, s := range map[string]string{"quiet_from": r.QuietFrom, "quiet_to": r.QuietTo, "digest_at": r.DigestAt} {
		if _, err := time.Parse("15:04", s); err != nil {
			return fmt.Errorf("requests.%s %q: want a time like 21:00", name, s)
		}
	}
	if _, err := r.location(); err != nil {
		return fmt.Errorf("requests.zone %q: %w", r.Zone, err)
	}
	if r.NextAfter < time.Minute || r.OperatorsAfter < r.NextAfter {
		return fmt.Errorf("requests: next_after %s and operators_after %s: want at least 1m, and the operators not before the next contact", r.NextAfter, r.OperatorsAfter)
	}
	if r.Expire < time.Hour || r.Expire > MostExpire {
		return fmt.Errorf("requests.expire %s: want 1h to %s", r.Expire, MostExpire)
	}
	return nil
}

func (r Requests) location() (*time.Location, error) {
	if r.Zone == "" {
		return time.Local, nil
	}
	return time.LoadLocation(r.Zone)
}

// at is a time of day on t's day, or as many days after it.
func at(t time.Time, day int, clock string) time.Time {
	c, _ := time.Parse("15:04", clock) // check has read it
	return time.Date(t.Year(), t.Month(), t.Day()+day, c.Hour(), c.Minute(), 0, 0, t.Location())
}

// After is when the clock has run for d since from. The quiet hours do not count, unless it is urgent.
func (r Requests) After(from time.Time, d time.Duration, urgent bool) time.Time {
	r = r.Filled()
	loc, err := r.location()
	if urgent || err != nil || r.QuietFrom == r.QuietTo {
		return from.Add(d)
	}
	t := from.In(loc)
	for {
		var quiet, open time.Time // the quiet hours that began yesterday, today or tomorrow
		for day := -1; ; day++ {
			if quiet = at(t, day, r.QuietFrom); r.QuietTo > r.QuietFrom {
				open = at(t, day, r.QuietTo)
			} else {
				open = at(t, day+1, r.QuietTo)
			}
			if open.After(t) {
				break
			}
		}
		if t.Before(quiet) {
			if left := quiet.Sub(t); d <= left {
				return t.Add(d)
			} else {
				d -= left
			}
		}
		t = open
	}
}

// Awake says that t is outside the quiet hours.
func (r Requests) Awake(t time.Time) bool { return r.After(t, 0, false).Equal(t) }

// Digest is when what is only told goes out next.
func (r Requests) Digest(now time.Time) time.Time {
	r = r.Filled()
	loc, err := r.location()
	if err != nil {
		return now
	}
	t := now.In(loc)
	if next := at(t, 0, r.DigestAt); next.After(t) {
		return next
	}
	return at(t, 1, r.DigestAt)
}
