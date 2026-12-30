package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Requests is the clock of what people are asked (POST /v1/requests).
type Requests struct {
	// NextAfter is how long a request waits before the next contact is asked too; default 1h.
	NextAfter time.Duration `yaml:"next_after"`
	// OperatorsAfter is how long it waits before every operator is; default 4h.
	OperatorsAfter time.Duration `yaml:"operators_after"`
	// Remind is how long after the last word everybody asked is asked again, when a request holds work and nobody more
	// can be asked; default 3h, only outside the quiet hours.
	Remind time.Duration `yaml:"remind"`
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
	// ChatTo are the logins (or emails) of the only people whose chats get requests; empty is everybody.
	ChatTo []string `yaml:"chat_to"`
	// ChatGroup is when what is asked of all operators comes to their chats: later (default), when it is urgent or
	// nobody answered for next_after, and then to one after the other; never; or now, to all at once.
	ChatGroup string `yaml:"chat_group"`
	// Operators are the logins (or emails) of the admins who are asked, told and reminded of what goes to the operators,
	// and who may answer it; empty is every admin.
	Operators []string `yaml:"operators"`
}

// Values of Requests.ChatGroup.
const (
	ChatGroupLater = "later"
	ChatGroupNever = "never"
	ChatGroupNow   = "now"
)

// InChat says requests may go to a person's chat.
func (r Requests) InChat(login, email string) bool {
	return len(r.ChatTo) == 0 || slices.ContainsFunc(r.ChatTo, func(s string) bool {
		s = strings.TrimSpace(s)
		return strings.EqualFold(s, login) || strings.EqualFold(s, email)
	})
}

// Names says an admin is one of the operators that requests go to.
func (r Requests) Names(login, email string) bool {
	return len(r.Operators) == 0 || slices.ContainsFunc(r.Operators, func(s string) bool {
		s = strings.TrimSpace(s)
		return strings.EqualFold(s, login) || strings.EqualFold(s, email)
	})
}

// NoAdmins are those of Operators who are no admin, given the logins of all admins: they are not asked. It is an error
// when that is all of them, for then nobody is.
func (r Requests) NoAdmins(admins []string) (out []string, err error) {
	for _, s := range r.Operators {
		if s = strings.TrimSpace(s); !slices.ContainsFunc(admins, func(a string) bool { return strings.EqualFold(a, s) }) {
			out = append(out, s)
		}
	}
	if len(out) > 0 && len(out) == len(r.Operators) {
		return out, fmt.Errorf("requests.operators: none of %s is an admin of this fleet: what goes to the operators is refused, and nobody can answer what they were asked", strings.Join(out, ", "))
	}
	return out, nil
}

// MostExpire is the longest deadline: the inbox keeps an item for 30 days.
const MostExpire = 29 * 24 * time.Hour

// Filled is r with its defaults.
func (r Requests) Filled() Requests {
	r.NextAfter, r.OperatorsAfter = cmp.Or(r.NextAfter, time.Hour), cmp.Or(r.OperatorsAfter, 4*time.Hour)
	r.Remind = cmp.Or(r.Remind, 3*time.Hour)
	r.QuietFrom, r.QuietTo = cmp.Or(r.QuietFrom, "21:00"), cmp.Or(r.QuietTo, "08:00")
	r.DigestAt, r.Expire = cmp.Or(r.DigestAt, "09:00"), cmp.Or(r.Expire, 14*24*time.Hour)
	r.ChatGroup = cmp.Or(r.ChatGroup, ChatGroupLater)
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
	if r.Remind < time.Hour || r.Remind > 7*24*time.Hour {
		return fmt.Errorf("requests.remind %s: want 1h to 168h", r.Remind)
	}
	if !slices.Contains([]string{ChatGroupLater, ChatGroupNever, ChatGroupNow}, r.ChatGroup) {
		return fmt.Errorf("requests.chat_group %q: want later, never or now", r.ChatGroup)
	}
	if slices.ContainsFunc(r.ChatTo, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		return fmt.Errorf("requests.chat_to: an entry is empty: want logins") // an empty name would leave everybody out
	}
	if slices.ContainsFunc(r.Operators, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		return fmt.Errorf("requests.operators: an entry is empty: want logins")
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

// Local is t in the zone of these hours.
func (r Requests) Local(t time.Time) time.Time {
	loc, err := r.location()
	if err != nil {
		return t
	}
	return t.In(loc)
}

// Morning is when the next quiet hours after t end; without any, when the updates of a day are told.
func (r Requests) Morning(t time.Time) time.Time {
	r, t = r.Filled(), r.Local(t)
	clock := r.QuietTo
	if r.QuietFrom == r.QuietTo {
		clock = r.DigestAt
	}
	if next := at(t, 0, clock); next.After(t) {
		return next
	}
	return at(t, 1, clock)
}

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
