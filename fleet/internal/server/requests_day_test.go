package server

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// threeOperators has two more admins beside op@example.com.
func threeOperators(m *requestRig) {
	m.t.Helper()
	for _, n := range []string{"op2", "op3"} {
		if err := m.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: "dev-" + n, Name: n, Login: n + "@example.net", TaggedAt: m.at, TaggedBy: "operator"}); err != nil {
			m.t.Fatal(err)
		}
	}
}

// madeUpDay asks 60 things of 8 people from 08:30 to 18:20 and lets a day pass: three operators, an owner, their backup,
// a developer, a reviewer, and a tester whom the fleet does not know. It counts what came to chats: new messages, and
// lines that something is done.
func madeUpDay(t *testing.T, clock config.Requests) (sent, done int, of map[string]int) {
	m := newRequestRig(t)
	threeOperators(m)
	m.contacts(ledger.Contact{Role: "owner", Login: "ada@example.com"}, ledger.Contact{Role: "owner_backup", Login: "bob@example.org"},
		ledger.Contact{Role: "dev", Login: "asha@example.com"}, ledger.Contact{Role: "reviewer", Login: "asha@example.org"},
		ledger.Contact{Role: "uat", Email: "cy@example.net"})
	clock.QuietFrom, clock.QuietTo, clock.Zone = "21:00", "08:00", "UTC"
	m.q.Clock = clock
	type thing struct {
		n     int
		body  string
		after int // minutes until it is answered, 0 for what waits for nobody
	}
	var kinds []thing
	for _, k := range []thing{
		{12, `"to":"owner","kind":"question"`, 20},
		{4, `"to":"owner","kind":"approval"`, 90},
		{2, `"to":"dev","kind":"blocked"`, 30},
		{6, `"to":"uat","kind":"uat"`, 40},
		{10, `"to":"reviewer","kind":"review","authority":"github","link":"https://github.com/o/r/pull/7"`, 50},
		{10, `"to":"operator","kind":"question"`, 25},
		{3, `"to":"operator","kind":"approval"`, 100},
		{1, `"to":"operator","kind":"blocked","urgent":true`, 10},
		{8, `"to":"owner","kind":"update"`, 0},
		{4, `"to":"owner","kind":"deploy"`, 0},
	} {
		for range k.n {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) != 60 {
		t.Fatalf("%d requests", len(kinds))
	}
	day := time.Now().UTC().AddDate(0, 0, 1)
	start := time.Date(day.Year(), day.Month(), day.Day(), 8, 30, 0, 0, time.UTC)
	ends := map[int][]int64{}
	for minute := range 26 * 60 {
		m.at = start.Add(time.Duration(minute) * time.Minute)
		if i := minute / 10; minute%10 == 0 && i < 60 {
			k := kinds[i*7%60] // 7 and 60 have no common divisor: each once, mixed
			r := m.ask(fmt.Sprintf(`{"project":"shop","title":"Number %d","body":"More about it.",%s}`, i, k.body))
			if k.after > 0 {
				ends[minute+k.after] = append(ends[minute+k.after], r.Request)
			}
		}
		for _, id := range ends[minute] {
			if _, err := m.db.CloseRequest(id, ledger.RequestAnswered, ledger.RequestAnswer{By: m.request(id).People[0].Login, Surface: "app"}, true, m.at); err != nil {
				t.Fatal(err)
			}
		}
		m.step()
	}
	of = map[string]int{}
	for _, x := range m.chat.sent {
		of[x.Email]++
	}
	return len(m.chat.sent), len(m.chat.closed), of
}

func TestAMadeUpDayInPeoplesChats(t *testing.T) {
	for _, c := range []struct {
		clock      config.Requests
		sent, done int
	}{
		{config.Requests{ChatGroup: config.ChatGroupLater}, 42, 42},
		{config.Requests{ChatGroup: config.ChatGroupNever}, 38, 38},
		{config.Requests{ChatGroup: config.ChatGroupNow}, 80, 80},
		{config.Requests{ChatTo: []string{"ADA@example.com"}}, 16, 16},
	} {
		sent, done, of := madeUpDay(t, c.clock)
		t.Logf("%+v: %d new messages, %d lines that something is done; %v", c.clock, sent, done, of)
		if sent != c.sent || done != c.done {
			t.Errorf("%+v: %d and %d, want %d and %d", c.clock, sent, done, c.sent, c.done)
		}
	}
}

func TestWhatIsAskedOfAllOperatorsComesToOneChatAfterTheOther(t *testing.T) {
	minutes := func(clock config.Requests, body string, answered int) (out []string) {
		m := newRequestRig(t)
		threeOperators(m)
		clock.QuietFrom, clock.QuietTo = "00:00", "00:00"
		m.q.Clock = clock
		start := time.Now().Truncate(time.Second)
		m.at = start
		r := m.ask(body)
		if n := len(m.request(r.Request).People); n != 3 {
			t.Fatalf("%d operators have it in their inboxes", n)
		}
		for minute := range 300 {
			m.at = start.Add(time.Duration(minute) * time.Minute)
			if minute == answered {
				if _, err := m.db.CloseRequest(r.Request, ledger.RequestAnswered, ledger.RequestAnswer{By: "op@example.com"}, true, m.at); err != nil {
					t.Fatal(err)
				}
			}
			was := len(m.chat.sent)
			m.step()
			for _, x := range m.chat.sent[was:] {
				if !ledger.IsReminder(x.Key) { // reminders_test.go
					out = append(out, fmt.Sprintf("%d %s", minute, x.Email))
				}
			}
		}
		if len(m.chat.closed) != len(out) {
			t.Errorf("%d chats have it, and %d were told that it is done", len(out), len(m.chat.closed))
		}
		return out
	}
	const plain, urgent = `{"to":"operator","kind":"approval","title":"a"}`, `{"to":"operator","kind":"blocked","title":"b","urgent":true}`
	for _, c := range []struct {
		name, group, body string
		to                []string
		answered          int
		want              []string
	}{
		{"nobody answers", "", plain, nil, 290, []string{"60 op2@example.net", "120 op3@example.net", "180 op@example.com"}},
		{"answered in time", "", plain, nil, 59, nil},
		{"answered after the first", "", plain, nil, 100, []string{"60 op2@example.net"}},
		{"urgent", "", urgent, nil, 20, []string{"0 op2@example.net", "15 op3@example.net"}},
		{"never", config.ChatGroupNever, urgent, nil, 290, nil},
		{"now", config.ChatGroupNow, plain, nil, 290, []string{"0 op2@example.net", "0 op3@example.net", "0 op@example.com"}},
		{"who gets none has no turn", "", plain, []string{"op@example.com"}, 290, []string{"60 op@example.com"}},
	} {
		if got := minutes(config.Requests{ChatGroup: c.group, ChatTo: c.to}, c.body, c.answered); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheOnlyOperatorIsAskedInTheirChat(t *testing.T) {
	m := newRequestRig(t)
	m.ask(`{"to":"operator","kind":"approval","title":"a"}`)
	m.step()
	if len(m.chat.sent) != 1 || m.chat.sent[0].Email != "op@example.com" {
		t.Errorf("%+v", m.chat.sent)
	}
}

func TestOnlyTheNamedGetRequestsInTheirChats(t *testing.T) {
	m := newRequestRig(t)
	m.q.Clock.ChatTo = []string{" Ada@Example.com"}
	m.ask(`{"to":"owner","kind":"question","title":"for Ada"}`)
	out := m.ask(`{"to":"uat","kind":"uat","title":"for Cy"}`) // whom the fleet does not know: nobody reached them, so the operators are next
	m.step()
	m.step()
	if len(m.chat.sent) != 1 || m.chat.sent[0].Email != "ada@example.com" {
		t.Errorf("%+v", m.chat.sent)
	}
	if p := m.request(out.Request).People; p[0].Chat != ledger.ChatNone || p[0].Error == "" || len(p) != 2 || p[1].Login != "op@example.com" {
		t.Errorf("%+v", p)
	}

	// Taken from the list while one waits to go out: it does not.
	m.q.Clock.ChatTo = nil
	m.ask(`{"to":"owner","kind":"question","title":"late"}`)
	m.q.Clock.ChatTo = []string{"bob@example.org"}
	m.step()
	if len(m.chat.sent) != 1 {
		t.Errorf("%+v", m.chat.sent)
	}
}

func TestWhatIsDecidedElsewhereIsOneShortMessage(t *testing.T) {
	m := newRequestRig(t)
	r := m.ask(`{"to":"owner","project":"shop","kind":"review","title":"Review pull 7","body":"A long story.","authority":"github","link":"https://github.com/o/r/pull/7"}`)
	m.step()
	if len(m.chat.sent) != 1 || m.chat.sent[0].Text != "shop: Review pull 7\n\nPlease answer it there, in GitHub." || m.chat.sent[0].Link != "https://github.com/o/r/pull/7" {
		t.Fatalf("%+v", m.chat.sent)
	}
	if _, err := m.db.CloseRequest(r.Request, ledger.RequestAnswered, ledger.RequestAnswer{Choice: "approve", By: "ada@example.com", Surface: "github"}, false, m.at); err != nil {
		t.Fatal(err)
	}
	m.step()
	m.step()
	if len(m.chat.sent) != 1 || len(m.chat.closed) != 1 {
		t.Errorf("sent %+v, closed %q", m.chat.sent, m.chat.closed)
	}
}

// Whom only the chat reaches is taken from the list while their request waits to go out: the asker hears of it, and the
// next are asked.
func TestWhoAskedHearsThatAChatTakenFromTheListWasTheOnlyWay(t *testing.T) {
	m := newRequestRig(t)
	out := m.ask(`{"to":"uat","kind":"uat","title":"for Cy"}`)
	m.q.Clock.ChatTo = []string{"ada@example.com"}
	m.step()
	if r := m.request(out.Request); r.Tell != ledger.TellUnheard || r.Next.After(m.at) {
		t.Errorf("tell %d, next %s", r.Tell, r.Next)
	}
	m.step()
	m.step()
	if p := m.request(out.Request).People; len(m.chat.sent) != 0 || len(p) != 2 || p[1].Login != "op@example.com" {
		t.Errorf("sent %+v, people %+v", m.chat.sent, p)
	}
	if len(m.told.told) != 1 || !strings.Contains(m.told.told[0], "it did not reach Cy (requests.chat_to does not name them any more).") {
		t.Errorf("the asker was told %q", m.told.told)
	}
}

// The same after a send to that chat failed: it may be out, so the chat is closed, and whoever asked hears of it no matter
// how that goes, or when they can be told.
func TestWhoAskedHearsOfAChatTakenFromTheListAfterAFailedSend(t *testing.T) {
	away := errors.New("away")
	for name, c := range map[string]struct {
		close  error // what closing the chat says
		asker  error // what telling the asker says, until the chat was closed or that was tried
		closed int
	}{
		"told before the chat is closed":     {closed: 1},
		"told after the chat was closed":     {asker: away, closed: 1},
		"the chat cannot be closed":          {close: away},
		"nor can the asker be told at first": {close: away, asker: away},
	} {
		t.Run(name, func(t *testing.T) {
			m := newRequestRig(t)
			m.chat.fail = away
			out := m.ask(`{"to":"uat","kind":"uat","title":"for Cy"}`)
			m.step()
			if len(m.chat.sent) != 1 {
				t.Fatalf("sent %+v", m.chat.sent)
			}
			m.q.Clock.ChatTo = []string{"ada@example.com"}
			m.chat.fail, m.told.fail = c.close, c.asker
			for range 3 {
				m.at = m.at.Add(2 * time.Minute)
				m.step()
			}
			m.told.fail = nil
			m.at = m.at.Add(tellAgainAfter)
			m.step()
			if p := m.request(out.Request).People; len(m.chat.sent) != 1 || len(p) != 2 || p[1].Login != "op@example.com" {
				t.Errorf("sent %+v, people %+v", m.chat.sent, p)
			}
			if len(m.chat.closed) != c.closed {
				t.Errorf("closed %q", m.chat.closed)
			}
			if len(m.told.told) != 1 || !strings.Contains(m.told.told[0], "it did not reach Cy (sending it to their chat did not go through, and requests.chat_to does not name them any more).") {
				t.Errorf("the asker was told %q", m.told.told)
			}
		})
	}
}
