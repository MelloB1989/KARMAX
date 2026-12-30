package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// planned gives a project of the rig plan tasks.
func (m *requestRig) planned(project string, ids ...string) {
	m.t.Helper()
	p := ledger.Plan{Milestones: []ledger.Milestone{{ID: "m1", Title: "One"}}}
	for _, id := range ids {
		p.Tasks = append(p.Tasks, ledger.PlanTask{ID: id, Milestone: "m1", Title: id})
	}
	if err := m.db.ImportPlan(project, p, m.at); err != nil {
		m.t.Fatal(err)
	}
}

// again is a fleetd that starts anew on the same ledger.
func (m *requestRig) again() {
	m.q = &Requests{N: m.notes, Clock: m.q.Clock, Tell: m.told, Chat: m.chat, Callback: m.q.Callback, Log: m.t.Logf, Now: func() time.Time { return m.at }}
	m.notes.SetRequests(m.q)
}

// byDay sets the usual quiet hours, and the clock to an hour of tomorrow.
func (m *requestRig) byDay(hour, minute int) time.Time {
	m.q.Clock = config.Requests{QuietFrom: "21:00", QuietTo: "08:00", Zone: "UTC"}
	d := time.Now().UTC().AddDate(0, 0, 1)
	m.at = time.Date(d.Year(), d.Month(), d.Day(), hour, minute, 0, 0, time.UTC)
	return m.at
}

// reminders are the chat's reminders to somebody, each as the hour it came at.
func (m *requestRig) pass(d time.Duration, each func()) (at map[string][]string) {
	at = map[string][]string{}
	for end := m.at.Add(d); !m.at.After(end); m.at = m.at.Add(5 * time.Minute) {
		n := len(m.chat.sent)
		if each != nil {
			each()
		}
		m.step()
		m.step() // nothing is due twice
		for _, x := range m.chat.sent[n:] {
			if ledger.IsReminder(x.Key) {
				at[x.Email] = append(at[x.Email], m.at.Format("2 15:04"))
			}
		}
	}
	return at
}

type dayOf struct {
	sent []string // when, whom and what
	of   map[string][2]int
	app  map[string]int
}

// madeUpWaits is a day and the morning after of 5 leads that ask 6 people 12 things, which are answered at different
// times or never. of counts each person's messages in their chat: requests, and reminders.
func madeUpWaits(t *testing.T, restarts bool) dayOf {
	m := newRequestRig(t)
	if err := m.db.Tag(fleetapi.Device{Role: fleetapi.RoleAdmin, StableID: "dev-op2", Name: "op2", Login: "op2@example.net", TaggedAt: m.at, TaggedBy: "operator"}); err != nil {
		t.Fatal(err)
	}
	start := m.byDay(8, 30)
	for i := range 5 {
		id := fmt.Sprint("p", i)
		if err := m.db.PutProject(ledger.Project{ID: id, Repo: id, PlanPath: "plan.md", Base: "main", Lead: "lead-" + id, State: ledger.ProjectActive, Created: m.at, Updated: m.at}); err != nil {
			t.Fatal(err)
		}
		if err := m.db.SetContacts(id, []ledger.Contact{{Role: "owner", Name: "Ada", Login: "ada@example.com"}, {Role: "owner_backup", Name: "Bob", Login: "bob@example.org"},
			{Role: "dev", Login: "asha@example.com"}, {Role: "reviewer", Login: "asha@example.org"}}, m.at); err != nil {
			t.Fatal(err)
		}
		m.planned(id, "a", "b")
	}
	type thing struct {
		lead, at, after int // minutes from 08:30; 0 is never answered
		body            string
	}
	things := []thing{
		{0, 0, 20, `"to":"owner","kind":"question"`},
		{0, 30, 0, `"to":"owner","kind":"question","holds":["a","b"]`},
		{1, 40, 300, `"to":"owner","kind":"approval"`},
		{1, 60, 0, `"to":"dev","kind":"blocked","holds":["a"]`},
		{2, 90, 600, `"to":"dev","kind":"question"`},
		{2, 100, 0, `"to":"reviewer","kind":"review","authority":"github","link":"https://github.com/o/r/pull/7","holds":["b"]`},
		{3, 120, 0, `"to":"reviewer","kind":"review","authority":"github","link":"https://github.com/o/r/pull/8"`},
		{3, 150, 0, `"to":"operator","kind":"approval"`},
		{3, 170, 45, `"to":"operator","kind":"question"`},
		{4, 180, 0, `"to":"owner","kind":"uat"`},
		{4, 240, 800, `"to":"owner","kind":"question","urgent":true`},
		{4, 300, 0, `"to":"owner","kind":"update"`},
	}
	out := dayOf{of: map[string][2]int{}, app: map[string]int{}}
	over, ids := map[int64]bool{}, map[int]int64{}
	titles, seen := map[int64]string{}, map[string]bool{}
	for minute := 0; minute <= 26*60; minute += 5 {
		m.at = start.Add(time.Duration(minute) * time.Minute)
		for i, x := range things {
			if x.at == minute {
				rec := m.api("POST", fleetapi.PathRequests, fmt.Sprint("lead-token-p", x.lead), fmt.Sprintf(`{"title":"Number %02d",%s}`, i, x.body))
				var r fleetapi.Request
				if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil || rec.Code != 200 {
					t.Fatal(rec.Code, rec.Body)
				}
				ids[i], titles[r.Request] = r.Request, fmt.Sprintf("Number %02d", i)
			}
			if x.after > 0 && x.at+x.after == minute {
				if ok, err := m.db.CloseRequest(ids[i], ledger.RequestAnswered, ledger.RequestAnswer{By: m.request(ids[i]).People[0].Login, Surface: "app"}, true, m.at); err != nil || !ok {
					t.Fatal(ok, err)
				}
				over[ids[i]] = true
			}
		}
		if restarts && minute%60 == 0 {
			m.again()
		}
		n, night := len(m.chat.sent), m.at.Hour() >= 21 || m.at.Hour() < 8
		m.step()
		if restarts && minute%60 == 0 {
			m.again()
			m.step()
		}
		for _, x := range m.chat.sent[n:] {
			c, is := out.of[x.Email], ledger.IsReminder(x.Key)
			if is {
				c[1]++
				if night {
					t.Errorf("%s: a reminder to %s at night", m.at.Format("15:04"), x.Email)
				}
			} else {
				c[0]++
			}
			out.of[x.Email] = c
			for id := range over {
				if strings.Contains(x.Text, titles[id]) {
					t.Errorf("%s: %s hears of %s, which was answered", m.at.Format("15:04"), x.Email, titles[id])
				}
			}
			out.sent = append(out.sent, m.at.Format("2 15:04 ")+x.Email+" "+x.Text)
		}
		for _, login := range []string{"ada@example.com", "bob@example.org", "asha@example.com", "asha@example.org", "op@example.com", "op2@example.net"} {
			l, err := m.db.UnreadNotifications(login)
			if err != nil {
				t.Fatal(err)
			}
			k := 0
			for _, x := range l {
				if !ledger.IsReminder(x.Key) {
					continue
				}
				if k++; k > 1 {
					t.Errorf("%s: %s has more than one reminder in the inbox", m.at.Format("15:04"), login)
				}
				if !seen[x.Key] {
					seen[x.Key] = true
					out.app[login]++
				}
				for id := range over {
					if strings.Contains(x.Title+x.Body, titles[id]) {
						t.Errorf("%s: the inbox of %s has %s, which was answered", m.at.Format("15:04"), login, titles[id])
					}
				}
			}
		}
	}
	return out
}

func TestADayOfPeopleWhoForget(t *testing.T) {
	was := madeUpWaits(t, false)
	for _, who := range slices.Sorted(maps.Keys(was.of)) {
		n := was.of[who]
		t.Logf("%s: before %d in the chat, now %d and %d reminders; reminders in the app %d", who, n[0], n[0], n[1], was.app[who])
	}
	for who, n := range was.app {
		if n == 0 || n > 6 {
			t.Errorf("%s: %d reminders in a day and a morning:\n%s", who, n, strings.Join(was.sent, "\n"))
		}
	}
	if len(was.app) == 0 {
		t.Error("nobody was reminded")
	}
	if now := madeUpWaits(t, true); !slices.Equal(now.sent, was.sent) || !maps.Equal(now.app, was.app) {
		t.Errorf("with a restart each hour:\n%s\nwithout:\n%s", strings.Join(now.sent, "\n"), strings.Join(was.sent, "\n"))
	}
}

func TestAPersonGetsOneReminderForAllAndNoneAfterAnAnswer(t *testing.T) {
	m := newRequestRig(t)
	m.contacts(ledger.Contact{Role: "owner", Name: "Ada", Login: "ada@example.com"})
	m.planned("shop", "a", "b", "c")
	m.byDay(9, 0)
	first := m.ask(`{"to":"ada@example.com","kind":"question","title":"Blue?","holds":["a","b"]}`)
	m.at = m.at.Add(20 * time.Minute)
	second := m.ask(`{"to":"ada@example.com","kind":"approval","title":"Drop it?"}`)
	at := m.pass(7*time.Hour+30*time.Minute, nil)
	if got := at["ada@example.com"]; len(got) == 0 {
		t.Fatalf("no reminder: %v", at)
	}
	var last outbound.PersonMessage
	for _, x := range m.chat.sent {
		if ledger.IsReminder(x.Key) && x.Email == "ada@example.com" {
			last = x
		}
	}
	for _, want := range []string{"2 requests still wait for your answer", "shop: Blue?", "asked at 09:00, holds up shop: 2 tasks", "shop: Drop it?", "asked at 09:20, holds up shop"} {
		if !strings.Contains(last.Text, want) {
			t.Errorf("no %q in %q", want, last.Text)
		}
	}
	m.ok(adaIP, "POST", answerPath(first.Request), `{"text":"blue"}`, nil)
	m.step()
	in := m.kinds(adaIP)
	if !strings.Contains(in, "Still waits for your answer: shop: Drop it?") {
		t.Errorf("the inbox after one answer:\n%s", in)
	}
	m.ok(adaIP, "POST", answerPath(second.Request), `{"choice":"approve"}`, nil)
	m.step()
	if l, err := m.db.UnreadNotifications("ada@example.com"); err != nil || len(l) != 0 {
		t.Errorf("unread after all answers: %+v, %v", l, err)
	}
	if at := m.pass(24*time.Hour, nil); len(at) != 0 {
		t.Errorf("reminded after the answers: %v", at)
	}
	if len(m.chat.closed) == 0 || slices.ContainsFunc(m.chat.closed, ledger.IsReminder) {
		t.Errorf("closed %q", m.chat.closed)
	}
}

func TestFourRemindersInADayAndThenOneEachMorning(t *testing.T) {
	for name, c := range map[string]struct {
		more string
		want []string
	}{
		"plain":      {``, []string{"0 13:00", "0 16:00", "0 19:00", "1 08:00", "1 11:00", "1 14:00", "1 17:00", "2 08:00", "3 08:00"}},
		"urgent":     {`,"urgent":true`, []string{"0 11:00", "0 12:00", "0 13:00", "0 14:00", "1 08:00", "2 08:00", "3 08:00"}},
		"production": {`,"urgent":true,"production":true`, []string{"0 11:00", "0 12:00", "0 13:00", "0 14:00", "1 08:00", "2 08:00", "3 08:00"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newRequestRig(t)
			start := m.byDay(10, 0)
			m.ask(`{"to":"operator","kind":"question","title":"Which?"` + c.more + `}`)
			m.at = start.Add(5 * time.Minute)
			var got []string
			got = append(got, m.pass(3*24*time.Hour, nil)["op@example.com"]...)
			for i := range got { // as days from the first
				var d int
				var hm string
				_, _ = fmt.Sscan(got[i], &d, &hm)
				at := time.Date(start.Year(), start.Month(), d, 0, 0, 0, 0, time.UTC)
				if d < start.Day() {
					at = at.AddDate(0, 1, 0)
				}
				got[i] = fmt.Sprintf("%d %s", int(at.Sub(start.Truncate(24*time.Hour)).Hours()/24), hm)
			}
			perDay := map[string]int{}
			for _, s := range got {
				perDay[s[:1]]++
			}
			for d, n := range perDay {
				if n > 4 {
					t.Errorf("%d on day %s", n, d)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

func TestOnlyProductionIsRemindedOfAtNight(t *testing.T) {
	for more, want := range map[string]bool{`,"urgent":true`: false, `,"urgent":true,"production":true`: true} {
		m := newRequestRig(t)
		m.byDay(22, 0)
		m.ask(`{"to":"operator","kind":"blocked","title":"It is down"` + more + `}`)
		if at := m.pass(9*time.Hour, nil); (len(at) > 0) != want {
			t.Errorf("%s: at night %v", more, at)
		}
	}
	m := newRequestRig(t)
	m.byDay(17, 0)
	m.ask(`{"to":"operator","kind":"question","title":"Not at night"}`)
	m.at = m.at.Add(5 * time.Hour)
	m.ask(`{"to":"operator","kind":"blocked","title":"It is down","urgent":true,"production":true}`)
	n := len(m.chat.sent)
	m.pass(9*time.Hour+55*time.Minute, nil)
	for _, x := range m.chat.sent[n:] {
		if strings.Contains(x.Text, "Not at night") {
			t.Errorf("at night: %q", x.Text)
		}
	}
	if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", `{"to":"operator","kind":"blocked","title":"x","production":true}`); rec.Code != 400 {
		t.Errorf("production that is not urgent: %d", rec.Code)
	}
}

func TestWhatHoldsNoWorkIsNotBroughtToMind(t *testing.T) {
	m := newRequestRig(t)
	m.planned("shop", "a")
	m.byDay(9, 0)
	m.ask(`{"to":"operator","kind":"review","title":"Read it"}`)
	m.ask(`{"to":"operator","kind":"live","title":"It is live"}`)
	if at := m.pass(48*time.Hour, nil); len(at) != 0 {
		t.Errorf("reminded at %v", at)
	}
	m.ask(`{"to":"operator","kind":"review","title":"Read it, too","holds":["a"]}`)
	if at := m.pass(24*time.Hour, nil); len(at) == 0 {
		t.Error("a review that holds a task is not brought to mind")
	}
	if rec := m.api("POST", fleetapi.PathRequests, "lead-token-shop", `{"to":"operator","kind":"question","title":"x","holds":["nope"]}`); rec.Code != 400 {
		t.Errorf("a plan task that is not there: %d", rec.Code)
	}
}

// A person who answered on GitHub says so once, in the chat or in the app; the lead hears it, and nobody is reminded again.
func TestAnsweredOnGitHubAlready(t *testing.T) {
	const review = `{"to":"operator","kind":"review","title":"Review %s","authority":"github","link":"https://github.com/o/r/pull/7","holds":["a"]}`
	reminded := func(t *testing.T, m *requestRig) outbound.PersonMessage {
		t.Helper()
		m.pass(8*time.Hour, nil)
		for _, x := range slices.Backward(m.chat.sent) {
			if ledger.IsReminder(x.Key) {
				return x
			}
		}
		t.Fatal("no reminder")
		return outbound.PersonMessage{}
	}
	start := func(t *testing.T) (*requestRig, int64, int64) {
		m := newRequestRig(t)
		m.planned("shop", "a")
		m.byDay(9, 0)
		return m, m.ask(fmt.Sprintf(review, "one")).Request, m.ask(fmt.Sprintf(review, "two")).Request
	}
	for name, say := range map[string]func(t *testing.T, m *requestRig, x outbound.PersonMessage, id int64) *httptest.ResponseRecorder{
		"in the chat": func(t *testing.T, m *requestRig, x outbound.PersonMessage, id int64) *httptest.ResponseRecorder {
			var of int64
			_, _ = fmt.Sscan(x.Request, &of)
			return m.fromChat(of, x.CallbackToken, fmt.Sprintf(`{"choice":"answered_there:%d"}`, id))
		},
		"in the app": func(_ *testing.T, m *requestRig, _ outbound.PersonMessage, id int64) *httptest.ResponseRecorder {
			return m.do(opIP, "POST", answerPath(id), `{"choice":"answered_there"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, one, two := start(t)
			x := reminded(t, m)
			if len(x.Choices) != 2 || !strings.HasPrefix(x.Choices[1].Label, "Already answered on GitHub") || !strings.Contains(x.Text, "say so here") {
				t.Fatalf("%+v", x)
			}
			if rec := say(t, m, x, two); rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			m.step()
			if told := strings.Join(m.told.told, "\n"); !strings.Contains(told, "Already answered on GitHub") || !strings.Contains(told, "Review two") {
				t.Errorf("the lead was told %q", told)
			}
			n := len(m.chat.sent)
			m.pass(24*time.Hour, nil)
			for _, x := range m.chat.sent[n:] {
				if strings.Contains(x.Text, "Review two") {
					t.Errorf("reminded again: %q", x.Text)
				}
			}
			if m.request(one).State != ledger.RequestOpen {
				t.Error("the other one is over too")
			}
		})
	}
	t.Run("the lead withdraws it", func(t *testing.T) {
		m, one, two := start(t)
		reminded(t, m)
		for _, id := range []int64{one, two} {
			if rec := m.api("POST", fmt.Sprintf("%s%d/withdraw", fleetapi.PathRequest, id), "lead-token-shop", ""); rec.Code != 200 {
				t.Fatal(rec.Code, rec.Body)
			}
		}
		if at := m.pass(48*time.Hour, nil); len(at) != 0 {
			t.Errorf("reminded at %v", at)
		}
		if !slices.ContainsFunc(m.chat.closed, ledger.IsReminder) {
			t.Errorf("the choices are still offered: %q", m.chat.closed)
		}
	})
}

func TestALeadChangesARequest(t *testing.T) {
	m := newRequestRig(t)
	m.planned("shop", "a")
	was := m.ask(`{"to":"owner","kind":"question","title":"Blue?","choices":[{"id":"b","label":"Blue"}]}`)
	change := func(id int64, token, body string) (fleetapi.Request, int) {
		rec := m.api("POST", fmt.Sprintf("%s%d/change", fleetapi.PathRequest, id), token, body)
		var r fleetapi.Request
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		return r, rec.Code
	}
	if _, code := change(was.Request, "lead-token-other", `{"title":"x"}`); code != 404 {
		t.Errorf("another lead: %d", code)
	}
	if _, code := change(was.Request, "lead-token-shop", `{}`); code != 400 {
		t.Errorf("nothing changed: %d", code)
	}
	now, code := change(was.Request, "lead-token-shop", `{"to":"bob@example.org","holds":["a"]}`)
	if code != 200 || now.Request == was.Request || now.Title != "Blue?" || len(now.Choices) != 1 || m.asked(now.Request) != "bob@example.org" || !slices.Equal(now.Holds, []string{"a"}) {
		t.Fatalf("%d %+v", code, now)
	}
	if s := m.request(was.Request).State; s != ledger.RequestWithdrawn {
		t.Errorf("the one before is %s", s)
	}
	if strings.Contains(m.kinds(adaIP), "Blue?") {
		t.Error("Ada's inbox still has it")
	}
	if _, code := change(was.Request, "lead-token-shop", `{"title":"Red?"}`); code != 409 {
		t.Errorf("one that is over: %d", code)
	}
	if again, code := change(now.Request, "lead-token-shop", `{"title":"Red?"}`); code != 200 || m.asked(again.Request) != "bob@example.org" || again.Title != "Red?" {
		t.Errorf("%d %+v", code, again)
	}
}

// A project that ended asks nobody any more, however it ended and whatever was open before fleetd knew that.
func TestNobodyIsRemindedForAProjectThatEnded(t *testing.T) {
	state := func(s string) func(t *testing.T, m *requestRig) {
		return func(t *testing.T, m *requestRig) {
			p, err := m.db.Project("shop")
			if err != nil {
				t.Fatal(err)
			}
			p.State = s
			if err := m.db.PutProject(*p); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		end  func(t *testing.T, m *requestRig)
		want string
	}{
		"closed": {func(t *testing.T, m *requestRig) {
			if ok, err := m.db.CloseProject("shop", m.at, "lead-shop"); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}, ledger.RequestWithdrawn},
		"closed before": {state(ledger.ProjectClosed), ledger.RequestOpen},
		"done":          {state(ledger.ProjectDone), ledger.RequestOpen},
		"cancelled":     {state(ledger.ProjectCancelled), ledger.RequestOpen},
	} {
		t.Run(name, func(t *testing.T) {
			m := newRequestRig(t)
			m.byDay(9, 0)
			r := m.ask(`{"to":"operator","kind":"question","title":"Blue?"}`)
			if at := m.pass(5*time.Hour, nil); len(at) == 0 {
				t.Fatal("not reminded while it is active")
			}
			c.end(t, m)
			if at := m.pass(30*time.Hour, nil); len(at) != 0 {
				t.Errorf("reminded at %v", at)
			}
			if s := m.request(r.Request).State; s != c.want {
				t.Errorf("the request is %s, want %s", s, c.want)
			}
			if c.want == ledger.RequestWithdrawn {
				if l, err := m.db.UnreadNotifications("op@example.com"); err != nil || len(l) != 0 {
					t.Errorf("unread: %+v %v", l, err)
				}
				return
			}
			state(ledger.ProjectActive)(t, m)
			if at := m.pass(24*time.Hour, nil); len(at) == 0 {
				t.Error("not reminded when it is active again")
			}
		})
	}
}

// What is older than the reminders waits for the next morning when fleetd is updated, and then people are told one after the other.
func TestTheFirstStartRingsNobodyAtOnce(t *testing.T) {
	m := newRequestRig(t)
	start := m.byDay(10, 0)
	m.notes.svc.Now = func() time.Time { return m.at }
	for i := range 3 {
		m.ask(fmt.Sprintf(`{"to":"owner","kind":"question","title":"Old %d"}`, i))
	}
	m.pass(5*time.Hour, nil)
	files, err := filepath.Glob(filepath.Join(filepath.Dir(t.TempDir()), "*", "fleet.db"))
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	raw, err := sql.Open("sqlite", files[0])
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if res, err := raw.Exec(`UPDATE requests SET remind=NULL`); err != nil { // files[0] is the rig's ledger
		t.Fatal(err)
	} else if n, _ := res.RowsAffected(); n != 3 {
		t.Fatalf("%d requests", n)
	}
	if _, err := raw.Exec(`UPDATE requests SET remind=NULL, reminds=0, reminded=0; DELETE FROM reminders; DELETE FROM notifications WHERE key LIKE 'remind:%'`); err != nil {
		t.Fatal(err)
	}
	m.again()
	m.notes.svc.Step(t.Context(), m.at)
	m.pushes.take()
	m.ask(`{"to":"operator","kind":"question","title":"New"}`)
	n := len(m.chat.sent)
	var pushed []string
	at := m.pass(start.AddDate(0, 0, 1).Sub(m.at), func() {
		m.notes.svc.Step(t.Context(), m.at)
		for _, p := range m.pushes.take() {
			if strings.Contains(p.Title, "till wait") {
				pushed = append(pushed, m.at.Format("15:04"))
			}
		}
	})
	day := start.AddDate(0, 0, 1).Format("2 ")
	for who, want := range map[string]string{"ada@example.com": "08:00", "bob@example.org": "08:40", "op@example.com": "09:20"} {
		l := at[who]
		if who == "op@example.com" { // the new one is brought to mind on the day itself, alone
			if len(l) != 2 || strings.HasPrefix(l[0], day) {
				t.Fatalf("%s: %v", who, l)
			}
			l = l[1:]
		}
		if len(l) != 1 || l[0] != day+want {
			t.Errorf("%s: reminded at %v, want %s", who, l, day+want)
		}
	}
	if !slices.Equal(pushed, []string{"08:05", "08:40"}) { // Ada and Bob have a phone; a push is one look after its round
		t.Errorf("pushed at %v", pushed)
	}
	for _, x := range m.chat.sent[n:] {
		if ledger.IsReminder(x.Key) && strings.Contains(x.Text, "New") && !strings.Contains(x.Text, "Old") {
			return
		}
	}
	t.Error("the new one is not brought to mind alone")
}

// A reminder that waited for a chat that was away is not sent for a project that ended meanwhile.
func TestAReminderThatWaitsIsNotSentOnceItsProjectEnded(t *testing.T) {
	for state, want := range map[string]bool{ledger.ProjectActive: true, ledger.ProjectDone: false, ledger.ProjectClosed: false} {
		m := newRequestRig(t)
		m.byDay(9, 0)
		m.ask(`{"to":"operator","kind":"question","title":"Blue?"}`)
		m.pass(90*time.Minute, nil) // its own message is out
		m.chat.fail = errors.New("away")
		if at := m.pass(4*time.Hour, nil); len(at) == 0 {
			t.Fatal("no reminder was tried")
		}
		p, err := m.db.Project("shop")
		if err != nil {
			t.Fatal(err)
		}
		p.State = state
		if err := m.db.PutProject(*p); err != nil {
			t.Fatal(err)
		}
		m.chat.fail = nil
		if at := m.pass(40*time.Minute, nil); len(at) > 0 != want {
			t.Errorf("%s: reminders at %v, want one: %v", state, at, want)
		}
	}
}
