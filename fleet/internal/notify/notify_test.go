package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	ada = "ada@example.com"
	bob = "bob@example.org"
)

func token(name string) string { return "ExponentPushToken[" + name + "-12345678]" }

// fakeExpo is Expo's push service, on this machine.
type fakeExpo struct {
	sync.Mutex
	*httptest.Server
	got      []Message
	batches  []int
	auth     string
	status   int               // not 0: the answer of /send
	gone     map[string]bool   // tokens that a ticket says are gone
	errs     map[string]string // a ticket's other error, by token
	receipts map[string]string
	tickets  int
}

func newExpo(t *testing.T) *fakeExpo {
	x := &fakeExpo{gone: map[string]bool{}, receipts: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		x.Lock()
		defer x.Unlock()
		x.auth = r.Header.Get("Authorization")
		if x.status != 0 {
			w.WriteHeader(x.status)
			return
		}
		var in []Message
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		x.batches = append(x.batches, len(in))
		x.got = append(x.got, in...)
		out := []map[string]any{}
		for _, m := range in {
			if x.gone[m.To] {
				out = append(out, map[string]any{"status": "error", "message": "not registered", "details": map[string]string{"error": "DeviceNotRegistered"}})
				continue
			}
			if e := x.errs[m.To]; e != "" {
				out = append(out, map[string]any{"status": "error", "message": "x", "details": map[string]string{"error": e}})
				continue
			}
			x.tickets++
			out = append(out, map[string]any{"status": "ok", "id": fmt.Sprintf("ticket-%d", x.tickets)})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	})
	mux.HandleFunc("POST /getReceipts", func(w http.ResponseWriter, r *http.Request) {
		x.Lock()
		defer x.Unlock()
		var in struct{ IDs []string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		out := map[string]any{}
		for _, id := range in.IDs {
			switch e, ok := x.receipts[id]; {
			case ok && e == "":
				out[id] = map[string]any{"status": "ok"}
			case ok:
				out[id] = map[string]any{"status": "error", "message": "x", "details": map[string]string{"error": e}}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	})
	x.Server = httptest.NewServer(mux)
	t.Cleanup(x.Close)
	return x
}

func (x *fakeExpo) take() []Message {
	x.Lock()
	defer x.Unlock()
	out := x.got
	x.got = nil
	return out
}

type rig struct {
	*Service
	t   *testing.T
	x   *fakeExpo
	now time.Time
}

// newRig is a sender at noon, with one iPhone each for Ada and Bob.
func newRig(t *testing.T) *rig {
	db, err := ledger.Open(filepath.Join(t.TempDir(), "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	x := newExpo(t)
	r := &rig{t: t, x: x, now: time.Date(2030, 1, 2, 12, 0, 0, 0, time.UTC)}
	r.Service = &Service{DB: db, Push: &Expo{URL: x.URL, Token: "fake-access"}, Now: func() time.Time { return r.now }, Log: t.Logf,
		Clean: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[secret]") }}
	for _, login := range []string{ada, bob} {
		if err := db.SawPerson(ledger.NotifyPerson{Login: login}, r.now); err != nil {
			t.Fatal(err)
		}
		r.settings(login, func(s *fleetapi.NotifySettings) { s.Zone = "UTC" })
		r.device(login, strings.Split(login, "@")[0])
	}
	return r
}

func (r *rig) device(login, name string) {
	r.t.Helper()
	if _, err := r.Register(Device{Login: login}, fleetapi.NotifyRegister{Token: token(name), Platform: "ios", Version: "1.0"}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) settings(login string, set func(*fleetapi.NotifySettings)) {
	r.t.Helper()
	s, err := r.Settings(login)
	if err != nil {
		r.t.Fatal(err)
	}
	set(&s.NotifySettings)
	if _, err := r.SetSettings(login, s.NotifySettings); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) note(login string, n Note) {
	r.t.Helper()
	if err := r.Notify([]string{login}, n); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) step(d time.Duration) []Message {
	r.now = r.now.Add(d)
	r.Step(context.Background(), r.now)
	return r.x.take()
}

func (r *rig) tell(login string, n Note) Told {
	r.t.Helper()
	out, err := r.Tell(context.Background(), []string{login}, n)
	if err != nil {
		r.t.Fatal(err)
	}
	return out[login]
}

func (r *rig) devices(login string) int {
	l, err := r.Devices(login)
	if err != nil {
		r.t.Fatal(err)
	}
	return len(l)
}

func (r *rig) inbox(login string) fleetapi.Inbox {
	in, err := r.Inbox(login, 0, func(string) string { return "" }, func(l []ledger.Notification) (may, unsure []ledger.Notification, err error) { return l, nil, nil })
	if err != nil {
		r.t.Fatal(err)
	}
	return in
}

func TestAPushSaysNoMoreThanTheConfigurationAllows(t *testing.T) {
	t.Parallel()
	n := Note{Kind: fleetapi.NotifyMessage, Title: "The till\nis `rm -rf` shut", Body: "hunter2 opens it\n```\ncode()\n```\nnow", Link: "/intent/7", Sender: bob}
	for content, want := range map[string]string{
		"":           "Bob B: The till is … shut||",
		ContentTitle: "Bob B: The till is … shut||",
		ContentFull:  "Bob B: The till is … shut|[secret] opens it … now|/intent/7",
		ContentNone:  "There is news for you||",
	} {
		r := newRig(t)
		r.Content, r.Name = content, func(string) string { return "Bob B" }
		if told := r.tell(ada, n); told.Devices != 1 || told.Why != "" {
			t.Fatalf("%q: %+v", content, told)
		}
		got := r.x.take()
		if len(got) != 1 || got[0].To != token("ada") {
			t.Fatalf("%q: pushed %+v", content, got)
		}
		link, _ := got[0].Data["link"].(string)
		if s := got[0].Title + "|" + got[0].Body + "|" + link; s != want {
			t.Errorf("%q: pushed %q, want %q", content, s, want)
		}
		if r.x.auth != "Bearer fake-access" {
			t.Errorf("authorization %q", r.x.auth)
		}
		// The inbox has the body, without the secret.
		if in := r.inbox(ada); in.Unread != 1 || !strings.Contains(in.Items[0].Body, "code()") || strings.Contains(in.Items[0].Body, "hunter2") {
			t.Errorf("%q: inbox %+v", content, in)
		}
		if in := r.inbox(bob); len(in.Items) != 0 {
			t.Errorf("%q: Bob has Ada's: %+v", content, in)
		}
	}
}

func TestTheSameKeyIsToldOnceAndSeveralInOnePush(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for i := range 3 {
		n := Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: fmt.Sprintf("approval:%d", i)}
		r.note(ada, n)
		r.note(ada, n)
	}
	if got := r.step(0); len(got) != 0 {
		t.Fatalf("pushed before the others could come: %+v", got)
	}
	got := r.step(bundleFor)
	if len(got) != 1 || got[0].Title != "3 approvals wait" || len(r.inbox(ada).Items) != 3 {
		t.Fatalf("pushed %+v", got)
	}
	if got := r.step(time.Hour); len(got) != 0 {
		t.Fatalf("pushed again: %+v", got)
	}
	// What is over or read before its push is not pushed.
	r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: "approval:9"})
	r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi", Key: "m"})
	if err := r.Settle("approval:9"); err != nil {
		t.Fatal(err)
	}
	if err := r.Read(ada, nil, r.inbox(ada).Items[0].ID, func(l []ledger.Notification) (may, unsure []ledger.Notification, err error) { return l, nil, nil }); err != nil {
		t.Fatal(err)
	}
	if got := r.step(bundleFor); len(got) != 0 || r.inbox(ada).Unread != 0 {
		t.Fatalf("pushed what is over: %+v", got)
	}
}

// Of the requests only an urgent one passes the quiet hours; the morning's push names who is blocked.
func TestOnlyAnUrgentRequestPassesTheQuietHours(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.now = time.Date(2030, 1, 2, 23, 30, 0, 0, time.UTC)
	ask := func(kind, title string, urgent bool) {
		t.Helper()
		x := ledger.Request{Asker: "agent-01", Kind: kind, Title: title, Urgent: urgent, Authority: fleetapi.AuthorityFleet, State: ledger.RequestOpen,
			Created: r.now, Deadline: r.now.Add(48 * time.Hour), People: []ledger.RequestPerson{{Login: ada, At: r.now}}}
		if _, _, err := r.DB.AddRequest(x, 0, fleetapi.NotifyQuestion, r.now); err != nil {
			t.Fatal(err)
		}
	}
	ask(fleetapi.RequestBlocked, "stuck", false)
	ask(fleetapi.RequestQuestion, "which", false)
	if got := r.step(time.Minute); len(got) != 0 {
		t.Fatalf("told in the night: %+v", got)
	}
	ask(fleetapi.RequestBlocked, "down", true)
	if got := r.step(time.Minute); len(got) != 1 || got[0].Title != "down" {
		t.Fatalf("an urgent one: %+v", got)
	}
	was := r.Service // fleetd starts again
	r.Service = &Service{DB: was.DB, Push: was.Push, Now: was.Now, Log: was.Log, Clean: was.Clean}
	r.now = time.Date(2030, 1, 3, 6, 59, 0, 0, time.UTC)
	if got := r.step(0); len(got) != 0 {
		t.Fatalf("told before the morning: %+v", got)
	}
	if got := r.step(time.Minute); len(got) != 1 || got[0].Title != "stuck, and 1 more" {
		t.Fatalf("the morning's push: %+v", got)
	}
}

func TestQuietHours(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.now = time.Date(2030, 1, 2, 23, 30, 0, 0, time.UTC)
	told := r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "late"})
	if told.Devices != 0 || !strings.Contains(told.Why, "07:00 UTC") || len(r.x.take()) != 0 {
		t.Fatalf("told in the night: %+v", told)
	}
	r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: "a"})
	if got := r.step(time.Minute); len(got) != 0 {
		t.Fatalf("an approval passed unasked: %+v", got)
	}
	r.settings(ada, func(s *fleetapi.NotifySettings) { s.Approvals = true })
	r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: "b"})
	if got := r.step(time.Minute); len(got) != 1 || got[0].Title != "x waits" {
		t.Fatalf("an approval that may pass: %+v", got)
	}
	r.now = time.Date(2030, 1, 3, 6, 59, 0, 0, time.UTC)
	if got := r.step(0); len(got) != 0 {
		t.Fatalf("told before the morning: %+v", got)
	}
	if got := r.step(time.Minute); len(got) != 1 || got[0].Title != "2 new notifications" {
		t.Fatalf("the morning's push: %+v", got)
	}

	// By the person's own zone, and hours that end on the same day.
	s := Settings{fleetapi.NotifySettings{Quiet: true, From: "22:00", To: "07:00", Zone: "Asia/Kolkata"}}
	if s.quietUntil(time.Date(2030, 1, 2, 17, 0, 0, 0, time.UTC)).IsZero() || !s.quietUntil(time.Date(2030, 1, 2, 2, 0, 0, 0, time.UTC)).IsZero() {
		t.Error("quiet hours do not go by the zone")
	}
	s = Settings{fleetapi.NotifySettings{Quiet: true, From: "13:00", To: "14:00", Zone: "UTC"}}
	if s.quietUntil(time.Date(2030, 1, 2, 13, 30, 0, 0, time.UTC)).IsZero() || !s.quietUntil(time.Date(2030, 1, 2, 14, 0, 0, 0, time.UTC)).IsZero() {
		t.Error("quiet hours within a day are wrong")
	}
}

func TestAKindThatIsOffReachesTheInboxAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.settings(ada, func(s *fleetapi.NotifySettings) { s.Off = []string{fleetapi.NotifyAnswer} })
	r.note(ada, Note{Kind: fleetapi.NotifyAnswer, Title: "x"})
	if got := r.step(time.Minute); len(got) != 0 || r.inbox(ada).Unread != 1 {
		t.Fatalf("pushed %+v", got)
	}
	if _, err := r.SetSettings(ada, fleetapi.NotifySettings{Off: []string{"mail"}, From: "22:00", To: "07:00"}); err == nil {
		t.Error("a kind that is none was taken")
	}
}

func TestAnHourHasSoManyPushes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	pushed := 0
	for i := range hourly + 3 {
		r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: fmt.Sprint(i)})
		pushed += len(r.step(time.Minute))
	}
	if pushed != hourly {
		t.Fatalf("%d pushes in an hour, want %d", pushed, hourly)
	}
	r.note(bob, Note{Kind: fleetapi.NotifyMessage, Title: "x"})
	if got := r.step(time.Minute); len(got) != 1 || got[0].To != token("bob") {
		t.Fatalf("Ada's many count against Bob: %+v", got)
	}
	if got := r.step(time.Hour); len(got) != 1 || got[0].Title != "3 new messages" {
		t.Fatalf("what was held back: %+v", got)
	}
}

func TestADeviceThatIsGoneIsForgotten(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.device(ada, "ada-old")
	r.x.gone[token("ada-old")] = true
	if told := r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Devices != 1 || r.devices(ada) != 1 {
		t.Fatalf("told %+v, %d devices left", told, r.devices(ada))
	}
	r.x.take()

	// A receipt says it later.
	r.x.receipts["ticket-1"] = "DeviceNotRegistered"
	r.receipts(context.Background(), r.now)
	if r.devices(ada) != 1 {
		t.Fatal("asked for a receipt at once")
	}
	r.now = r.now.Add(receiptAfter)
	r.receipts(context.Background(), r.now)
	if r.devices(ada) != 0 {
		t.Fatal("a device whose receipt says it is gone is kept")
	}

	// 410 for the only one.
	r.x.status = http.StatusGone
	if told := r.tell(bob, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Devices != 0 || r.devices(bob) != 0 {
		t.Fatalf("after a 410: %+v, %d devices", told, r.devices(bob))
	}
	if told := r.tell(bob, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Why != "they have no device" || r.inbox(bob).Unread != 2 {
		t.Fatalf("with no device: %+v", told)
	}
}

func TestAPushThatFailedIsTriedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.x.status = http.StatusBadGateway
	if told := r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Devices != 0 || !strings.Contains(told.Why, "tried again") {
		t.Fatalf("told %+v", told)
	}
	r.x.status = 0
	if got := r.step(retryAfter - time.Second); len(got) != 0 {
		t.Fatalf("tried again at once: %+v", got)
	}
	if got := r.step(time.Second); len(got) != 1 {
		t.Fatalf("not tried again: %+v", got)
	}
	// What is refused is not sent again and again, and an old one is given up.
	r.x.status = http.StatusBadRequest
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "x"})
	r.x.status = 0
	if got := r.step(retryAfter); len(got) != 0 {
		t.Fatalf("a refused push was sent again: %+v", got)
	}
}

func TestNothingIsPushedToOneWhoLeft(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Known = func(d Device) (bool, error) { return d.Login != ada, nil }
	if told := r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Devices != 0 || len(r.x.take()) != 0 {
		t.Fatalf("told %+v", told)
	}
}

func TestAPhoneWithoutARightForAMomentIsKept(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	known := false
	r.Known = func(d Device) (bool, error) { return known, nil }
	if told := r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); told.Devices != 0 || !strings.Contains(told.Why, "tried again") {
		t.Fatalf("told %+v", told)
	}
	known = true
	if got := r.step(retryAfter); len(got) != 1 || r.devices(ada) != 1 {
		t.Fatalf("with its right again: %+v, %d devices", got, r.devices(ada))
	}
	// Another such moment much later is not the first one going on.
	known = false
	r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: "y"})
	if got := r.step(2 * time.Hour); len(got) != 0 || r.devices(ada) != 1 {
		t.Fatalf("a second moment: %+v, %d devices", got, r.devices(ada))
	}
	if got := r.step(retryAfter); len(got) != 0 || r.devices(ada) != 0 {
		t.Fatalf("without a right for %s: %+v, %d devices", goneFor, got, r.devices(ada))
	}
	if due, err := r.DB.DueNotifications(ada, r.now.Add(time.Hour)); err != nil || len(due) != 0 {
		t.Errorf("still waits: %+v %v", due, err)
	}
}

func TestADevicesFailedPushIsNotSentByAnothers(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if _, err := r.Register(Device{Login: ada, ID: "nPAD"}, fleetapi.NotifyRegister{Token: token("ada-pad"), Platform: "ios"}); err != nil {
		t.Fatal(err)
	}
	r.Shows = func(_ context.Context, d Device, l []ledger.Notification) (may, unsure []ledger.Notification, err error) {
		for _, n := range l {
			if (n.Title == "pad") == (d.ID == "nPAD") {
				may = append(may, n)
			}
		}
		return may, nil, nil
	}
	r.x.errs = map[string]string{token("ada-pad"): expoBusy}
	r.note(ada, Note{Kind: fleetapi.NotifyChange, Title: "phone"})
	r.note(ada, Note{Kind: fleetapi.NotifyChange, Title: "pad"})
	r.step(time.Minute)
	if due, err := r.DB.DueNotifications(ada, r.now.Add(time.Hour)); err != nil || len(due) != 1 || due[0].Title != "pad" {
		t.Fatalf("what waits: %+v %v", due, err)
	}
	r.x.errs = nil
	if got := r.step(retryAfter); len(got) != 1 || got[0].To != token("ada-pad") {
		t.Fatalf("tried again: %+v", got)
	}
}

func TestADeviceBelongsToWhoSignedInLast(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.device(bob, "ada")
	if r.devices(ada) != 0 || r.devices(bob) != 2 {
		t.Fatalf("Ada has %d, Bob %d", r.devices(ada), r.devices(bob))
	}
	for i := range mostDevices + 2 {
		r.now = r.now.Add(time.Second)
		r.device(bob, fmt.Sprintf("bob-%d", i))
	}
	if n := r.devices(bob); n != mostDevices {
		t.Errorf("Bob has %d devices", n)
	}
	// Not seen for 60 days, and read or not, 30 days old.
	r.note(bob, Note{Kind: fleetapi.NotifyMessage, Title: "x"})
	later := r.now.Add(unseenFor + time.Hour)
	if err := r.DB.TrimNotifications(later.Add(-keepFor), later.Add(-unseenFor), later); err != nil {
		t.Fatal(err)
	}
	if r.devices(bob) != 0 || len(r.inbox(bob).Items) != 0 {
		t.Error("what is old is kept")
	}
	for _, bad := range []fleetapi.NotifyRegister{{Token: "x", Platform: "ios"}, {Token: token("x"), Platform: "web"}} {
		if _, err := r.Register(Device{Login: ada}, bad); err == nil {
			t.Errorf("%+v was taken", bad)
		}
	}
}

func TestExpoTakesAHundredAtATime(t *testing.T) {
	t.Parallel()
	x := newExpo(t)
	msgs := make([]Message, 230)
	for i := range msgs {
		msgs[i].To = token(fmt.Sprint(i))
	}
	x.gone[token("229")] = true
	out, err := Expo{URL: x.URL}.Send(context.Background(), msgs)
	if err != nil || len(out) != 230 || !out[229].Gone || out[0].ID == "" || !slices.Equal(x.batches, []int{100, 100, 30}) || x.auth != "" {
		t.Fatalf("%d tickets in %v: %v", len(out), x.batches, err)
	}
}

func TestANoteIsChecked(t *testing.T) {
	t.Parallel()
	for _, n := range []Note{{}, {Title: "\u202e \n"}, {Title: strings.Repeat("x", 121)}, {Title: "x", Link: "http://pc2/x"}, {Title: "x", Link: "//pc2/x"},
		{Title: "x", Link: "javascript:alert(1)"}, {Title: "x", Link: "https://a:b@example.com/"}, {Title: "x", Body: strings.Repeat("x", 4001)}} {
		if n.Check() == nil {
			t.Errorf("%.80v was taken", n)
		}
	}
	for _, link := range []string{"", "/intent/7", "https://example.com/x?y=1"} {
		if err := (Note{Title: "x", Link: link}).Check(); err != nil {
			t.Error(err)
		}
	}
}

func TestAWordForAPerson(t *testing.T) {
	t.Parallel()
	people := []Person{{"asha@example.com", "Asha Rao", "asha@example.com"}, {"asha@example.org", "Asha Iyer", "asha@example.org"},
		{"rao", "Rao", ""}, {"ram@example.com", "Ram", "ram@example.com"}}
	for to, want := range map[string]string{"asha": "asha@example.com asha@example.org", "Asha Rao": "asha@example.com", "rao asha": "asha@example.com",
		"RAO": "rao", "ram@example.com": "ram@example.com", "ram@": "ram@example.com", "as": "", " ": "", "nobody": ""} {
		var got []string
		for _, p := range Find(people, to) {
			got = append(got, p.Login)
		}
		if s := strings.Join(got, " "); s != want {
			t.Errorf("%q means %q, want %q", to, s, want)
		}
	}
}

func TestNoPushNamesTheCallOfAnApproval(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Content = ContentFull
	r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "agent-03 waits for an approval", Body: "agent-03 wants to call google.mail.send", Key: "a"})
	if got := r.step(time.Minute); len(got) != 1 || got[0].Body != "" || strings.Contains(got[0].Title, "google") {
		t.Errorf("pushed: %+v", got)
	}
}

func TestWhatADeviceMayNotReadIsNotPushedToIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	sure := false
	r.Shows = func(_ context.Context, d Device, l []ledger.Notification) (may, unsure []ledger.Notification, err error) {
		for _, n := range l {
			switch {
			case n.Title == "open":
				may = append(may, n)
			case !sure:
				unsure = append(unsure, n)
			}
		}
		return may, unsure, nil
	}
	r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: "open", Sender: bob})
	r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: "shut", Sender: bob})
	if got := r.step(time.Minute); len(got) != 1 || !strings.HasSuffix(got[0].Title, "open") {
		t.Errorf("pushed: %+v", got)
	}
	sure = true
	if got := r.step(2 * time.Minute); len(got) != 0 {
		t.Errorf("pushed what it may not read: %+v", got)
	}
	if due, err := r.DB.DueNotifications(ada, r.now.Add(time.Hour)); err != nil || len(due) != 0 {
		t.Errorf("still waits: %+v %v", due, err)
	}
}
