// Package notify tells people of the fleet things: each has an inbox, kept by fleetd, and devices that are pushed to
// through Expo's service. A push goes through others' servers, so it says no more than the configuration allows.
package notify

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	hourly       = 12 // pushes of a class to a person in an hour; what comes on top is told in one when there is room again
	bundleFor    = 5 * time.Second
	retryAfter   = time.Minute
	giveUpAfter  = time.Hour
	receiptAfter = 15 * time.Minute
	// goneFor is how long a device must be without a right before its token is forgotten: a customize.yaml that is
	// being saved can be empty for a moment.
	goneFor     = time.Minute
	page        = 100
	maxTitle    = 120
	maxBody     = 4000
	maxPushBody = 500
)

// Assistant is who sent a message that no person sent.
const Assistant = "The fleet's assistant"

// The classes of pushes, each with an hour of its own: messages cannot use up that of what waits for a person.
const (
	classWaits = "waits"
	classOther = "other"
)

func classOf(kind string) string {
	switch kind {
	case fleetapi.NotifyApproval, fleetapi.NotifyQuestion, fleetapi.RequestUAT, fleetapi.RequestReview, fleetapi.RequestBlocked:
		return classWaits
	}
	return classOther
}

// Device is a login's device on the tailnet, by its StableID. A right belongs to it, not to the login.
type Device struct {
	Login, ID string
	Shared    bool // it is of another tailnet
}

// Shows gives those of a login's notifications that one may read now, as they may read them. The ones of which that
// cannot be said now are unsure.
type Shows func([]ledger.Notification) (may, unsure []ledger.Notification, err error)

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
	// Known says whether a device still has a right here; the token of one that has none for goneFor is forgotten. nil: all have.
	Known func(Device) (bool, error)
	// Shows is Shows for a device, asked as a push goes out. nil: it may read all.
	Shows func(context.Context, Device, []ledger.Notification) (may, unsure []ledger.Notification, err error)
	// Requests fills in what an inbox's items are as requests.
	Requests func(login string, items []fleetapi.Notification, of []ledger.Notification) error
	Now      func() time.Time // a test's own

	mu   sync.Mutex
	busy map[string]*sync.Mutex // by login: one push to a person at a time
	gone map[string]time.Time   // by a device's id: since when it was seen without a right
}

// Note is something to tell people.
type Note struct {
	Kind, Title, Body, Link string
	Sender                  string // the login of whoever sends a message
	Key                     string // the same key is told to a person once
	Quiet                   bool   // the inbox alone has it: no push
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
		s.Log("%s", tokenIn.ReplaceAllString(fmt.Sprintf(format, args...), "[push token]")) // Expo's words may name one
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
	ids, err := s.file(to, n, s.now())
	if err != nil {
		return nil, err
	}
	out := map[string]Told{}
	for login, id := range ids {
		if id == 0 {
			out[login] = Told{Why: "it was sent before"}
			continue
		}
		devices, why := s.flush(ctx, login, id)
		out[login] = Told{Devices: devices, Why: why}
	}
	return out, nil
}

// Ready is a note as an inbox takes it: without secrets, and checked.
func (s *Service) Ready(n Note) (Note, error) {
	n.Title, n.Body = oneLine(s.clean(n.Title)), strings.TrimSpace(s.clean(n.Body))
	return n, n.Check()
}

// file puts a note into each login's inbox and says its id there, 0 when its key was told before.
func (s *Service) file(to []string, n Note, due time.Time) (map[string]int64, error) {
	n, err := s.Ready(n)
	if err != nil {
		return nil, err
	}
	push := ledger.PushWaits
	if n.Quiet {
		push = ledger.PushNone
	}
	out := map[string]int64{}
	for _, login := range to {
		login = strings.ToLower(login)
		if _, ok := out[login]; ok || login == "" {
			continue
		}
		id, err := s.DB.AddNotification(ledger.Notification{Login: login, Kind: n.Kind, Key: n.Key, Title: n.Title, Body: n.Body, Link: n.Link, Sender: n.Sender,
			At: s.now(), Push: push, Due: due})
		if err != nil {
			return out, err
		}
		out[login] = id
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

// isGone files whether a device has a right now, and says whether it had none for goneFor.
func (s *Service) isGone(id string, known bool, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if known {
		delete(s.gone, id)
		return false
	}
	if s.gone == nil {
		s.gone = map[string]time.Time{}
	}
	since, ok := s.gone[id]
	if !ok || now.Sub(since) >= giveUpAfter { // that long ago is another time: nobody looked in between
		s.gone[id] = now
		return false
	}
	if now.Sub(since) < goneFor {
		return false
	}
	delete(s.gone, id)
	return true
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

// flush pushes all that is due for a login, one push to each device with what that device may read. Whether something
// may go out is asked here and not when it is filed: rights and settings change while it waits. For the notification id
// it says how many devices were reached, or why none was.
func (s *Service) flush(ctx context.Context, login string, id int64) (reached int, why string) {
	defer s.lock(login)()
	now := s.now()
	const failed = "fleetd's ledger failed"
	due, err := s.DB.DueNotifications(login, now)
	if err != nil {
		s.log("notifications: ledger: %v", err)
		return 0, failed
	}
	why = "it was pushed or read already"
	mark := func(l []ledger.Notification, push string, at time.Time, because string) {
		for _, n := range l {
			if n.ID == id {
				why = because
			}
			if err := s.DB.PushNotification(n.ID, push, at); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		}
	}
	if len(due) == 0 {
		return 0, why
	}
	set, err := s.Settings(login)
	if err != nil {
		s.log("notifications: settings: %v", err)
		mark(due, ledger.PushWaits, now.Add(retryAfter), failed)
		return 0, failed
	}
	devices, err := s.DB.NotifyDevices(login)
	if err != nil {
		s.log("notifications: ledger: %v", err)
		mark(due, ledger.PushWaits, now.Add(retryAfter), failed)
		return 0, failed
	}
	switch {
	case s.Push == nil:
		mark(due, ledger.PushNone, now, "this fleet pushes to no device")
		return 0, why
	case len(devices) == 0:
		mark(due, ledger.PushNone, now, "they have no device")
		return 0, why
	}

	var ids []int64
	for _, n := range due {
		if r := ledger.RequestOf(n.Key); r != 0 {
			ids = append(ids, r)
		}
	}
	requests, err := s.DB.RequestsByID(ids)
	if err != nil {
		s.log("notifications: ledger: %v", err)
		mark(due, ledger.PushWaits, now.Add(retryAfter), failed)
		return 0, failed
	}
	loud := map[int64]bool{} // no quiet hours hold it back
	for i, n := range due {
		loud[n.ID] = ledger.IsLoudReminder(n.Key)
		if r, ok := requests[ledger.RequestOf(n.Key)]; ok {
			due[i].Kind, loud[n.ID] = r.Kind, r.Urgent
		}
	}
	quiet, full := set.quietUntil(now), map[string]time.Time{}
	for _, class := range []string{classWaits, classOther} {
		past, err := s.DB.Pushes(login, class, now.Add(-time.Hour))
		if err != nil {
			s.log("notifications: ledger: %v", err)
			mark(due, ledger.PushWaits, now.Add(retryAfter), failed)
			return 0, failed
		}
		if len(past) >= hourly {
			full[class] = past[len(past)-hourly].Add(time.Hour + time.Second)
		}
	}
	var out []ledger.Notification
	for _, n := range due {
		one := []ledger.Notification{n}
		at, many := full[classOf(n.Kind)]
		switch {
		case slices.Contains(set.Off, n.Kind):
			mark(one, ledger.PushNone, now, "they switched pushes of this kind off")
		case !quiet.IsZero() && !loud[n.ID] && !(n.Kind == fleetapi.NotifyApproval && set.Approvals):
			mark(one, ledger.PushWaits, quiet, "it is their quiet time until "+quiet.Format("15:04 MST")+"; their devices are told then")
		case many:
			mark(one, ledger.PushWaits, at, "they had many in the last hour; their devices are told at "+at.Format("15:04 MST"))
		default:
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return 0, why
	}

	var to []string // the tokens, and what each device may read
	var devs []Device
	var reads [][]ledger.Notification
	left, held, unsure := true, false, map[int64]bool{}
	for _, d := range devices {
		dev := Device{Login: login, ID: d.StableID, Shared: d.Shared}
		if s.Known != nil {
			ok, err := s.Known(dev)
			if err != nil {
				s.log("notifications: %v", err)
				mark(out, ledger.PushWaits, now.Add(retryAfter), "fleetd cannot say now who may be told; it is tried again")
				return 0, why
			}
			gone := s.isGone(d.ID, ok, now)
			if gone {
				if _, err := s.DB.DropNotifyDevice(login, d.ID); err != nil {
					s.log("notifications: ledger: %v", err)
				}
			}
			if !ok {
				held = held || !gone
				continue
			}
		}
		left = false
		may := out
		if s.Shows != nil {
			var not []ledger.Notification
			may, not, err = s.Shows(ctx, dev, out)
			for _, n := range not {
				unsure[n.ID] = true
			}
			if err != nil {
				s.log("notifications: %v", err)
				mark(out, ledger.PushWaits, now.Add(retryAfter), "fleetd cannot say now who may be told; it is tried again")
				return 0, why
			}
		}
		to, devs, reads = append(to, d.Token), append(devs, dev), append(reads, may)
	}
	const noRight = "their devices have no right here now; it is tried again"
	switch {
	case left && held:
		mark(out, ledger.PushWaits, now.Add(retryAfter), noRight)
		return 0, why
	case left:
		mark(out, ledger.PushNone, now, "they have no right here any more")
		return 0, why
	}
	var msgs []Message
	var of []Device            // by message
	var shown []map[int64]bool // by message
	for i, may := range reads {
		may = slices.DeleteFunc(slices.Clone(may), func(n ledger.Notification) bool { return unsure[n.ID] })
		if len(may) == 0 {
			continue
		}
		m, ids := s.push(may), map[int64]bool{}
		m.To = to[i]
		for _, n := range may {
			ids[n.ID] = true
		}
		msgs, of, shown = append(msgs, m), append(of, devs[i]), append(shown, ids)
	}
	seen := func(n ledger.Notification) bool {
		return slices.ContainsFunc(shown, func(ids map[int64]bool) bool { return ids[n.ID] })
	}
	var sends []ledger.Notification
	for _, n := range out {
		switch {
		case unsure[n.ID]:
			mark([]ledger.Notification{n}, ledger.PushWaits, now.Add(retryAfter), "fleetd cannot say now who may read it; it is tried again")
		case seen(n):
			sends = append(sends, n)
		default:
			if held {
				mark([]ledger.Notification{n}, ledger.PushWaits, now.Add(retryAfter), noRight)
				continue
			}
			mark([]ledger.Notification{n}, ledger.PushNone, now, "none of their devices may read it")
		}
	}
	if len(sends) == 0 {
		return 0, why
	}

	// Asking took its time, and meanwhile a phone may have gone to somebody else.
	if devices, err = s.DB.NotifyDevices(login); err != nil {
		s.log("notifications: ledger: %v", err)
		mark(sends, ledger.PushWaits, now.Add(retryAfter), failed)
		return 0, failed
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		j := slices.IndexFunc(devices, func(d ledger.NotifyDevice) bool {
			return d.Token == msgs[i].To && d.StableID == of[i].ID && d.Shared == of[i].Shared
		})
		if j < 0 {
			msgs, shown, of = slices.Delete(msgs, i, i+1), slices.Delete(shown, i, i+1), slices.Delete(of, i, i+1)
			continue
		}
		// The device's mark as it is now, after push() made the data: each message goes to the one token alone.
		if dm := devices[j].Mark; dm != "" {
			msgs[i].Data = maps.Clone(msgs[i].Data) // its own: no other message may carry this device's mark
			msgs[i].Data["mark"] = dm
		}
	}
	sends = slices.DeleteFunc(sends, func(n ledger.Notification) bool {
		if seen(n) {
			return false
		}
		mark([]ledger.Notification{n}, ledger.PushWaits, now.Add(retryAfter), "their device changed just now; it is tried again")
		return true
	})
	if len(sends) == 0 {
		return 0, why
	}

	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tickets, err := s.Push.Send(sctx, msgs)
	got, again := map[int64]bool{}, map[int64]bool{} // the notifications that a device took, or may take later
	for i, t := range tickets {
		switch {
		case t.Gone:
			if err := s.DB.DropNotifyToken(msgs[i].To); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		case t.ID != "":
			maps.Copy(got, shown[i])
			if shown[i][id] {
				reached++
			}
			if err := s.DB.AddReceipt(t.ID, msgs[i].To, now); err != nil {
				s.log("notifications: ledger: %v", err)
			}
		default:
			if t.Again {
				maps.Copy(again, shown[i])
			}
			s.log("notifications: a push failed: %s", t.Why)
		}
	}
	if err != nil {
		s.log("notifications: %v", err)
	}
	var st Status
	refused := errors.As(err, &st) && st >= 400 && st < 500 && st != 429 // the same again would be refused again
	classes := map[string]bool{}
	for _, n := range sends {
		one := []ledger.Notification{n}
		switch {
		case got[n.ID]:
			mark(one, ledger.PushSent, now, "no device of theirs could be reached")
			classes[classOf(n.Kind)] = true
		case (again[n.ID] || err != nil && !refused) && now.Sub(n.At) < giveUpAfter:
			mark(one, ledger.PushWaits, now.Add(retryAfter), "the push service does not take it now; it is tried again")
		default:
			mark(one, ledger.PushNone, now, "no device of theirs could be reached")
		}
	}
	for class := range classes {
		if err := s.DB.Pushed(login, class, now); err != nil {
			s.log("notifications: ledger: %v", err)
		}
	}
	if reached > 0 {
		why = ""
	}
	return reached, why
}

// push is what a phone shows for these: the one, or how many there are.
func (s *Service) push(due []ledger.Notification) Message {
	last := due[len(due)-1]
	m := Message{Sound: "default", Data: map[string]any{"id": last.ID, "kind": last.Kind}}
	one := func(n ledger.Notification) string {
		title := pushText(s.clean(n.Title), maxTitle)
		if n.Kind != fleetapi.NotifyMessage {
			return title
		}
		from := cmp.Or(n.Sender, Assistant) // who sent it is fleetd's to say, not the title's
		if n.Sender != "" && s.Name != nil && s.Name(n.Sender) != "" {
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
			if last.Kind != fleetapi.NotifyApproval { // its body names the call
				m.Body = pushText(s.clean(last.Body), maxPushBody)
			}
			if last.Link != "" {
				m.Data["link"] = last.Link
			}
		}
	case same:
		m.Title = fmt.Sprintf(cmp.Or(map[string]string{fleetapi.NotifyApproval: "%d approvals wait", fleetapi.NotifyQuestion: "%d questions wait for you",
			fleetapi.NotifyAnswer: "%d chats have answered", fleetapi.NotifyChange: "%d things of yours have changed"}[last.Kind], "%d new notifications"), len(due))
		if last.Kind == fleetapi.NotifyMessage {
			m.Title = fmt.Sprintf("%d new messages", len(due))
		}
	default:
		m.Title = fmt.Sprintf("%d new notifications", len(due))
	}
	if i := slices.IndexFunc(due, func(n ledger.Notification) bool { return n.Kind == fleetapi.RequestBlocked }); i >= 0 && len(due) > 1 && s.Content != ContentNone {
		m.Title = fmt.Sprintf("%s, and %d more", one(due[i]), len(due)-1) // who is blocked comes first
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

var tokenIn = regexp.MustCompile(`Expo(nent)?PushToken[^\s"',]*`)

var tokenOK = regexp.MustCompile(`^Expo(nent)?PushToken\[[A-Za-z0-9_-]{8,200}\]$`)

// markOK is a phone's mark for this fleetd: it is put into pushes as it is, so it is letters and digits alone.
var markOK = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)

// Register has a device get its login's notifications.
func (s *Service) Register(of Device, in fleetapi.NotifyRegister) (fleetapi.NotifyDevice, error) {
	switch {
	case !tokenOK.MatchString(in.Token):
		return fleetapi.NotifyDevice{}, fmt.Errorf("%w: token: want an Expo push token", ErrBad)
	case in.Platform != "ios" && in.Platform != "android":
		return fleetapi.NotifyDevice{}, fmt.Errorf("%w: platform %q: want ios or android", ErrBad, clip(in.Platform, 20))
	case in.Mark != "" && !markOK.MatchString(in.Mark): // not said back: it is the phone's
		return fleetapi.NotifyDevice{}, fmt.Errorf("%w: mark: want 1 to 64 letters or digits", ErrBad)
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id, err := s.DB.PutNotifyDevice(ledger.NotifyDevice{ID: hex.EncodeToString(b), Login: of.Login, StableID: of.ID, Shared: of.Shared, Token: in.Token, Platform: in.Platform,
		Version: clip(oneLine(in.Version), 40), Mark: in.Mark}, mostDevices, s.now())
	if err != nil {
		return fleetapi.NotifyDevice{}, err
	}
	l, err := s.Devices(of.Login)
	if err != nil {
		return fleetapi.NotifyDevice{}, err
	}
	i := slices.IndexFunc(l, func(d fleetapi.NotifyDevice) bool { return d.ID == id })
	if i < 0 {
		return fleetapi.NotifyDevice{}, errors.New("the device was registered for somebody else meanwhile")
	}
	l[i].Mark = in.Mark // the app knows from it that this fleetd puts it in pushes; the list of devices never has it
	return l[i], nil
}

// Forget ends the registration of a push token, whoever's it is: only the phone that has the token knows it, and it may
// have been registered by another login or tailnet device before. Whether there was one is not said.
func (s *Service) Forget(token string) error {
	if !tokenOK.MatchString(token) {
		return fmt.Errorf("%w: token: want an Expo push token", ErrBad)
	}
	return s.DB.DropNotifyToken(token)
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

// Inbox is a login's as shows shows it, from before an id on (0: the start). name gives a sender's name.
func (s *Service) Inbox(login string, before int64, name func(login string) string, shows Shows) (fleetapi.Inbox, error) {
	out := fleetapi.Inbox{Items: []fleetapi.Notification{}}
	unread, err := s.DB.UnreadNotifications(login)
	if err == nil {
		unread, _, err = shows(unread)
	}
	if err != nil {
		return out, err
	}
	out.Unread = len(unread)
	var l []ledger.Notification
	for len(l) <= page { // until the page is full of what may be read
		more, err := s.DB.Notifications(login, before, page+1)
		if err != nil {
			return out, err
		}
		may, _, err := shows(more)
		if err != nil {
			return out, err
		}
		l = append(l, may...)
		if len(more) <= page {
			break
		}
		before = more[len(more)-1].ID
	}
	if out.More = len(l) > page; out.More {
		l = l[:page]
	}
	for _, n := range l {
		x := fleetapi.Notification{ID: n.ID, Kind: n.Kind, Title: n.Title, Body: n.Body, Link: n.Link, At: n.At, Read: n.Read}
		switch {
		case n.Sender != "":
			x.From = &fleetapi.Person{Login: n.Sender, Name: name(n.Sender)}
		case n.Kind == fleetapi.NotifyMessage:
			x.From = &fleetapi.Person{Name: Assistant}
		}
		out.Items = append(out.Items, x)
	}
	if s.Requests != nil {
		err = s.Requests(login, out.Items, l)
	}
	return out, err
}

// Read marks these of a login's as read, or all up to upto, as far as shows shows them: what a device may not read
// stays unread for the one that may.
func (s *Service) Read(login string, ids []int64, upto int64, shows Shows) error {
	l, err := s.DB.UnreadNotifications(login)
	if err != nil {
		return err
	}
	l = slices.DeleteFunc(l, func(n ledger.Notification) bool {
		if len(ids) > 0 {
			return !slices.Contains(ids, n.ID)
		}
		return n.ID > upto
	})
	if l, _, err = shows(l); err != nil {
		return err
	}
	ids = nil
	for _, n := range l {
		ids = append(ids, n.ID)
	}
	return s.DB.ReadNotifications(login, ids, s.now())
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
// Line is s as one line, without what is not seen: control characters, and those that turn its direction.
func Line(s string) string { return oneLine(s) }

// Text is Line of each line of s.
func Text(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(s)
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\u200d' || !unicode.Is(unicode.C, r) {
			return r
		}
		return -1
	}, s))
}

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
