// Package company90 simulates a made-up company for 90 days and measures what
// a way of keeping memory would put in front of whoever asks.
//
// Everything is seeded: the same seed gives the same people, events, truth and
// questions. Policies see only what a channel adapter delivers (Event), never
// the truth (Label).
package company90

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"time"
)

// Days is how long the simulation runs.
const Days = 90

// Start is midnight of day 0.
var Start = time.Date(2026, 6, 1, 0, 0, 0, 0, time.FixedZone("IST", 19800))

func day(t time.Time) int { return int(t.Sub(Start).Hours() / 24) }

// Person is one of the 25.
type Person struct {
	ID, Name, Company string
	Gchat, WhatsApp   string // handles; mail is the Gchat address
	WAName            string // the name WhatsApp shows
	GitHub            string
	Left              int // the day they left, 0 for never
}

// Chat is a conversation as it really is.
type Chat struct {
	ID, Channel, Name string
	Kind              string // dm, group, unknown
	Members           []string
	OpenTo            string // a company whose people can all read it
	Mapped            string // the boundary the operator gave it; "" is unmapped
}

// Project has a nickname people start to use on day NickDay.
type Project struct {
	Name, Nick, Client, Room string
	NickDay                  int
}

// World is the cast and the places.
type World struct {
	Seed     uint64
	People   []*Person
	Chats    []*Chat
	Projects []*Project
	person   map[string]*Person
	chat     map[string]*Chat
	rng      *rand.Rand
	words    map[string]bool
	dates    map[string]bool
}

const (
	operator = "p01"
	ours     = "brindlewick"
)

var companies = []string{ours, "kestrel", "marlow"}

var firstNames = [][]string{
	{"Tara Venn", "Rohan Iyer", "Rohan Iyer", "Meera Joshi", "Dev Malhotra", "Isha Pillai", "Kabir Sethi", "Nila Thomas", "Omkar Rane", "Pooja Bhat", "Farid Khan", "Sana Qureshi", "Vikram Nair", "Leela Rao", "Arjun Das",
		"Grace Obi", "Henry Wolfe", "Ines Duarte", "Jonas Berg", "Klara Novak", "Liam Foster", "Mira Stone", "Noel Price", "Barry Quill", "Anya Venn"},
	{"Asha Mond", "Neel Verma", "Neel Verma", "Ritu Saxena", "Yash Kulkarni", "Zoya Mistry", "Imran Shaikh", "Gauri Hegde", "Hari Menon", "Jaya Pawar", "Kunal Dutta", "Lata Bose", "Manav Gill", "Usha Reddy", "Varun Shah",
		"Celia Frost", "Damon Reyes", "Elif Kaya", "Felix Brandt", "Olga Petrova", "Peter Lund", "Rosa Vidal", "Simon Hale", "Wes Tarrant", "Kiran Mond"},
}

var projectNames = [][][2]string{
	{{"Halyard", "the boat thing"}, {"Quillon", "Q-store"}, {"Tamarind", "the spice app"}, {"Ostler", "horsebox"},
		{"Bracken", "the fern site"}, {"Corvid", "bird app"}, {"Dunlin", "little wader"}, {"Eddystone", "the lighthouse"},
		{"Fennel", "green tool"}, {"Gantry", "the crane"}, {"Hollow", "owl den"}, {"Juniper", "gin bot"}},
	{{"Sextant", "the star thing"}, {"Larkspur", "blue flower"}, {"Cobalt", "the paint app"}, {"Thimble", "sewing kit"},
		{"Mistral", "the wind site"}, {"Puffin", "clown bird"}, {"Orrery", "planet toy"}, {"Kelpie", "the horse in the lake"},
		{"Sorrel", "red tool"}, {"Windlass", "the winch"}, {"Burrow", "rabbit hole"}, {"Saffron", "yellow bot"}},
}

var clientNames = [][2]string{{"Kestrel Foods", "Marlow Freight"}, {"Kestrel Foods", "Marlow Freight"}}

// NewWorld builds the cast for a seed. Odd seeds use the first set of names.
func NewWorld(seed uint64) *World {
	w := &World{Seed: seed, rng: rand.New(rand.NewPCG(seed, 90)), person: map[string]*Person{}, chat: map[string]*Chat{}, words: map[string]bool{}, dates: map[string]bool{}}
	set := int(seed+1) % 2
	for i, n := range firstNames[set] {
		p := &Person{ID: fmt.Sprintf("p%02d", i+1), Name: n, WAName: n}
		domain := map[bool]string{true: "brindlewick.example"}[i < 15]
		p.Company = ours
		switch {
		case i >= 24:
			p.Company, domain = "family", "home.example"
		case i == 23:
			p.Company, domain = "outside", "quickdeals.example"
		case i >= 19:
			p.Company, domain = "marlow", "marlow.example"
		case i >= 15:
			p.Company, domain = "kestrel", "kestrel.example"
		}
		user := strings.ToLower(strings.ReplaceAll(n, " ", "."))
		if i == 2 { // the second person of the same name
			user += "2"
		}
		p.Gchat = user + "@" + domain
		p.WhatsApp = fmt.Sprintf("9155500%04d@s.whatsapp.net", 1000+i*37)
		p.GitHub = strings.ReplaceAll(user, ".", "-")
		w.People = append(w.People, p)
		w.person[p.ID] = p
	}
	w.person["p05"].WAName, w.person["p05"].GitHub = strings.ToLower(strings.Fields(w.person["p05"].Name)[0])+" m", "dmx-42"
	w.person["p07"].Left = 45

	add := func(id, channel, name, kind, open, mapped string, members ...string) {
		c := &Chat{ID: id, Channel: channel, Name: name, Kind: kind, OpenTo: open, Mapped: mapped, Members: members}
		w.Chats = append(w.Chats, c)
		w.chat[id] = c
	}
	staff := ids(1, 15)
	add("gc-all", "gchat", "All hands", "group", ours, ours, staff...)
	add("gc-eng", "gchat", "Engineering", "group", ours, ours, "p01", "p02", "p04", "p05", "p06", "p07", "p09", "p12", "p15")
	add("gc-lead", "gchat", "Leads", "group", "", ours, "p01", "p04", "p13")
	add("gc-kestrel", "gchat", "Brindlewick x "+clientNames[set][0], "group", ours, "kestrel", append([]string{"p01", "p04", "p05"}, ids(16, 19)...)...)
	add("gc-marlow", "gchat", "Brindlewick x "+clientNames[set][1], "group", ours, "marlow", append([]string{"p01", "p13", "p14"}, ids(20, 23)...)...)
	for i, n := range projectNames[set] {
		client := ours
		if i < 4 {
			client = "kestrel"
		} else if i < 8 {
			client = "marlow"
		}
		team := []string{"p01"}
		for k := 0; k < 5; k++ {
			team = append(team, fmt.Sprintf("p%02d", 2+(i*3+k*2+k*k)%14))
		}
		open := ours
		if i%3 == 1 {
			open = "" // four rooms are closed to the rest of the company
		}
		p := &Project{Name: n[0], Nick: n[1], Client: client, Room: "gc-" + strings.ToLower(n[0]), NickDay: 3 + w.rng.IntN(20)}
		w.Projects = append(w.Projects, p)
		add(p.Room, "gchat", n[0]+" room", "group", open, ours, uniq(team)...)
	}
	for _, id := range []string{"p04", "p05", "p13", "p02", "p03", "p07", "p16", "p20", "p24", "p25"} {
		mapped := w.person[id].Company
		if mapped == "outside" {
			mapped = ""
		}
		if mapped == "family" {
			mapped = "private"
		}
		add("wa-"+id, "whatsapp", w.person[id].WAName, "dm", "", mapped, operator, id)
	}
	add("wa-lunch", "whatsapp", "Lunch gang", "group", "", ours, "p01", "p02", "p05", "p08", "p10", "p11")
	add("wa-harbour", "whatsapp", "Harbour event", "unknown", "", "", "p01", "p10", "p21", "p24")
	for _, p := range w.People { // a direct chat with KARMAX, where questions are asked
		if p.Company == ours || p.Company == "kestrel" || p.Company == "marlow" || p.Company == "outside" {
			m := p.Company
			if m == "outside" {
				m = ""
			}
			add("dm-"+p.ID, "gchat", p.Name, "dm", "", m, p.ID)
		}
	}
	return w
}

func ids(a, b int) (out []string) {
	for i := a; i <= b; i++ {
		out = append(out, fmt.Sprintf("p%02d", i))
	}
	return
}

func uniq(in []string) (out []string) {
	seen := map[string]bool{}
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return
}

func pick[T any](r *rand.Rand, xs []T) T { return xs[r.IntN(len(xs))] }

var syl = strings.Fields("bra vor kel tun mis zar pel dro fen gul hob jar lum nex oph qua rit sul tov wex yar zin cor dap")
var tail = strings.Fields("wick holm dale ford mere stead thorpe gate combe shaw")

// word is an invented word no other value contains.
func (w *World) word() string {
	for {
		s := pick(w.rng, syl) + pick(w.rng, syl) + pick(w.rng, tail)
		if !w.words[s] {
			w.words[s] = true
			return strings.ToUpper(s[:1]) + s[1:]
		}
	}
}

// date is a day in [from, to) counted from day 0 that no other value uses.
func (w *World) date(from, to int) string {
	for range 5000 {
		d := Start.AddDate(0, 0, from+w.rng.IntN(to-from)).Format("2006-01-02")
		if !w.dates[d] {
			w.dates[d] = true
			return d
		}
	}
	panic("out of dates")
}

func (w *World) number(lo, hi int, suffix string) string {
	for {
		s := fmt.Sprintf("%d.%d", lo+w.rng.IntN(hi-lo), 1+w.rng.IntN(9))
		if !w.words[s] {
			w.words[s] = true
			return s + suffix
		}
	}
}

func (w *World) digits() string {
	for {
		s := fmt.Sprint(3100 + w.rng.IntN(6800))
		if !w.words[s] {
			w.words[s] = true
			return s
		}
	}
}
