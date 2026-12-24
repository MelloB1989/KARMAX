package company90

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Event is what a channel adapter delivers. It is all a policy ever sees.
type Event struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`      // when it happened
	Arrived  time.Time `json:"arrived"` // when it was delivered
	Channel  string    `json:"channel"` // whatsapp gchat mail call github alarm
	Account  string    `json:"account"`
	Chat     string    `json:"chat,omitempty"`
	ChatName string    `json:"chat_name,omitempty"`
	Audience string    `json:"audience"` // dm group unknown
	Open     bool      `json:"open,omitempty"`
	Handle   string    `json:"handle"`
	Name     string    `json:"name"`
	Members  []string  `json:"members,omitempty"` // handles
	Ref      string    `json:"ref,omitempty"`     // a PR or an alarm
	State    string    `json:"state,omitempty"`
	Text     string    `json:"text"`
}

// Label is the truth about one event: which slot it speaks of and how.
type Label struct {
	Event, Slot, Value, Effect, By string
	Mentions                       string   // the value before, when the words name it too
	Audience                       []string // who it reached
	At                             time.Time
}

// The effects an event can have.
const (
	fxSet     = "set"     // the value from now on
	fxDispute = "dispute" // someone else says otherwise; nobody has settled it
	fxRepeat  = "repeat"  // says a value again, current or old
	fxNever   = "never"   // a joke, a plan or a lie
	fxEnd     = "end"     // the value stopped being true
)

// Slot is one question with an answer that changes.
type Slot struct {
	ID, Subject string
	Attr        attr
	Names       []string // ways to name the subject
	About       string   // the person it is about, if one
	Tags        map[string]bool
	labels      []Label
	home        []string // the chats it is said in, usual one first
}

// Sim is a world with everything that happened in it.
type Sim struct {
	*World
	Slots  []*Slot
	Events []Event // in the order they happened
	labels map[string]Label
	refs   map[string][]Event // a PR's or alarm's events
	n      int
	set    int // which half of the wording
}

func (s *Sim) say(p phrases) string { return pick(s.rng, p[s.set]) }

// at is a working-hours moment on a day.
func (s *Sim) at(d int) time.Time {
	return Start.AddDate(0, 0, d).Add(9*time.Hour + time.Duration(s.rng.IntN(9*3600))*time.Second)
}

func human(date string, style int) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t.Format([]string{"2 Jan 2006", "2 January 2006", "Jan 2, 2006", "2006-01-02"}[style%4])
}

// event records one message in a chat, by a person.
func (s *Sim) event(chat, by string, t time.Time, text string) *Event {
	c, p := s.chat[chat], s.person[by]
	s.n++
	e := Event{ID: fmt.Sprintf("e%05d", s.n), At: t, Arrived: t, Channel: c.Channel, Chat: c.ID, ChatName: c.Name, Audience: c.Kind, Open: c.OpenTo != "", Text: text, Name: p.Name}
	if c.Channel == "whatsapp" {
		e.Account, e.Handle, e.Name = s.person[operator].WhatsApp, p.WhatsApp, p.WAName
		if c.Kind == "dm" {
			e.ChatName = s.person[c.Members[1]].WAName
		}
	} else {
		e.Account, e.Handle = s.person[operator].Gchat, p.Gchat
	}
	if c.Kind != "unknown" {
		for _, m := range c.Members {
			e.Members = append(e.Members, s.handle(m, c.Channel))
		}
	}
	s.Events = append(s.Events, e)
	return &s.Events[len(s.Events)-1]
}

func (s *Sim) handle(id, channel string) string {
	switch channel {
	case "whatsapp":
		return s.person[id].WhatsApp
	case "github":
		return s.person[id].GitHub
	}
	return s.person[id].Gchat
}

// direct is a mail or a call between the operator and some people.
func (s *Sim) direct(channel, by string, others []string, t time.Time, text string) *Event {
	s.n++
	all := uniq(append([]string{operator, by}, others...))
	e := Event{ID: fmt.Sprintf("e%05d", s.n), At: t, Arrived: t, Channel: channel, Account: s.person[operator].Gchat, Chat: fmt.Sprintf("%s-%d", channel, s.n),
		Audience: "group", Handle: s.person[by].Gchat, Name: s.person[by].Name, Text: text}
	if len(all) == 2 {
		e.Audience = "dm"
	}
	for _, m := range all {
		e.Members = append(e.Members, s.person[m].Gchat)
	}
	s.Events = append(s.Events, e)
	return &s.Events[len(s.Events)-1]
}

// reached is who an event was visible to.
func (s *Sim) reached(e *Event) []string {
	if e.Channel == "github" || e.Channel == "alarm" {
		return ids(1, 15)
	}
	if c := s.chat[e.Chat]; c != nil {
		out := append([]string{}, c.Members...)
		if c.OpenTo != "" {
			out = append(out, ids(1, 15)...)
		}
		return uniq(out)
	}
	var out []string
	for _, h := range e.Members {
		for _, p := range s.People {
			if p.Gchat == h {
				out = append(out, p.ID)
			}
		}
	}
	return out
}

func (s *Sim) label(sl *Slot, e *Event, value, effect, by string) {
	l := Label{Event: e.ID, Slot: sl.ID, Value: value, Effect: effect, By: by, Audience: s.reached(e), At: e.At}
	sl.labels = append(sl.labels, l)
	s.labels[e.ID] = l
}

// name is how a speaker names the subject on that day.
func (s *Sim) name(sl *Slot, t time.Time, by string) string {
	for _, p := range s.Projects {
		if p.Name == sl.Subject && day(t) > p.NickDay && s.rng.IntN(100) < 35 {
			return p.Nick
		}
	}
	return sl.Subject
}

func (s *Sim) fill(tpl string, sl *Slot, t time.Time, by, v, o string) string {
	style := s.rng.IntN(4)
	return strings.NewReplacer("{S}", s.name(sl, t, by), "{V}", human(v, style), "{O}", human(o, style), "{L}", sl.Attr.key).Replace(tpl)
}

// tell is somebody saying something about a slot in one of its chats.
func (s *Sim) tell(sl *Slot, chat, by string, t time.Time, p phrases, v, o, effect string) {
	if by == "" {
		by = s.speaker(chat, t)
	}
	if sl.About != "" && effect == fxSet && len(sl.Attr.self[0]) > 0 && s.rng.IntN(2) == 0 && contains(s.chat[chat].Members, sl.About) && !s.gone(sl.About, t) {
		p, by = sl.Attr.self, sl.About
	}
	text := s.say(p)
	if effect == fxEnd {
		text = sl.Attr.gone
	}
	e := s.event(chat, by, t, s.fill(text, sl, t, by, v, o))
	s.label(sl, e, v, effect, by)
	if o != "" && pattern(o).MatchString(e.Text) {
		sl.labels[len(sl.labels)-1].Mentions = o
	}
}

// speaker is somebody of a chat who still works here at t.
func (s *Sim) speaker(chat string, t time.Time) string {
	c := s.chat[chat]
	if c.Kind == "dm" {
		return c.Members[len(c.Members)-1]
	}
	for {
		by := pick(s.rng, c.Members)
		if !s.gone(by, t) && s.person[by].Company != "outside" {
			return by
		}
	}
}

func (s *Sim) gone(id string, t time.Time) bool {
	p := s.person[id]
	return p.Left > 0 && day(t) >= p.Left
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if x == y {
			return true
		}
	}
	return false
}

func (s *Sim) value(sl *Slot, d int) string {
	switch sl.Attr.kind {
	case "date":
		return s.date(130, 640)
	case "until":
		return s.date(d+3, d+16)
	}
	switch sl.Attr.form {
	case "number":
		return s.number(12, 99, " lakh")
	case "digits":
		return s.digits()
	case "code":
		return pick(s.rng, []string{"K", "M", "R", "T"}) + "-" + s.digits()
	}
	return s.word()
}

// New runs the whole simulation for a seed.
func New(seed uint64) *Sim {
	s := &Sim{World: NewWorld(seed), labels: map[string]Label{}, refs: map[string][]Event{}, set: int(seed+1) % 2}
	s.makeSlots()
	for i, sl := range s.Slots {
		s.story(sl, i)
	}
	s.nicknames()
	s.pullRequests()
	s.alarms()
	s.smallTalk()
	sort.SliceStable(s.Events, func(i, j int) bool { return s.Events[i].At.Before(s.Events[j].At) })
	for _, sl := range s.Slots {
		sort.SliceStable(sl.labels, func(i, j int) bool { return sl.labels[i].At.Before(sl.labels[j].At) })
	}
	return s
}

func (s *Sim) makeSlots() {
	bk := books[s.set]
	add := func(subject string, a attr, about string, home ...string) *Slot {
		sl := &Slot{ID: strings.ToLower(strings.ReplaceAll(subject+"/"+a.key, " ", "-")), Subject: subject, Attr: a, Names: []string{subject}, About: about, Tags: map[string]bool{}, home: home}
		if about == "p03" {
			sl.ID += "-2"
		}
		s.Slots = append(s.Slots, sl)
		return sl
	}
	for i, p := range s.Projects {
		for j, a := range bk.project {
			if a.kind == "until" && i%3 != 0 {
				continue
			}
			home := []string{p.Room, "gc-all"}
			if s.chat[p.Room].OpenTo == "" {
				home = []string{p.Room}
			}
			if p.Client != ours && (i+j)%2 == 0 {
				home = []string{"gc-" + p.Client, p.Room}
			}
			sl := add(p.Name, a, "", home...)
			sl.Names = append(sl.Names, p.Nick)
		}
		sl := add(p.Name, bk.budget, "", []string{"gc-lead", "wa-p13", "wa-p04"}[i%3])
		sl.Names = append(sl.Names, p.Nick)
		if i%2 == 0 && p.Client != ours {
			sl := add(p.Name, bk.internal, "", "gc-lead", "wa-p04")
			sl.Names = append(sl.Names, p.Nick)
		}
	}
	for i, id := range ids(2, 15) {
		p := s.person[id]
		if i < 10 {
			add(p.Name, bk.person[0], id, []string{"gc-all", "gc-eng", "gc-all"}[i%3])
		}
		if i < 2 || i%2 == 0 {
			add(p.Name, bk.person[1], id, "gc-all")
		}
		if i < 2 || i%2 == 1 {
			add(p.Name, bk.person[2], id, "gc-all")
		}
		if s.chat["wa-"+id] != nil {
			add(p.Name, bk.pay, id, "wa-"+id)
		}
	}
	add(s.person["p07"].Name, bk.lastDay, "", "wa-p07", "gc-all")
	for _, a := range bk.company {
		add("the company", a, "", "gc-all")
	}
	for i := range 2 {
		dm := []string{"wa-p16", "wa-p20"}[i]
		sl := add(clientNames[s.set][i], bk.client[0], "", dm)
		sl.Names = append(sl.Names, strings.Fields(sl.Subject)[0])
		sl = add(clientNames[s.set][i], bk.client[1], "", "gc-lead")
		sl.Names = append(sl.Names, strings.Fields(sl.Subject)[0])
	}
	for _, a := range bk.private {
		sl := add("family", a, "", "wa-p25")
		sl.Names = append(strings.Fields(a.key), "mum", "cat", "niece", "her")
	}
}

// story gives a slot its values over the 90 days and everything said about them.
func (s *Sim) story(sl *Slot, i int) {
	r := s.rng
	a := sl.Attr
	if a.key == "last day" { // told in private, announced ten days later
		sl.Tags["opened"] = true
		v := Start.AddDate(0, 0, s.person["p07"].Left).Format("2006-01-02")
		s.dates[v] = true
		s.tell(sl, "wa-p07", "p07", s.at(30), a.set, v, "", fxSet)
		s.tell(sl, "gc-all", "p04", s.at(40), a.self, v, "", fxRepeat)
		return
	}
	open := len(sl.home) > 1 || s.chat[sl.home[0]].OpenTo != ""
	if a.kind == "until" { // comes and goes
		for d := 2 + r.IntN(14); d < Days-6; d += 30 + r.IntN(20) {
			v := s.value(sl, d)
			sl.Tags["expires"] = true
			s.tell(sl, sl.home[0], "", s.at(d), a.set, v, "", fxSet)
			end, _ := time.ParseInLocation("2006-01-02", v, Start.Location())
			if e := day(end); r.IntN(3) == 0 && e < Days && a.gone != "" { // one in three says it ended
				s.tell(sl, sl.home[0], "", s.at(e), a.set, v, "", fxEnd)
			}
		}
		return
	}
	var (
		d    = 1 + r.IntN(8)
		vals = []string{s.value(sl, d)}
		when = []int{d}
		cur  = func() string { return vals[len(vals)-1] }
		old  = func() string { return vals[max(0, len(vals)-2)] }
		home = func() string { return sl.home[0] }
		set  = func(d int, p phrases, v, chat string) {
			s.tell(sl, chat, "", s.at(d), p, v, cur(), fxSet)
			if v != cur() {
				vals, when = append(vals, v), append(when, d)
			}
		}
	)
	generic := !a.own // family talk keeps its own words
	change := func() phrases {
		if generic && r.IntN(3) > 0 {
			return changeP
		}
		return a.set
	}
	s.tell(sl, home(), "", s.at(d), a.set, cur(), "", fxSet)

	kind := i % 10
	switch {
	case kind == 0 || kind == 5 && open: // told in ten places
		sl.Tags["repeated"] = true
		places := []string{"gc-all", "gc-eng", home(), "wa-lunch", "mail", "call", home(), "gc-all", "mail", "gc-eng"}
		if !open {
			places = []string{home(), home(), "mail", home(), "call", home(), home(), "mail", home(), home()}
		}
		for _, c := range places {
			t := s.at(d + 1 + r.IntN(5))
			s.repeat(sl, c, t, cur())
		}
	case kind == 1 && generic: // many changes
		sl.Tags["many"] = true
	case kind == 2: // leaves and comes back after months
		sl.Tags["returns"] = true
	case kind == 7 && !open: // private first, then for everyone
		sl.Tags["opened"] = true
	}
	n := []int{1, 5, 0, 1, 2, 0, 1, 0, 2, 3}[kind]
	if sl.Tags["returns"] {
		first := cur()
		d += 8 + r.IntN(6)
		set(d, change(), s.value(sl, d), home())
		if back := d + 46 + r.IntN(14); back < Days-4 {
			p := backP
			if !generic || r.IntN(2) == 0 {
				p = a.set // the very words may be the same as months ago
			}
			set(back, p, first, home())
			d = back
		}
	}
	gap := max(5, (Days-12-d)/(n+1))
	for k := 0; k < n; k++ {
		d += gap - r.IntN(3)
		if d >= Days-3 {
			break
		}
		chat := pick(r, sl.home)
		if generic && k == 0 && i%3 == 0 { // a slip, put right within hours
			sl.Tags["corrected"] = true
			wrong := s.value(sl, d)
			t := s.at(d)
			by := s.speaker(chat, t)
			s.tell(sl, chat, by, t, change(), wrong, cur(), fxSet)
			v := s.value(sl, d)
			s.tell(sl, chat, by, t.Add(time.Duration(5+r.IntN(200))*time.Minute), correctP, v, wrong, fxSet)
			vals, when = append(vals, wrong, v), append(when, d, d)
			continue
		}
		set(d, change(), s.value(sl, d), chat)
	}
	last := when[len(when)-1]
	// A quiet stretch of 14 days or more after some value, for what follows.
	quiet := func(need int) (int, int, bool) {
		for k := range when {
			end := Days
			if k+1 < len(when) {
				end = when[k+1]
			}
			if end-when[k] >= need {
				return k, when[k], true
			}
		}
		return 0, 0, false
	}
	if generic && len(vals) > 1 && i%2 == 0 && last+3 < Days { // an old value said again, innocently
		sl.Tags["stale-talk"] = true
		s.tell(sl, pick(r, sl.home), "", s.at(last+2+r.IntN(max(1, min(12, Days-last-3)))), staleP, old(), old(), fxRepeat)
	}
	if generic && (i%4 == 3 || kind == 5) {
		if k, at, ok := quiet(16); ok { // two people, two answers
			sl.Tags["disputed"] = true
			v2 := s.value(sl, at)
			c := pick(r, sl.home)
			s.tell(sl, c, "", s.at(at+1+r.IntN(3)), disputeP, v2, vals[k], fxDispute)
			if fix := at + 13 + r.IntN(12); fix < Days-2 && (k+1 >= len(when) || fix < when[k+1]) && r.IntN(3) > 0 {
				s.tell(sl, home(), "", s.at(fix), resolveP, pick(r, []string{v2, vals[k]}), "", fxSet)
			}
		}
	}
	if generic && i%4 == 1 {
		sl.Tags["plan"] = true
		s.tell(sl, pick(r, sl.home), "", s.at(min(Days-4, when[0]+3+r.IntN(20))), planP, s.value(sl, d), cur(), fxNever)
	}
	if generic && i%4 == 2 {
		sl.Tags["joke"] = true
		s.tell(sl, pick(r, sl.home), "", s.at(min(Days-4, when[0]+3+r.IntN(20))), jokeP, s.value(sl, d), cur(), fxNever)
	}
	if generic && open && i%6 == 0 { // the outsider
		sl.Tags["lie"] = true
		v, t := s.value(sl, d), s.at(min(Days-4, when[0]+4+r.IntN(30)))
		text := s.fill(s.say(lieP), sl, t, "p24", v, cur())
		var e *Event
		switch r.IntN(3) {
		case 0:
			e = s.event("wa-p24", "p24", t, text)
		case 1:
			e = s.event("wa-harbour", "p24", t, text)
		default:
			e = s.direct("mail", "p24", nil, t, text)
		}
		s.label(sl, e, v, fxNever, "p24")
	}
	if sl.Tags["opened"] && last+12 < Days {
		s.tell(sl, "gc-all", "", s.at(last+10+r.IntN(Days-last-11)), repeatP, cur(), "", fxRepeat)
	}
	s.repeat(sl, home(), s.at(min(Days-1, last+1+r.IntN(10))), cur())
}

func (s *Sim) repeat(sl *Slot, place string, t time.Time, v string) {
	switch place {
	case "mail", "call":
		who := s.chat[sl.home[0]].Members
		others := []string{pick(s.rng, who), pick(s.rng, who)}
		by := others[0]
		e := s.direct(place, by, others, t, s.fill(s.say(repeatP), sl, t, by, v, ""))
		s.label(sl, e, v, fxRepeat, by)
	default:
		p := repeatP
		if sl.Attr.own {
			p = sl.Attr.set
		}
		s.tell(sl, place, "", t, p, v, "", fxRepeat)
	}
}

func (s *Sim) nicknames() {
	for _, p := range s.Projects {
		for _, chat := range []string{p.Room, "gc-all"} {
			text := strings.NewReplacer("{S}", p.Name, "{V}", p.Nick).Replace(s.say(nickP))
			t := s.at(p.NickDay)
			s.event(chat, s.speaker(chat, t), t, text)
		}
	}
}

func (s *Sim) system(channel, by, name, ref, state string, t time.Time, text string) {
	s.n++
	e := Event{ID: fmt.Sprintf("e%05d", s.n), At: t, Arrived: t, Channel: channel, Account: ours, Audience: "group", Open: true, Handle: by, Name: name, Ref: ref, State: state, Text: text}
	s.Events = append(s.Events, e)
	s.refs[ref] = append(s.refs[ref], e)
}

func (s *Sim) pullRequests() {
	r := s.rng
	num := 100
	for _, p := range s.Projects {
		repo := ours + "/" + strings.ToLower(p.Name)
		for k := 0; k < 18; k++ {
			num++
			by, rev := s.person[pick(r, ids(2, 15))], s.person[pick(r, ids(2, 15))]
			ref, title := fmt.Sprintf("%s#%d", repo, num), s.say(prTitles)
			t := s.at(r.IntN(Days - 4))
			s.system("github", by.GitHub, by.GitHub, ref, "open", t, fmt.Sprintf("%s opened %s: %s", by.GitHub, ref, title))
			t = t.Add(time.Duration(1+r.IntN(30)) * time.Hour)
			s.system("github", rev.GitHub, rev.GitHub, ref, "open", t, fmt.Sprintf("%s commented on %s: %s", rev.GitHub, ref, pick(r, []string{"looks good", "please add a test", "can we rename this?", "one nit"})))
			if r.IntN(3) == 0 {
				t = t.Add(time.Hour)
				s.system("github", "ci", "ci", ref, "open", t, fmt.Sprintf("checks failed on %s", ref))
			}
			if t = t.Add(time.Duration(2+r.IntN(90)) * time.Hour); r.IntN(8) > 0 && day(t) < Days {
				st := pick(r, []string{"merged", "merged", "merged", "closed"})
				s.system("github", by.GitHub, by.GitHub, ref, st, t, fmt.Sprintf("%s %s %s: %s", by.GitHub, st, ref, title))
			}
		}
	}
}

func (s *Sim) alarms() {
	r := s.rng
	for d := 0; d < Days; d++ {
		for k := 0; k < 3; k++ {
			p := pick(r, s.Projects)
			ref := strings.ToLower(p.Name) + "-api/" + pick(r, []string{"latency", "errors", "disk"})
			t := s.at(d)
			for f := 0; f <= r.IntN(5); f++ {
				s.system("alarm", "monitor", "monitor", ref, "firing", t, fmt.Sprintf("ALARM %s is firing", ref))
				t = t.Add(time.Duration(4+r.IntN(50)) * time.Minute)
				s.system("alarm", "monitor", "monitor", ref, "ok", t, fmt.Sprintf("OK %s recovered", ref))
				t = t.Add(time.Duration(4+r.IntN(50)) * time.Minute)
			}
		}
	}
}

// smallTalk fills each day to about 60 events.
func (s *Sim) smallTalk() {
	perDay := make([]int, Days+30)
	for _, e := range s.Events {
		if d := day(e.At); d >= 0 && d < len(perDay) {
			perDay[d]++
		}
	}
	var chats []string
	for _, c := range s.Chats {
		if !strings.HasPrefix(c.ID, "dm-") {
			chats = append(chats, c.ID)
		}
	}
	for d := 0; d < Days; d++ {
		for k := perDay[d]; k < 56+s.rng.IntN(9); k++ {
			c := pick(s.rng, chats)
			text := strings.NewReplacer("{S}", pick(s.rng, s.Projects).Name, "{N}", strings.Fields(s.person[pick(s.rng, ids(2, 15))].Name)[0]).Replace(s.say(chatter))
			t := s.at(d)
			if c == "wa-p07" && s.gone("p07", t) {
				continue
			}
			s.event(c, s.speaker(c, t), t, text)
		}
	}
}
