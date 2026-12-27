// Package notify tells people of the fleet things: each has an inbox, kept by fleetd, and devices that are pushed to
// through Expo's service. A push goes through others' servers, so it says no more than the configuration allows.
package notify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// What a push may carry.
const (
	ContentFull  = "full"
	ContentTitle = "title"
	ContentNone  = "none"
)

const (
	keepFor      = 30 * 24 * time.Hour
	unseenFor    = 60 * 24 * time.Hour
	mostDevices  = 10
	hourly       = 12 // pushes to a person in an hour; what comes on top is told in one when there is room again
	bundleFor    = 5 * time.Second
	retryAfter   = time.Minute
	giveUpAfter  = time.Hour
	receiptAfter = 15 * time.Minute
	page         = 100
	maxTitle     = 120
	maxBody      = 4000
	maxPushBody  = 500
)

// Service is fleetd's one sender.
type Service struct {
	DB *ledger.DB
	// Push sends to devices; nil keeps everything in the inboxes.
	Push *Expo
	// Content is what a push may carry, ContentTitle when it is not set.
	Content string
	// Clean takes the secrets out of a text.
	Clean func(string) string
	Log   func(format string, args ...any)
	// Name is a login's name, "" for none known.
	Name func(login string) string
	// Known says whether a login still has a right here: nothing is pushed to one who left. nil: all are.
	Known func(login string) (bool, error)
	Now   func() time.Time // a test's own

	mu   sync.Mutex
	busy map[string]*sync.Mutex // by login: one push to a person at a time
}

// Note is something to tell people.
type Note struct {
	Kind, Title, Body, Link string
	Sender                  string // the login of whoever sends a message
	Key                     string // the same key is told to a person once
}

// ErrBad is a note or a setting that is not right.
var ErrBad = errors.New("bad input")

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
	}
}

func (s *Service) clean(text string) string {
	if s.Clean != nil {
		text = s.Clean(text)
	}
	return text
}

// Check is what is wrong with a note.
func (n Note) Check() error {
	switch {
	case oneLine(n.Title) == "":
		return fmt.Errorf("%w: a notification needs a title", ErrBad)
	case utf8.RuneCountInString(n.Title) > maxTitle:
		return fmt.Errorf("%w: the title is longer than %d characters: put the rest in the body", ErrBad, maxTitle)
	case utf8.RuneCountInString(n.Body) > maxBody:
		return fmt.Errorf("%w: the body is longer than %d characters", ErrBad, maxBody)
	case !linkOK(n.Link):
		return fmt.Errorf("%w: link %q: want a path of the app (/intent/7) or an https address", ErrBad, clip(n.Link, 80))
	}
	return nil
}

func linkOK(link string) bool {
	if link == "" {
		return true
	}
	u, err := url.Parse(link)
	if err != nil || len(link) > 500 || strings.ContainsAny(link, "\\ ") || u.User != nil {
		return false
	}
	return u.Scheme == "https" && u.Host != "" || u.Scheme == "" && u.Host == "" && strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "//")
}

// Told is what became of a note for one login.
type Told struct {
	Devices int
	Why     string // why no device got it
}

// Notify files a note in each login's inbox; what may be pushed goes out soon after (Run).
func (s *Service) Notify(to []string, n Note) error {
	_, err := s.file(to, n, s.now().Add(bundleFor))
	return err
}

// Tell is Notify that pushes at once and says what became of it, by login.
func (s *Service) Tell(ctx context.Context, to []string, n Note) (map[string]Told, error) {
	now := s.now()
	ids, err := s.file(to, n, now)
	if err != nil {
		return nil, err
	}
	out := map[string]Told{}
	for login, f := range ids {
		if f.id == 0 {
			out[login] = Told{Why: "it was sent before"}
			continue
		}
		if f.why == "" {
			f.devices, f.why = s.flush(ctx, login, f.id)
		}
		out[login] = Told{Devices: f.devices, Why: f.why}
	}
	return out, nil
}

type filed struct {
	id      int64
	devices int
	why     string
}

func (s *Service) file(to []string, n Note, due time.Time) (map[string]filed, error) {
	n.Title, n.Body = oneLine(s.clean(n.Title)), strings.TrimSpace(s.clean(n.Body))
	if err := n.Check(); err != nil {
		return nil, err
	}
	now, out := s.now(), map[string]filed{}
	for _, login := range to {
		login = strings.ToLower(login)
		if _, ok := out[login]; ok || login == "" {
			continue
		}
		row := ledger.Notification{Login: login, Kind: n.Kind, Key: n.Key, Title: n.Title, Body: n.Body, Link: n.Link, Sender: n.Sender,
			At: now, Push: ledger.PushWaits, Due: due}
		set, err := s.Settings(login)
		if err != nil {
			return out, err
		}
		devices, err := s.DB.NotifyDevices(login)
		if err != nil {
			return out, err
		}
		why := ""
		switch until := set.quietUntil(due); {
		case s.Push == nil:
			why, row.Push = "this fleet pushes to no device", ledger.PushNone
		case len(devices) == 0:
			why, row.Push = "they have no device", ledger.PushNone
		case slices.Contains(set.Off, n.Kind):
			why, row.Push = "they switched pushes of this kind off", ledger.PushNone
		case !until.IsZero() && !(n.Kind == fleetapi.NotifyApproval && set.Approvals):
			why, row.Due = "it is their quiet time until "+until.Format("15:04 MST")+"; their devices are told then", until
		}
		id, err := s.DB.AddNotification(row)
		if err != nil {
			return out, err
		}
		out[login] = filed{id: id, why: why}
	}
	return out, nil
}

// Settle marks what was told under a key as read for all: it is over.
func (s *Service) Settle(key string) error { return s.DB.SettleNotifications(key, s.now()) }

// Run pushes what is due, asks for receipts and deletes what is old, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	var slow time.Time
	for {
		now := s.now()
		s.Step(ctx, now)
		if now.Sub(slow) >= time.Minute {
			slow = now
			s.receipts(ctx, now)
			if err := s.DB.TrimNotifications(now.Add(-keepFor), now.Add(-unseenFor), now); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Step pushes what is due now, to each person at most one push.
func (s *Service) Step(ctx context.Context, now time.Time) {
	due, err := s.DB.DueNotifications("", now)
	if err != nil {
		s.log("notifications: ledger: %v", err)
		return
	}
	seen := map[string]bool{}
	var wg sync.WaitGroup
	room := make(chan struct{}, 8)
	for _, n := range due {
		if seen[n.Login] {
			continue
		}
		seen[n.Login] = true
		wg.Add(1)
		room <- struct{}{}
		go func() {
			defer func() { <-room; wg.Done() }()
			s.flush(ctx, n.Login, 0)
		}()
	}
	wg.Wait()
}

func (s *Service) lock(login string) func() {
	s.mu.Lock()
	if s.busy == nil {
		s.busy = map[string]*sync.Mutex{}
	}
	m := s.busy[login]
	if m == nil {
		m = &sync.Mutex{}
		s.busy[login] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// flush pushes all that is due for a login in one push. For the notification id, when it was among them, it says how
// many devices were reached, or why none was.
func (s *Service) flush(ctx context.Context, login string, id int64) (int, string) {
	defer s.lock(login)()
	now := s.now()
	due, err := s.DB.DueNotifications(login, now)
	if err != nil {
		s.log("notifications: ledger: %v", err)
		return 0, "fleetd's ledger failed"
	}
	if len(due) == 0 {
		return 0, "it was pushed or read already"
	}
	mark := func(push string, at time.Time) {
		for _, n := range due {
			if err := s.DB.PushNotification(n.ID, push, at); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		}
	}
	if s.Known != nil {
		if ok, err := s.Known(login); err != nil {
			s.log("notifications: %v", err)
			mark(ledger.PushWaits, now.Add(retryAfter))
			return 0, "fleetd cannot say now who may be told; it is tried again"
		} else if !ok {
			mark(ledger.PushNone, now)
			return 0, "they have no right here any more"
		}
	}
	devices, err := s.DB.NotifyDevices(login)
	if err != nil || len(devices) == 0 || s.Push == nil {
		mark(ledger.PushNone, now)
		return 0, "they have no device"
	}
	past, err := s.DB.Pushes(login, now.Add(-time.Hour))
	if err != nil {
		s.log("notifications: ledger: %v", err)
		return 0, "fleetd's ledger failed"
	}
	if len(past) >= hourly {
		at := past[len(past)-hourly].Add(time.Hour + time.Second)
		mark(ledger.PushWaits, at)
		return 0, "they had many in the last hour; their devices are told at " + at.Format("15:04 MST")
	}
	msg := s.push(due)
	msgs := make([]Message, len(devices))
	for i, d := range devices {
		msgs[i] = msg
		msgs[i].To = d.Token
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tickets, err := s.Push.Send(sctx, msgs)
	reached := 0
	for i, t := range tickets {
		switch {
		case t.Gone:
			if err := s.DB.DropNotifyToken(devices[i].Token); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		case t.ID != "":
			reached++
			if err := s.DB.AddReceipt(t.ID, devices[i].Token, now); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		default:
			s.log("notifications: a push failed: %s", t.Why)
		}
	}
	if err != nil {
		s.log("notifications: %v", err) // no token is in it
	}
	var st Status
	refused := errors.As(err, &st) && st >= 400 && st < 500 && st != 429 // the same again would be refused again
	switch {
	case reached > 0:
		mark(ledger.PushSent, now)
		if err := s.DB.Pushed(login, now); err != nil {
			s.log("notifications: ledger: %v", err)
		}
		return reached, ""
	case err != nil && !refused && now.Sub(due[0].At) < giveUpAfter:
		mark(ledger.PushWaits, now.Add(retryAfter))
		return 0, "the push service does not answer; it is tried again"
	}
	mark(ledger.PushNone, now)
	return 0, "no device of theirs could be reached"
}

// push is what a phone shows for these: the one, or how many there are.
func (s *Service) push(due []ledger.Notification) Message {
	last := due[len(due)-1]
	m := Message{Sound: "default", Data: map[string]any{"id": last.ID, "kind": last.Kind}}
	one := func(n ledger.Notification) string {
		title := pushText(s.clean(n.Title), maxTitle)
		if n.Sender == "" {
			return title
		}
		from := n.Sender // who sent it is fleetd's to say, not the title's
		if s.Name != nil && s.Name(n.Sender) != "" {
			from = clip(oneLine(s.Name(n.Sender)), 40)
		}
		return from + ": " + title
	}
	same := !slices.ContainsFunc(due, func(n ledger.Notification) bool { return n.Kind != last.Kind })
	switch {
	case s.Content == ContentNone:
		m.Title = "There is news for you"
		m.Data = map[string]any{"id": last.ID}
	case len(due) == 1:
		m.Title = one(last)
		if s.Content == ContentFull {
			m.Body = pushText(s.clean(last.Body), maxPushBody)
			if last.Link != "" {
				m.Data["link"] = last.Link
			}
		}
	case same:
		m.Title = fmt.Sprintf(map[string]string{fleetapi.NotifyApproval: "%d approvals wait", fleetapi.NotifyQuestion: "%d questions wait for you",
			fleetapi.NotifyAnswer: "%d chats have answered", fleetapi.NotifyChange: "%d things of yours have changed"}[last.Kind], len(due))
		if last.Kind == fleetapi.NotifyMessage {
			m.Title = fmt.Sprintf("%d new messages", len(due))
		}
	default:
		m.Title = fmt.Sprintf("%d new notifications", len(due))
	}
	if len(due) > 1 {
		m.Data = map[string]any{"count": len(due)}
	}
	return m
}

func (s *Service) receipts(ctx context.Context, now time.Time) {
	if s.Push == nil {
		return
	}
	open, err := s.DB.Receipts(now.Add(-receiptAfter), 300)
	if err != nil || len(open) == 0 {
		return
	}
	ids := make([]string, 0, len(open))
	for id := range open {
		ids = append(ids, id)
	}
	rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	known, gone, why, err := s.Push.Receipts(rctx, ids)
	if err != nil {
		s.log("notifications: receipts: %v", err)
		return
	}
	for _, w := range why {
		s.log("notifications: a push did not arrive: %s", w)
	}
	for id := range known {
		if gone[id] {
			err = errors.Join(err, s.DB.DropNotifyToken(open[id]))
		}
		err = errors.Join(err, s.DB.DropReceipt(id))
	}
	if err != nil {
		s.log("notifications: ledger: %v", err)
	}
}

var tokenOK = regexp.MustCompile(`^Expo(nent)?PushToken\[[A-Za-z0-9_-]{8,200}\]$`)

// Register has a device get a login's notifications.
func (s *Service) Register(login string, in fleetapi.NotifyRegister) (fleetapi.NotifyDevice, error) {
	switch {
	case !tokenOK.MatchString(in.Token):
		return fleetapi.NotifyDevice{}, fmt.Errorf("%w: token: want an Expo push token", ErrBad)
	case in.Platform != "ios" && in.Platform != "android":
		return fleetapi.NotifyDevice{}, fmt.Errorf("%w: platform %q: want ios or android", ErrBad, clip(in.Platform, 20))
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id, err := s.DB.PutNotifyDevice(ledger.NotifyDevice{ID: hex.EncodeToString(b), Login: login, Token: in.Token, Platform: in.Platform,
		Version: clip(oneLine(in.Version), 40)}, mostDevices, s.now())
	if err != nil {
		return fleetapi.NotifyDevice{}, err
	}
	l, err := s.Devices(login)
	if err != nil {
		return fleetapi.NotifyDevice{}, err
	}
	i := slices.IndexFunc(l, func(d fleetapi.NotifyDevice) bool { return d.ID == id })
	if i < 0 {
		return fleetapi.NotifyDevice{}, errors.New("the device was registered for somebody else meanwhile")
	}
	return l[i], nil
}

// Devices are a login's.
func (s *Service) Devices(login string) ([]fleetapi.NotifyDevice, error) {
	l, err := s.DB.NotifyDevices(login)
	out := make([]fleetapi.NotifyDevice, len(l))
	for i, d := range l {
		out[i] = fleetapi.NotifyDevice{ID: d.ID, Platform: d.Platform, Version: d.Version, Added: d.Added, Seen: d.Seen}
	}
	return out, err
}

// Inbox is a login's, from before an id on (0: the start). name gives a sender's name.
func (s *Service) Inbox(login string, before int64, name func(login string) string) (fleetapi.Inbox, error) {
	out := fleetapi.Inbox{Items: []fleetapi.Notification{}}
	l, err := s.DB.Notifications(login, before, page+1)
	if err != nil {
		return out, err
	}
	if out.Unread, err = s.DB.UnreadNotifications(login); err != nil {
		return out, err
	}
	if out.More = len(l) > page; out.More {
		l = l[:page]
	}
	for _, n := range l {
		x := fleetapi.Notification{ID: n.ID, Kind: n.Kind, Title: n.Title, Body: n.Body, Link: n.Link, At: n.At, Read: n.Read}
		if n.Sender != "" {
			x.From = &fleetapi.Person{Login: n.Sender, Name: name(n.Sender)}
		}
		out.Items = append(out.Items, x)
	}
	return out, nil
}

// Settings are a login's.
type Settings struct{ fleetapi.NotifySettings }

// Settings are a login's own, or the defaults.
func (s *Service) Settings(login string) (Settings, error) {
	out := Settings{fleetapi.NotifySettings{Off: []string{}, Quiet: true, From: "22:00", To: "07:00"}}
	raw, err := s.DB.NotifySettings(login)
	if err != nil || raw == "" {
		return out, err
	}
	err = json.Unmarshal([]byte(raw), &out.NotifySettings)
	return out, err
}

// SetSettings keeps a login's settings.
func (s *Service) SetSettings(login string, in fleetapi.NotifySettings) (Settings, error) {
	if in.Off == nil {
		in.Off = []string{}
	}
	for _, k := range in.Off {
		if !slices.Contains(fleetapi.NotifyKinds, k) {
			return Settings{}, fmt.Errorf("%w: off: %q is no kind; there are %s", ErrBad, clip(k, 40), strings.Join(fleetapi.NotifyKinds, ", "))
		}
	}
	slices.Sort(in.Off)
	in.Off = slices.Compact(in.Off)
	for _, at := range []string{in.From, in.To} {
		if _, err := time.Parse("15:04", at); err != nil {
			return Settings{}, fmt.Errorf("%w: quiet hours %q: want e.g. 22:00", ErrBad, clip(at, 20))
		}
	}
	if _, err := zone(in.Zone); err != nil {
		return Settings{}, fmt.Errorf("%w: zone %q is no time zone; want e.g. Asia/Kolkata", ErrBad, clip(in.Zone, 40))
	}
	b, err := json.Marshal(in)
	if err != nil {
		return Settings{}, err
	}
	return Settings{in}, s.DB.SetNotifySettings(login, string(b))
}

func zone(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	return time.LoadLocation(name)
}

// quietUntil is when the quiet hours that t falls in end, zero when it falls in none.
func (s Settings) quietUntil(t time.Time) time.Time {
	from, err1 := time.Parse("15:04", s.From)
	to, err2 := time.Parse("15:04", s.To)
	loc, err3 := zone(s.Zone)
	if !s.Quiet || s.From == s.To || errors.Join(err1, err2, err3) != nil {
		return time.Time{}
	}
	t = t.In(loc)
	at := func(day int, c time.Time) time.Time {
		return time.Date(t.Year(), t.Month(), t.Day()+day, c.Hour(), c.Minute(), 0, 0, loc)
	}
	for day := -1; day <= 0; day++ { // the hours that began yesterday, or today
		end := at(day, to)
		if !to.After(from) {
			end = at(day+1, to)
		}
		if !t.Before(at(day, from)) && t.Before(end) {
			return end
		}
	}
	return time.Time{}
}

var (
	fenced = regexp.MustCompile("(?s)```.*?(```|$)")
	inline = regexp.MustCompile("`[^`\n]*`")
)

// pushText is a text as it may leave the machine: one line, without code.
func pushText(s string, most int) string {
	return clip(oneLine(inline.ReplaceAllString(fenced.ReplaceAllString(s, "…"), "…")), most)
}

// oneLine is s on one line, without what would hide or turn text round.
func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case r == '\u200d', !unicode.Is(unicode.C, r): // an emoji may be joined of several
			return r
		}
		return -1
	}, s)), " ")
}

func clip(s string, most int) string {
	if r := []rune(strings.TrimSpace(s)); len(r) > most {
		return string(r[:most-1]) + "…"
	}
	return strings.TrimSpace(s)
}
