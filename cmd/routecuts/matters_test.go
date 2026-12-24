package main

// The hardest case, made up: one matter over several channels without a
// number they share, beside look-alikes that must stay apart. Every name is
// invented. The labels are complete by construction: each event's "same"
// lists every earlier event of its matter, and a look-alike's is empty, so
// a join to an item that holds none of them is a wrong one.
//
// Regenerate the files with: go test ./cmd/routecuts -run TestMattersFile -update

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
)

var update = flag.Bool("update", false, "write the made-up test set to testdata")

const (
	mattersEvents    = "testdata/matters.events.jsonl"
	mattersLabels    = "testdata/matters.labels.jsonl"
	mattersCompanies = "testdata/matters.companies.json"
)

var companies = []struct {
	slug   string
	people [3]string
}{
	{"acme-tiles", [3]string{"Asha", "Bruno", "Chidi"}},
	{"brightwell-foods", [3]string{"Dana", "Emil", "Farah"}},
	{"corvid-logistics", [3]string{"Goran", "Hana", "Ines"}},
	{"dunmore-print", [3]string{"Jonas", "Kavya", "Liam"}},
	{"elmfield-clinic", [3]string{"Mira", "Nadim", "Olga"}},
	{"fernhill-bakery", [3]string{"Pavel", "Quinn", "Rosa"}},
	{"granite-studio", [3]string{"Sven", "Tara", "Umar"}},
	{"harbor-lane-hotels", [3]string{"Vera", "Wole", "Xenia"}},
	{"ivy-court-schools", [3]string{"Yusuf", "Zoe", "Arjun"}},
	{"juniper-labs", [3]string{"Bea", "Cyril", "Dilnoza"}},
	{"kestrel-motors", [3]string{"Esme", "Femi", "Greta"}},
	{"linden-gardens", [3]string{"Hugo", "Ilse", "Jakob"}},
}

// situations are what a matter is about, each with three objects; {o} is the
// object. open, follow and close are said on three different channels.
var situations = []struct {
	open, follow, close string
	objects             [3]string
}{
	{"the {o} is leaking again, there is water on the floor since this morning", "had someone look at the {o}: the seal is gone, the part comes later this week", "new seal is in on the {o}, it stayed dry all evening", [3]string{"cold room", "dishwasher", "staff shower"}},
	{"the {o} keeps printing blank pages, nothing we try helps", "about the {o} problem: the vendor says it is the print head, they will send a person", "the {o} prints fine again after the head was swapped", [3]string{"label printer", "invoice printer", "badge printer"}},
	{"can we move the {o} to next week? half the team is away", "for the {o}: next Tuesday afternoon works for everyone who replied", "{o} is set for Tuesday afternoon, invites are out", [3]string{"quarterly review", "safety drill", "supplier visit"}},
	{"the {o} was charged twice this month", "I checked the statement, the {o} charge really is there two times", "the bank returned the extra {o} charge, all square now", [3]string{"cleaning contract", "parking permit", "software licence"}},
	{"the {o} came with the wrong items, half of it is not what we ordered", "sent photos of the {o} to the supplier, they agree it was packed wrong", "the right {o} arrived this morning, the wrong one was collected", [3]string{"glassware delivery", "flour delivery", "uniform order"}},
	{"nobody can log in to the {o} since lunch", "the {o} login trouble: their support says a certificate ran out", "{o} logins work again, the certificate was renewed", [3]string{"booking site", "payroll portal", "stock system"}},
	{"the {o} smells of burning when it runs", "electrician checked the {o}, a worn belt, he is ordering one", "belt replaced on the {o}, no smell any more", [3]string{"extractor fan", "dough mixer", "air handler"}},
	{"we need a quote for repainting the {o}", "two painters came by to measure the {o}, prices expected soon", "went with the cheaper painter for the {o}, they start on the first", [3]string{"front hall", "loading bay", "waiting room"}},
	{"the {o} is still not signed, legal has had it for weeks", "chased legal on the {o}, they want one clause about notice changed", "the {o} is signed by both sides, copy is in the shared folder", [3]string{"lease renewal", "supply agreement", "maintenance contract"}},
	{"a customer complained that the {o} was rude on the phone", "spoke with the person on the {o} shift, there was a misunderstanding", "called the customer back about the {o} complaint, they accepted the apology", [3]string{"reception desk", "evening helpline", "weekend front desk"}},
	{"the {o} alarm went off three nights in a row", "the alarm company says the {o} sensor is too sensitive near the vent", "moved the {o} sensor away from the vent, quiet since", [3]string{"back door", "storeroom", "server cupboard"}},
	{"the {o} needs a new supplier, the current one is closing", "found two possible suppliers for the {o}, samples on their way", "switched the {o} to the new supplier from next month", [3]string{"coffee beans", "packaging boxes", "cleaning products"}},
	{"the {o} is overdue and the client keeps asking", "the {o}: design is done, waiting on the final photos", "sent the {o} to the client, they are happy with it", [3]string{"brochure draft", "website mockup", "menu redesign"}},
	{"the {o} lift is stuck between floors again", "the lift engineer looked at the {o} lift, a door contact is faulty", "the {o} lift runs normally after the contact was changed", [3]string{"goods", "guest", "east wing"}},
	{"someone keeps parking in the {o}", "left a note on the car in the {o}, and told the landlord", "the landlord put up a sign at the {o}, it has stayed free", [3]string{"delivery bay", "disabled space", "fire lane"}},
	{"the {o} for the new starter is not ready", "ordered the {o} for the new starter, it ships tomorrow", "the new starter has the {o} and it is set up", [3]string{"laptop", "access card", "uniform"}},
	{"the {o} heating does not come on in the mornings", "the heating firm says the {o} timer lost its settings in the power cut", "reset the {o} timer, warm in the mornings again", [3]string{"office", "classroom block", "workshop"}},
	{"can we get the {o} cleaned before the inspection", "booked a deep clean of the {o} for the day before the inspection", "the {o} was cleaned, inspector had no remarks about it", [3]string{"kitchen", "treatment rooms", "paint shop"}},
	{"the {o} keeps dropping the connection", "the internet provider tested the {o} line, a damaged cable outside", "the {o} connection has been steady since the cable was replaced", [3]string{"shop wifi", "card terminal", "camera system"}},
	{"we are running low on {o} and the order did not go out", "placed the {o} order by phone, they promise delivery in two days", "{o} delivered, the shelf is full again", [3]string{"printer toner", "gloves", "napkins"}},
}

// otherTasks are a second piece of work on the same object.
var otherTasks = []string{
	"can someone book the yearly inspection of the {o}",
	"we should add the {o} to the insurance list",
	"who has the manual for the {o}? I want to check the warranty",
	"please put the {o} on the agenda for the budget meeting",
	"the new staff need a short walkthrough of the {o}",
	"can we get a second key made for the {o}",
}

var allChannels = []string{"wa", "gc", "mail", "slack"}

type mEvent struct {
	ID      string            `json:"id"`
	Kind    bus.EventKind     `json:"kind"`
	At      time.Time         `json:"at"`
	Payload map[string]any    `json:"payload"`
	Meta    map[string]string `json:"meta,omitempty"`
}

type mLabel struct {
	Event string   `json:"event"`
	Same  []string `json:"same"`
}

// setEvent is an event of the set with what the test knows of it.
type setEvent struct {
	ev      mEvent
	channel string
	text    string
	matter  int // -1 for a look-alike
}

// message is one event of the set as its channel's reader writes it.
func message(id, channel string, company int, who, text string, at time.Time) mEvent {
	slug := companies[company].slug
	acct := slug + "@example.com"
	var e bus.Event
	switch channel {
	case "wa":
		chat := slug + "-team"
		e = bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, "", map[string]any{
			"channel_type": "whatsapp", "channel_id": chat, "karmax_channel_id": slug, "account": slug, "message_id": id,
			"sender_id": strings.ToLower(who), "sender_name": who, "content": text, "is_group": true, "audience": "group",
			"chat_name": slug + " team", "timestamp": at.Format(time.RFC3339), bus.PayloadSenderVerified: true}),
			bus.Conversation{Channel: "whatsapp", ID: slug + "/" + chat, Person: who})
		e.ID = "comms:" + slug + ":" + id
	case "gc":
		space := "spaces/" + slug
		src := sources.Event{Source: "gchat", Account: acct, Type: "message", Key: "gchat|" + acct + "|" + space + "/messages/" + id,
			Title: slug + " — " + who + ": " + text, At: at, Audience: "group",
			Summary:      "From: " + who + "\nWhere: " + slug + " (group chat)\nMessage:\n" + text + "\nChat account: " + acct + " (reply as this account: space " + space + ")",
			Conversation: bus.Conversation{Channel: "gchat", ID: acct + "/" + space, Person: who},
			Data: map[string]any{"space": space, "space_name": slug, "space_type": "GROUP_CHAT", "message": space + "/messages/" + id,
				"thread": "", "sender": "users/" + strings.ToLower(who), "sender_name": who, "text": text}}
		e = src.BusEvent("")
	case "mail":
		src := sources.Event{Source: "gmail", Account: acct, Type: "message", Key: "gmail|" + acct + "|" + id,
			Title: who + ": " + text, Summary: text, At: at, Audience: "dm",
			Conversation: bus.Conversation{Channel: "gmail", ID: acct + "/t-" + id, Person: who},
			Data: map[string]any{"thread": "t-" + id, "message": id, "from": who + " <" + strings.ToLower(who) + "@" + slug + ".example>",
				"email_subject": text}}
		e = src.BusEvent("")
	case "slack":
		src := sources.Event{Source: "slack", Account: slug, Type: "message.channel", Key: slug + ":C1:" + id,
			Title: "#general — " + who + ": " + text, Summary: who + " wrote in #general on the " + slug + " Slack:\n" + text, At: at, Audience: "group",
			Conversation: bus.Conversation{Channel: "slack", ID: slug + "/C1", Person: strings.ToLower(who)},
			Data: map[string]any{"workspace": slug, "channel": "C1", "channel_name": "general", "conversation": "channel",
				"user": strings.ToLower(who), "user_name": who, "ts": id, "thread_ts": "", "text": text, "said": text}}
		e = src.BusEvent("")
	}
	return mEvent{ID: e.ID, Kind: e.Kind, At: at, Payload: e.Payload, Meta: e.Meta}
}

// matterSet builds the set: 60 matters, each said on three channels of one
// company, and 60 look-alikes. Look-alike l is of matter l, of the kind l%3:
// the same person on another matter, another company with the same words,
// or the same object with another task.
func matterSet() (events []setEvent, labels []mLabel, mapping map[string]string) {
	base := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	mapping = map[string]string{}
	for _, c := range companies {
		acct := c.slug + "@example.com"
		for _, ref := range []string{work.AccountKey("whatsapp", c.slug), work.AccountKey("gchat", acct), work.AccountKey("gmail", acct), work.AccountKey("slack", c.slug)} {
			mapping[ref] = c.slug
		}
	}
	n := 0
	add := func(channel string, company int, who, text string, at time.Time, matter int) string {
		n++
		e := message(fmt.Sprintf("x%03d", n), channel, company, who, text, at)
		events = append(events, setEvent{ev: e, channel: channel, text: text, matter: matter})
		return e.ID
	}
	ids := make([][]string, 60)
	for m := range 60 {
		s, obj := situations[m/3], situations[m/3].objects[m%3]
		company, opener := m%len(companies), (m/len(companies))%3
		say := func(t string) string { return strings.ReplaceAll(t, "{o}", obj) }
		rot := m % 4
		ch := []string{allChannels[rot], allChannels[(rot+1)%4], allChannels[(rot+2)%4]}
		start := base.Add(time.Duration(m) * 47 * time.Minute)
		people := companies[company].people
		ids[m] = append(ids[m], add(ch[0], company, people[opener], say(s.open), start, m))
		ids[m] = append(ids[m], add(ch[1], company, people[(opener+1)%3], say(s.follow), start.Add(95*time.Minute), m))
		ids[m] = append(ids[m], add(ch[2], company, people[opener], say(s.close), start.Add(5*time.Hour), m))

		switch m % 3 {
		case 0: // the same person, in the same place, on another matter
			other := situations[(m/3+7)%len(situations)]
			add(ch[0], company, people[opener], strings.ReplaceAll(other.open, "{o}", other.objects[(m+1)%3]), start.Add(40*time.Minute), -1)
		case 1: // another company, the same words
			oc := (company + 1) % len(companies)
			add(ch[1], oc, companies[oc].people[opener], say(s.open), start.Add(60*time.Minute), -1)
		case 2: // the same object, another task
			add(ch[2], company, people[(opener+2)%3], say(otherTasks[m%len(otherTasks)]), start.Add(2*time.Hour), -1)
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].ev.At.Before(events[j].ev.At) })
	for _, e := range events {
		l := mLabel{Event: e.ev.ID, Same: []string{}}
		if e.matter >= 0 {
			for _, id := range ids[e.matter] {
				if id == e.ev.ID {
					break
				}
				l.Same = append(l.Same, id)
			}
		}
		labels = append(labels, l)
	}
	return events, labels, mapping
}

func encodeSet() (events, labels, mapping []byte) {
	evs, ls, mp := matterSet()
	var eb, lb bytes.Buffer
	for _, e := range evs {
		_ = json.NewEncoder(&eb).Encode(e.ev)
	}
	for _, l := range ls {
		_ = json.NewEncoder(&lb).Encode(l)
	}
	mb, _ := json.MarshalIndent(mp, "", "  ")
	return eb.Bytes(), lb.Bytes(), append(mb, '\n')
}

// The files are what the generator writes, and the set is what it says.
func TestMattersFile(t *testing.T) {
	e, l, m := encodeSet()
	files := map[string][]byte{mattersEvents: e, mattersLabels: l, mattersCompanies: m}
	for path, want := range files {
		if *update {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%s is not what the generator writes (%v); run with -update", path, err)
		}
	}

	events, labels, _ := matterSet()
	digits := regexp.MustCompile(`[0-9]`)
	channels := map[int]map[string]bool{}
	alike, refs := 0, map[string]string{}
	want := map[string]string{"wa": "WhatsApp", "gc": "Google Chat", "mail": "mail", "slack": "Slack"}
	for i, se := range events {
		ev, skip := workroute.FromBus(bus.Event{ID: se.ev.ID, Kind: se.ev.Kind, Timestamp: se.ev.At, Payload: se.ev.Payload, Meta: se.ev.Meta})
		if skip != "" {
			t.Fatalf("%s is not routed: %s", se.ev.ID, skip)
		}
		if k := workroute.KindOf(ev); k != want[se.channel] {
			t.Errorf("%s is read as %s, want %s", se.ev.ID, k, want[se.channel])
		}
		for _, r := range ev.Refs { // a mail's own thread is one, shared with nothing
			if refs[r.Key] != "" {
				t.Errorf("%s and %s share a fact to join by: %s", refs[r.Key], se.ev.ID, r.Key)
			}
			refs[r.Key] = se.ev.ID
		}
		if digits.MatchString(se.text) {
			t.Errorf("%s carries a number: %q", se.ev.ID, se.text)
		}
		if lacks := workroute.Lacks(allRules(), bus.Event{ID: se.ev.ID, Kind: se.ev.Kind, Payload: se.ev.Payload}); len(lacks) > 0 {
			t.Errorf("%s lacks %v", se.ev.ID, lacks)
		}
		if se.matter < 0 {
			alike++
			if len(labels[i].Same) > 0 {
				t.Errorf("look-alike %s is labelled as continuing", se.ev.ID)
			}
			continue
		}
		if channels[se.matter] == nil {
			channels[se.matter] = map[string]bool{}
		}
		channels[se.matter][se.channel] = true
	}
	if len(channels) != 60 || alike != 60 {
		t.Fatalf("%d matters and %d look-alikes, want 60 and 60", len(channels), alike)
	}
	for m, chs := range channels {
		if len(chs) < 3 {
			t.Errorf("matter %d is on %d channels", m, len(chs))
		}
	}
}

func allRules() workroute.Policy {
	p := workroute.Tuned
	p.Context, p.ChatText, p.QuoteIDFact, p.Sticky, p.NoAskSystem, p.Shortlist = true, true, true, 30*time.Minute, true, 6
	return p
}

// The set runs through routecuts with every rule on, and the figures come by
// channel, by rule and for the other chat. Nothing is paid for: no model.
func TestMattersRun(t *testing.T) {
	o := options{events: mattersEvents, labels: mattersLabels, companies: mattersCompanies, policy: allRules()}
	var out bytes.Buffer
	if err := run(t.Context(), o, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out.String(), "\n") {
		// Every matter is said on three channels, so each of its 120 later
		// messages has its related ones only in another chat.
		if strings.HasPrefix(l, "another chat") && !strings.Contains(l, "missed  120 of  120") {
			t.Errorf("the other chat: %q", l)
		}
	}
	for _, s := range []string{"By channel:", "WhatsApp ", "Google Chat ", "Slack ", "mail ", "By the rule that placed them:", "new ",
		"The related message is only in another chat:", "missed  120 of  120"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("no %q in\n%s", s, out.String())
		}
	}
}

func TestRuleFlags(t *testing.T) {
	fs := flag.NewFlagSet("routecuts", flag.ContinueOnError)
	p := workroute.Tuned
	ruleFlags(fs, &p)
	if !reflect.DeepEqual(p, workroute.Tuned) {
		t.Fatalf("without flags the rules are %+v, want Tuned", p)
	}
	if err := fs.Parse([]string{"-context", "-chat-text", "-quote-fact", "-sticky", "30m", "-no-ask-system", "-candidates", "6", "-unsure", "-old"}); err != nil {
		t.Fatal(err)
	}
	want := allRules()
	want.Unsure, want.UnsureNew, want.UnsureWithin, want.StickyUnsureWords, want.OldAfter = true, workroute.UnsureNew, workroute.UnsureWithin, workroute.StickyUnsureWords, workroute.OldAfter
	if !reflect.DeepEqual(p, want) {
		t.Errorf("the flags give %+v, want %+v", p, want)
	}
}

// A rule that depends on a field fails loudly when events lack it.
func TestARuleFailsWithoutItsField(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	wa := message("u1", "wa", 0, "Asha", "the lift is stuck", at)
	delete(wa.Payload, bus.PayloadSenderVerified)
	gc := message("u2", "gc", 0, "Bruno", "", at.Add(time.Minute))
	delete(gc.Payload["data"].(map[string]any), "text")
	loose := message("u3", "gc", 0, "Chidi", "the lift again", at.Add(2*time.Minute))
	delete(loose.Payload, "conversation")
	for k := range loose.Payload {
		if strings.HasPrefix(k, "conversation") {
			delete(loose.Payload, k)
		}
	}
	for _, c := range []struct {
		e     mEvent
		set   func(*workroute.Policy)
		field string
	}{
		{wa, func(p *workroute.Policy) { p.Sticky = 30 * time.Minute }, bus.PayloadSenderVerified},
		{gc, func(p *workroute.Policy) { p.ChatText = true }, "text"},
		{loose, func(p *workroute.Policy) { p.Context = true }, "chat id"},
	} {
		var b bytes.Buffer
		_ = json.NewEncoder(&b).Encode(c.e)
		o := options{events: filepath.Join(dir, "e"), labels: filepath.Join(dir, "l"), policy: workroute.Tuned}
		_ = os.WriteFile(o.events, b.Bytes(), 0o600)
		_ = os.WriteFile(o.labels, nil, 0o600)
		if err := run(t.Context(), o, nil, &bytes.Buffer{}); err != nil {
			t.Fatalf("with the rule off, %s stops the run: %v", c.field, err)
		}
		c.set(&o.policy)
		err := run(t.Context(), o, nil, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "lack "+c.field) {
			t.Errorf("an event without %s: %v", c.field, err)
		}
	}
}

// How often the place kept for an old matter is used on the made-up set.
func TestMattersOldPlace(t *testing.T) {
	p := allRules()
	p.OldAfter = workroute.OldAfter
	o := options{events: mattersEvents, labels: mattersLabels, companies: mattersCompanies, policy: p}
	var out bytes.Buffer
	if err := run(t.Context(), o, nil, &out); err != nil {
		t.Fatal(err)
	}
	// Without a model nothing joins, so every item has one message: the
	// place is used 9 times, and never for the matter's own item.
	if !strings.Contains(out.String(), "a place kept for an old matter: 9 times, 0 of them for an item of the label") {
		t.Errorf("the old place on the made-up set:\n%s", out.String())
	}
}
