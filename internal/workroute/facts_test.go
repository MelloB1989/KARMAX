package workroute

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/tracker"
	"github.com/MelloB1989/karmax/internal/work"
)

var noon = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)

// logged is an event as the log gives it back: through JSON.
func logged(t testing.TB, e bus.Event) bus.Event {
	t.Helper()
	b, err := json.Marshal(e.Payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Payload = nil
	if err := json.Unmarshal(b, &e.Payload); err != nil {
		t.Fatal(err)
	}
	return e
}

func fromSource(t testing.TB, e sources.Event) Event {
	t.Helper()
	ev, skip := FromBus(logged(t, e.BusEvent("agent")))
	if skip != "" {
		t.Fatalf("not placed: %+v", e)
	}
	return ev
}

func chatEvent(id, chat, from, text string, at time.Time, more map[string]any) bus.Event {
	p := map[string]any{"message_id": id, "channel_id": chat, "karmax_channel_id": "wa", "channel_type": "whatsapp",
		"sender_id": from, "sender_name": from, "content": text, "timestamp": at, "chat_name": "Room " + chat,
		"account": "wa", "audience": "group", "thread": "", "sender_verified": true}
	for k, v := range more {
		p[k] = v
	}
	e := bus.NewEvent(bus.EventCommsMessage, "agent", p)
	e.ID, e.Timestamp = comms.InboundEventID("wa", id), at
	return bus.WithConversation(e, bus.Conversation{Channel: "whatsapp", ID: "wa/" + chat, Person: from})
}

func refsOf(e Event) string {
	var out []string
	for _, r := range e.Refs {
		out = append(out, r.Kind+":"+r.Key)
	}
	return strings.Join(out, " ")
}

func TestAChatIsNotAFact(t *testing.T) {
	ev, skip := FromBus(logged(t, chatEvent("m1", "g1", "Asha", "the totals are off again", noon, nil)))
	if skip != "" || len(ev.Refs) != 0 || ev.Object {
		t.Fatalf("a chat message brought facts: %+v", ev)
	}
	if ev.Arrival.Chats[0] != "chat:conv:whatsapp:wa/g1" || ev.Arrival.Accounts[0] != "account:whatsapp:wa" {
		t.Fatalf("arrival %+v", ev.Arrival)
	}
	if ev.Audience != "conv:whatsapp:wa/g1" || !ev.At.Equal(noon) || ev.ID != "comms:wa:m1" {
		t.Fatalf("event %+v", ev.Event)
	}
	if strings.Contains(ev.Title+ev.What, "totals") {
		t.Fatalf("the title holds the message: %q %q", ev.Title, ev.What)
	}
}

func TestAThreadIsAFactOnlyWhereItIsTheConversation(t *testing.T) {
	conv := func(ch, id string) bus.Conversation {
		return bus.Conversation{Channel: ch, ID: id, Person: "asha@acme.example"}
	}
	mail := fromSource(t, sources.Event{Source: "gmail", Account: "me@acme.example", Key: "m1", Title: "Email from Asha: Invoice", At: noon,
		Conversation: conv("gmail", "me@acme.example/t9"), Data: map[string]any{"thread": "t9", "email_subject": "Invoice"}})
	if refsOf(mail) != "thread:conv:gmail:me@acme.example/t9" {
		t.Fatalf("mail: %s", refsOf(mail))
	}
	space := map[string]any{"space": "spaces/S", "thread": "spaces/S/threads/T", "text": "hello", "sender_name": "Asha"}
	inSpace := fromSource(t, sources.Event{Source: "gchat", Account: "me@acme.example", Key: "m2", Title: "Asha: hello", At: noon,
		Conversation: conv("gchat", "me@acme.example/spaces/S/threads/T"), Data: space})
	if refsOf(inSpace) != "thread:conv:gchat:me@acme.example/spaces/S/threads/T" {
		t.Fatalf("space: %s", refsOf(inSpace))
	}
	direct := fromSource(t, sources.Event{Source: "gchat", Account: "me@acme.example", Key: "m3", Title: "Asha: hello", At: noon,
		Conversation: conv("gchat", "me@acme.example/spaces/S"), Data: space})
	if refsOf(direct) != "" {
		t.Fatalf("a direct message's own thread id is not a fact: %s", refsOf(direct))
	}
	if inSpace.Arrival.Chats[0] != direct.Arrival.Chats[0] {
		t.Fatalf("one room, two chats: %v %v", inSpace.Arrival.Chats, direct.Arrival.Chats)
	}
	slack := fromSource(t, sources.Event{Source: "slack", Account: "acme", Key: "T:C1:17.1", Title: "#ops — Asha: hello", At: noon,
		Conversation: conv("slack", "acme/C1/17.1"), Data: map[string]any{"channel": "C1", "thread_ts": "17.1", "ts": "17.1", "text": "hello"}})
	if refsOf(slack) != "thread:conv:slack:acme/C1/17.1" || slack.Arrival.Chats[0] != "chat:conv:slack:acme/C1" {
		t.Fatalf("slack: %s in %v", refsOf(slack), slack.Arrival.Chats)
	}
	for _, e := range []Event{inSpace, direct, slack} {
		if strings.Contains(e.Title, "hello") {
			t.Fatalf("the title holds the message: %q", e.Title)
		}
	}
}

func TestOnePRHoweverItIsSeen(t *testing.T) {
	pr := func(login, state string) Event {
		return fromSource(t, sources.Event{Source: "github", Account: login, Key: "n@" + login, Title: "Review requested: Fix totals (Acme/Web#7)",
			URL: "https://github.com/Acme/Web/pull/7", At: noon, Conversation: bus.Conversation{Channel: "github", ID: "acme/web#7"},
			Data: map[string]any{"repo": "Acme/Web", "owner": "Acme", "number": 7, "state": state, "subject_title": "Fix totals"}})
	}
	a, b := pr("one", "open"), pr("two", "merged")
	webhook, skip := FromBus(logged(t, bus.NewEvent(tracker.EventKind, "agent", map[string]any{"source": "github", "kind": "pull_request",
		"action": "opened", "title": "Fix totals", "ref": "#7", "project": "Acme/Web", "url": "https://github.com/Acme/Web/pull/7"})))
	if skip != "" {
		t.Fatal("the webhook's PR was not placed")
	}
	for _, e := range []Event{a, b, webhook} {
		if refsOf(e) != "pr:acme/web#7" || !e.Object || !e.Arrival.ObjectIsEvent || e.Arrival.Owners[0] != "owner:github.com:acme" {
			t.Fatalf("%s %+v", refsOf(e), e.Arrival)
		}
	}
	if a.Outcome != "" || b.Outcome != "merged" {
		t.Fatalf("outcomes %q %q", a.Outcome, b.Outcome)
	}
}

func TestACalendarFactIsTheOccurrence(t *testing.T) {
	meet := func(id, series string, start time.Time) Event {
		return fromSource(t, sources.Event{Source: "gcal", Account: "me@acme.example", Key: id + start.String(), Title: "Coming up: Weekly sync", At: noon,
			Conversation: bus.Conversation{Channel: "gcal", ID: "me@acme.example/" + id},
			Data:         map[string]any{"event_id": id, "recurring_id": series, "start": start.Format(time.RFC3339)}})
	}
	week := 7 * 24 * time.Hour
	if refsOf(meet("s_1", "s", noon)) == refsOf(meet("s_2", "s", noon.Add(week))) {
		t.Fatal("two occurrences are one fact")
	}
	// A provider that names every occurrence by its series.
	if refsOf(meet("s", "s", noon)) == refsOf(meet("s", "s", noon.Add(week))) {
		t.Fatal("the series is the fact")
	}
	if refsOf(meet("s_1", "s", noon)) != refsOf(meet("s_1", "s", noon.Add(time.Hour))) {
		t.Fatal("a moved occurrence is another one")
	}
	if meet("x", "", noon).Object {
		t.Fatal("a meeting may still join by judgement")
	}
}

func TestAnAlarmIsItsCondition(t *testing.T) {
	alarm := func(state string) Event {
		return fromSource(t, sources.Event{Source: "aws", Account: "prod", Type: "alarm." + state, Key: "k" + state, Title: "Alarm cpu is " + state,
			At: noon, Condition: "aws-alarm/1/r/cpu", Clears: state == "OK", Urgent: true, Data: map[string]any{"account_id": "1"}})
	}
	a, ok := alarm("ALARM"), alarm("OK")
	if refsOf(a) != "alarm:aws-alarm/1/r/cpu" || refsOf(ok) != refsOf(a) || a.Kind != work.KindAlarm || !a.Object {
		t.Fatalf("%s %+v", refsOf(a), a.Event)
	}
	if a.Outcome != "" || ok.Outcome == "" || a.Severity != "urgent" {
		t.Fatalf("outcome %q %q severity %q", a.Outcome, ok.Outcome, a.Severity)
	}
}

// Only an address names an object in a sentence. "harbor #45" may be a seat.
func TestWordsAreNotFacts(t *testing.T) {
	say := func(text string) Event {
		ev, _ := FromBus(logged(t, chatEvent("m", "g1", "Asha", text, noon, nil)))
		return ev
	}
	for _, s := range []string{"harbor #45 is by the window", "web#7 please", "see acme/web#7"} {
		if ev := say(s); len(ev.Refs)+len(ev.Mentions) != 0 {
			t.Fatalf("%q brought %v %v", s, ev.Refs, ev.Mentions)
		}
	}
	ev := say("can you look at https://github.com/Acme/Web/pull/7/files, thanks")
	if len(ev.Mentions) != 1 || ev.Mentions[0].Ref != work.PRRef("acme/web", 7) || ev.Mentions[0].Owners[0] != "owner:github.com:acme" || len(ev.Refs) != 0 {
		t.Fatalf("mentions %+v", ev.Mentions)
	}
}

func hook(route, body string) bus.Event {
	return bus.NewEvent(bus.EventWebhookFired, "agent", map[string]any{"webhook_id": "h", "route": route, "body": body, "sender_verified": true})
}

func TestWhatIsNotRouted(t *testing.T) {
	custom := map[string]any{"_webhook": "shop", "sender_verified": true, "event_kind": "order.paid", "task_id": "7"}
	for name, tc := range map[string]struct {
		e    bus.Event
		want Skip
	}{
		"a timer":            {bus.NewEvent(bus.EventTimerFired, "agent", map[string]any{"message": "stand up", "task": "t1"}), Own},
		"a tool call":        {bus.NewEvent(bus.EventToolCalled, "agent", map[string]any{"task": "t1"}), Own},
		"names nothing":      {hook("/x", `{"a":1,"id":"d1","user_id":4}`), SkipNoSubject},
		"says it in words":   {hook("/x", `{"issue":"the door is broken"}`), SkipNoSubject},
		"is not JSON":        {hook("/x", `a=1&b=2`), SkipNotJSON},
		"a copy for agents":  {bus.NewEvent(bus.EventUserDefined, "agent", custom), Own},
		"no conversation":    {bus.NewEvent(bus.EventCommsMessage, "agent", map[string]any{"content": "hello"}), SkipNoChat},
		"a source's backlog": {sources.Event{Source: "github", Account: "one", Key: "k", Title: "t", At: noon, Backlog: true}.BusEvent("agent"), SkipBacklog},
	} {
		if ev, skip := FromBus(logged(t, tc.e)); skip != tc.want {
			t.Errorf("%s: %q, want %q: %+v", name, skip, tc.want, ev)
		}
	}
}

func TestAWebhookIsRoutedByWhatItNames(t *testing.T) {
	for body, want := range map[string]string{
		`{"event":"done","task":"t_1","text":"finished"}`:                                      "task:/r/task/t_1",
		`{"ticket_id":7,"status":"open"}`:                                                      "task:/r/ticket/7",
		`{"data":{"incident":{"id":"inc-3"}}}`:                                                 "task:/r/incident/inc-3",
		`{"issue":{"number":7},"repository":{"full_name":"acme/web"}}`:                         "task:/r/issue/acme/web#7",
		`{"issue":{"number":7},"repository":{"full_name":"acme/app"}}`:                         "task:/r/issue/acme/app#7",
		`{"pull_request":{"number":7,"html_url":"https://github.com/acme/web/pull/7"}}`:        "pr:acme/web#7",
		`{"text":"build is green","url":"https://github.com/acme/web/pull/7","user":{"id":1}}`: "pr:acme/web#7",
	} {
		ev, skip := FromBus(logged(t, hook("/r", body)))
		if skip != "" || refsOf(ev) != want || !ev.Object || ev.Title == "" {
			t.Errorf("%s: %q %s, want %s", body, skip, refsOf(ev), want)
		}
	}
	// An endpoint made in the console publishes the body itself, under a kind
	// its owner chose.
	ev, skip := FromBus(logged(t, bus.NewEvent("order.paid", "", map[string]any{"_webhook": "shop", "sender_verified": true, "task_id": "7"})))
	if skip != "" || refsOf(ev) != "task:shop/task/7" {
		t.Errorf("a custom endpoint: %q %s", skip, refsOf(ev))
	}
}

// One provider item published twice is one event.
func TestASourcesItemKeepsItsID(t *testing.T) {
	e := sources.Event{Source: "gmail", Account: "me@acme.example", Key: "m1", Title: "Email", At: noon}
	a, b := fromSource(t, e), fromSource(t, e)
	if a.ID != b.ID || a.BusID != b.BusID {
		t.Fatalf("ids %q %q, bus %q %q", a.ID, b.ID, a.BusID, b.BusID)
	}
	e.Key = strings.Repeat("k", 400)
	if long := fromSource(t, e); len(long.ID) > 190 {
		t.Fatalf("id of %d characters", len(long.ID))
	}
}

func TestQuotedText(t *testing.T) {
	at := func(id, text string) said { return said{event: id, text: text} }
	recent := []said{at("e3", "ok"), at("e2", "[replying to: the totals] are off [again] today"), at("e1", "the totals")}
	for text, want := range map[string]string{
		"[replying to: the totals] which ones?":       "e1",
		"[replying to: are off [again] today] yes":    "e2",
		"[replying to: the totals of last month] yes": "",
		"the totals":                            "",
		"[replying to:   the   totals ] spaced": "e1",
		"[replying to: ok] go on":               "e3",
	} {
		if got := quotedIn(text, recent); got != want {
			t.Errorf("%q quotes %q, want %q", text, got, want)
		}
	}
	twice := []said{at("e9", "please send the report"), at("e8", "please send the report")}
	if got := quotedIn("[replying to: please send the report] done", twice); got != "" {
		t.Errorf("two messages say that, and %q was picked", got)
	}
}

// A post that nothing vouches for places work by no fact, on whatever channel.
func TestAnUnsignedMessageOnlySuggests(t *testing.T) {
	for _, signed := range []bool{true, false} {
		e := chatEvent("x1", "room", "Asha", "see https://github.com/acme/web/pull/7", time.Now(), map[string]any{"reply_to_id": "x0"})
		if !signed {
			delete(e.Payload, comms.PayloadSenderVerified)
		}
		ev, skip := FromBus(e)
		if skip != "" || ev.Unverified == signed || (len(ev.Mentions) == 1) != signed || (len(ev.named) == 1) == signed {
			t.Errorf("signed %v: %+v %v", signed, ev, skip)
		}
	}
}
