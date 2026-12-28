package memory

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/switches"
	"go.uber.org/zap"
)

// People's folders (KARMAX_MEMORY_PEOPLE_DIRS): everything memory holds about
// one person is filed under facts/people/<slug>/, one file a part:
//
//	profile.md      who they are: relation to the operator, companies, roles, names, handles
//	personality.md  how they are, how they talk, what they like and dislike
//	rules.md        the operator's standing rules for dealing with them
//	facts.md        other lasting facts
//	history.md      dated events worth keeping
//
// What ends goes to incidents/yyyy/mm/<slug>.md as before. A note mainly about
// a project, a decision or a reference stays where it is and is only linked to
// the person. The slug is the register's (store.GivePersonSlug), never made
// from a name nobody could be told by.

// PeopleDirsMode is how far notes are filed in people's folders.
type PeopleDirsMode int

const (
	// PeopleDirsOff files every note as before.
	PeopleDirsOff PeopleDirsMode = iota
	// PeopleDirsShadow files every note as before and logs where it would go.
	PeopleDirsShadow
	// PeopleDirsOn files a note about a person in their folder.
	PeopleDirsOn
)

// PeopleDirsFromEnv is KARMAX_MEMORY_PEOPLE_DIRS: shadow or on, anything else
// is off.
func PeopleDirsFromEnv() PeopleDirsMode {
	switch switches.Level("KARMAX_MEMORY_PEOPLE_DIRS") {
	case "shadow":
		return PeopleDirsShadow
	case "on":
		return PeopleDirsOn
	}
	return PeopleDirsOff
}

// The parts of a person's folder.
const (
	PartProfile     = "profile"
	PartPersonality = "personality"
	PartRules       = "rules"
	PartFacts       = "facts"
	PartHistory     = "history"
	PartDecisions   = "decisions"
)

// The kinds of a fact, as GitLoom names them (structured facts): an extractor
// gives one, and it picks the part of a person's folder.
const (
	KindProfile    = "profile"
	KindTrait      = "trait"
	KindPreference = "preference"
	KindRule       = "rule"
	KindFact       = "fact"
	KindState      = "state"
	KindDecision   = "decision"
	KindEvent      = "event"
)

// folderPart is the part a kind (or a part's own name) is filed in; anything
// else is facts.
func folderPart(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindProfile:
		return PartProfile
	case KindTrait, KindPreference, PartPersonality:
		return PartPersonality
	case KindRule, PartRules:
		return PartRules
	case KindDecision, PartDecisions:
		return PartDecisions
	case KindEvent, PartHistory:
		return PartHistory
	}
	return PartFacts
}

// PeopleDir is the folder of a person's notes.
func PeopleDir(slug string) string { return "facts/people/" + slug + "/" }

// PersonPath is the document of one part of a person's folder.
func PersonPath(slug, part string) string { return PeopleDir(slug) + folderPart(part) + ".md" }

// PersonOfPath is whose folder a path (or a section of one) is in, and which
// part: facts/people/<slug>/<part>.md, or a later part of a full one
// (<part>-part-2.md). A flat facts/people/<name>.md is no folder.
func PersonOfPath(path string) (slug, part string, ok bool) {
	file, _, _ := strings.Cut(path, "#")
	rest, ok := strings.CutPrefix(file, "facts/people/")
	if !ok {
		return "", "", false
	}
	slug, name, ok := strings.Cut(rest, "/")
	if !ok || slug == "" || strings.Contains(name, "/") {
		return "", "", false
	}
	if m := partRe.FindStringSubmatch(name); m != nil {
		name = m[1] + ".md"
	}
	switch part = strings.TrimSuffix(name, ".md"); part {
	case PartProfile, PartPersonality, PartRules, PartFacts, PartHistory, PartDecisions:
		return slug, part, true
	}
	return "", "", false
}

// Folder is a person who has a folder.
type Folder struct {
	Slug, Name string
	// Names are the other names they go by.
	Names     []string
	Companies []string
}

// Register is who has a folder. Every answer comes from the directory of
// people; none is guessed.
type Register interface {
	// Named is everybody a name is the full name or an alias of, by id.
	Named(name string) []string
	// Owner is whose a login is.
	Owner(channel, account, handle string) (string, bool)
	// Folder is a person's folder, given now if they have none yet and may: a
	// person with a name, and a handle or a full name, who is not the operator.
	Folder(id string) (Folder, bool)
	// Would is the folder Folder would answer with; it gives none.
	Would(id string) (Folder, bool)
	// BySlug is whose folder a slug is.
	BySlug(slug string) (Folder, bool)
	// Known is a person's folder if they have one; it gives none.
	Known(id string) (Folder, bool)
	// Names is every full name and alias, folded (store.AliasKey), with
	// everybody who goes by it, the operator too; nil when it cannot be read.
	Names() map[string][]string
	// Aliases is Names without the full names: only what somebody was given.
	Aliases() map[string][]string
	// Unresolved counts a name that is nobody's, and where its note went.
	Unresolved(name, path string, at time.Time)
}

// honorifics are words said with a name that are not part of it, in English
// and Hinglish: "Omar bhai", "Priya ji", "Raj sir". One place, small.
var honorifics = map[string]bool{
	"bhai": true, "bhaiya": true, "bhaia": true, "ji": true, "sir": true, "madam": true, "maam": true,
	"mam": true, "sahab": true, "saab": true, "sahib": true, "didi": true, "di": true, "anna": true,
	"bro": true, "da": true, "mr": true, "mrs": true, "ms": true, "dr": true, "uncle": true, "aunty": true,
	"auntie": true, "bhabhi": true, "chacha": true, "mama": true,
}

// bareName is a name without the honorifics said with it; a name that is
// nothing but honorifics stays as it is.
func bareName(key string) string {
	words := slices.DeleteFunc(strings.Fields(key), func(w string) bool { return honorifics[w] })
	if len(words) == 0 {
		return key
	}
	return strings.Join(words, " ")
}

// peopleDirs files notes in people's folders.
type peopleDirs struct {
	mode PeopleDirsMode
	reg  Register
	log  *zap.Logger
	now  func() time.Time
	// table keeps the names of the directory between two changes of it; nil
	// reads them each time.
	table *StoreSubjects
	// asBefore reads names as they were read before initials and ordinary words
	// were told apart: for the fact check's rows while the folders are not on.
	asBefore bool
	// rules has the operator's rules filed in a rules.md, which they alone read:
	// only with KARMAX_MEMORY_SCOPES=on. Without it whoever answers a person
	// finds the rules about them by searching, so they stay among the facts.
	rules bool
}

// known is the names of the directory by their words, and whose a name is.
func (p *peopleDirs) known() (nameIndex, func(string) []string) {
	if t, ok := p.reg.(*subjectTable); ok && p.asBefore {
		return t.before, t.Named
	}
	if p.table != nil {
		if t := p.table.names(); t != nil {
			return t.all, func(name string) []string { return peopleNamed(name, t.all.aliases, t.full[name]) }
		}
	}
	return indexOf(p.reg), p.reg.Named
}

// UsePeopleDirs files notes about a person in their folder. Not called, or
// PeopleDirsOff, or a nil register, is off.
func (f *ManagerFactory) UsePeopleDirs(mode PeopleDirsMode, reg Register) {
	f.each(func() {
		f.people = nil
		if mode != PeopleDirsOff && reg != nil {
			f.people = &peopleDirs{mode: mode, reg: reg, log: f.log, now: time.Now}
			if r, ok := reg.(StoreRegister); ok {
				f.people.table = &StoreSubjects{DB: r.DB, People: r}
				f.people = f.people.sharing(f.subjects)
			}
		}
		f.tellSubjects()
		f.tellRules()
	})
}

// tellRules tells the folders whether scopes are on. Call it under each.
func (f *ManagerFactory) tellRules() {
	if on := f.scopes == ScopesOn; f.people != nil && f.people.rules != on {
		with := *f.people
		with.rules = on
		f.people = &with
	}
}

// tellSubjects tells the fact check's register whether the folders are on, so
// that its rows stay as they were while they are not. Call it under each.
func (f *ManagerFactory) tellSubjects() {
	if s, ok := f.subjects.(*StoreSubjects); ok && s != nil {
		s.folders.Store(f.people != nil && f.people.mode == PeopleDirsOn)
	}
}

// sharing is p with the table of the fact check's register, which knows every
// name of the operator, so that both read a name alike.
func (p *peopleDirs) sharing(reg SubjectRegister) *peopleDirs {
	s, ok := reg.(*StoreSubjects)
	if p == nil || p.table == nil || !ok || s == nil {
		return p
	}
	with := *p
	with.table = s
	return &with
}

// subjects is the table names are looked up in, nil when there is none.
func (p *peopleDirs) subjects() *subjectTable {
	if t, ok := p.reg.(*subjectTable); ok {
		return t
	}
	if p.table != nil {
		return p.table.names()
	}
	return nil
}

func (m *Manager) peopleDirs() *peopleDirs {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.people
}

// folder is a person's folder: in shadow only worked out, never given.
func (p *peopleDirs) folder(id string) (Folder, bool) {
	if p.mode == PeopleDirsOn {
		return p.reg.Folder(id)
	}
	return p.reg.Would(id)
}

var (
	digitsRe = regexp.MustCompile(`\d[\d-]*\d`)
	dayRe    = regexp.MustCompile(`(?:19|20)\d\d-(?:0[1-9]|1[0-2])(?:-[0-3]\d)?`)
)

// logPath is a path as a log may hold it: without a phone number, or the ids
// of the chat and the person a note came from.
func logPath(path string, s Source) string {
	for _, id := range []string{s.Person, s.Chat} {
		if id = slugify(id); id != "" && strings.ContainsAny(id, "0123456789") {
			path = strings.ReplaceAll(path, id, "(id)")
		}
	}
	return digitsRe.ReplaceAllStringFunc(path, func(d string) string {
		if store.HoldsNumber(dayRe.ReplaceAllString(d, "/")) {
			return "(number)"
		}
		return d
	})
}

// operatorsOwn are categories about the operator, which no person's folder
// takes.
var operatorsOwn = map[string]bool{"preference": true, "preferences": true, "user_info": true, "feedback": true}

// linkedOnly are categories of notes mainly about something else: they stay
// where they are and are linked to the person.
var linkedOnly = map[string]bool{"project": true, "projects": true, "decision": true, "decisions": true, "reference": true}

// aboutPeople are the categories of notes about a person.
var aboutPeople = map[string]bool{"relationship": true, "people": true, "person": true}

// place works out whose folder a note goes to, and sets Person and Part on it
// (on), or logs where it would have gone (shadow). A note mainly about a
// project, a decision or a reference is only linked to everybody its tags
// name. It reports the folders.
func (p *peopleDirs) place(e *MemoryEntry) []Folder {
	if p == nil || p.mode == PeopleDirsOff || IsLoopLog(*e) || e.Person != "" {
		return nil
	}
	cat := strings.ToLower(strings.TrimSpace(e.Category))
	if operatorsOwn[cat] {
		return nil
	}
	sender, other := p.sender(e.Source), p.other(e.Source)
	was, placed := PathFor(*e, nil), *e
	var found []Folder
	if linkedOnly[cat] {
		for _, t := range e.Tags {
			if t = strings.TrimSpace(t); t == "" || genericTags[strings.ToLower(t)] || saysWhoOrWhere(t) {
				continue
			}
			if f, ok, _ := p.whose(*e, t, sender, other); ok && !slices.ContainsFunc(found, func(x Folder) bool { return x.Slug == f.Slug }) {
				found = append(found, f)
			}
		}
		for _, f := range found {
			placed.Tags = unionTags(placed.Tags, []string{PersonTag(f.Slug)})
			if profile := PersonPath(f.Slug, PartProfile); !slices.Contains(placed.Related, profile) {
				placed.Related = append(slices.Clone(placed.Related), profile)
			}
		}
	} else {
		subject := subjectTag(*e)
		f, ok, known := p.whose(*e, subject, sender, other)
		if !ok {
			// A known name is not one to list as nobody's.
			if !known && subject != "" && aboutPeople[cat] && !p.subjects().operators(subject) {
				p.reg.Unresolved(subject, was, p.now())
			}
			return nil
		}
		found = []Folder{f}
		placed.Tags = unionTags(placed.Tags, []string{PersonTag(f.Slug)})
		placed.Person, placed.Part = f.Slug, partFor(*e)
		if placed.Part == PartRules && !(p.rules && byOperator(e.Source)) {
			placed.Part = PartFacts
		}
	}
	if len(found) == 0 {
		return nil
	}
	if p.mode == PeopleDirsShadow {
		p.log.Info("memory: people dir (shadow)", zap.String("path", logPath(was, e.Source)), zap.String("would", logPath(PathFor(placed, nil), e.Source)),
			zap.String("person", found[0].Slug), zap.Int("people", len(found)), zap.Bool("linked", linkedOnly[cat]))
		return found
	}
	*e = placed
	return found
}

// sender is who a note came from, when that is somebody but the operator.
func (p *peopleDirs) sender(s Source) string {
	if s.Operator || s.Person == "" {
		return ""
	}
	id, _ := p.reg.Owner(s.Channel, s.Account, s.Person)
	return id
}

// other is who a chat is with, for a note that says the chat and not who wrote
// it, as one read out of a chat does. The chat of several is nobody's login.
func (p *peopleDirs) other(s Source) string {
	if s.Operator || s.Person != "" || s.Chat == "" {
		return ""
	}
	id, _ := p.reg.Owner(s.Channel, s.Account, s.Chat)
	return id
}

// whose is the folder of the person a name in a note names, for place and for
// the register (StoreSubjects.Person) alike. A name of the operator's is no
// other person's, whoever shares it, nor is one that may be anybody's where it
// was said; known then still reports that somebody goes by it.
func (p *peopleDirs) whose(e MemoryEntry, name, sender, other string) (f Folder, ok, known bool) {
	if !p.subjects().operators(name) && !p.namesNobody(e, name) {
		f, ok = p.resolve(e, name, sender, other)
		return f, ok, ok
	}
	look := *p
	look.mode = PeopleDirsShadow // only looked for: it gives no folder
	_, known = look.resolve(e, name, sender, other)
	return Folder{}, false, known
}

// resolve is the one person a note is about: the person its subject names,
// told apart by the chat it came from when the name alone does not; or, for a
// note that names no subject, the person its person: tag is, or its chat when
// its text is plainly about them.
func (p *peopleDirs) resolve(e MemoryEntry, subject, sender, other string) (Folder, bool) {
	if subject != "" {
		id, ok := p.named(subject, sender, other)
		if !ok {
			return Folder{}, false
		}
		return p.folder(id)
	}
	for _, t := range e.Tags {
		if slug, ok := strings.CutPrefix(strings.TrimSpace(t), personPrefix); ok {
			if f, ok := p.reg.BySlug(slug); ok {
				return f, true
			}
		}
	}
	if sender != "" && !p.aboutAnother(e.Content, sender) {
		return p.folder(sender)
	}
	return Folder{}, false
}

// namesNobody reports a name that may be anybody's where the note was said.
// What somebody else calls "the operator" may run a crane. In the chat of
// somebody the directory does not know, a name of one word may be their own, or
// that of anybody they know; in a group, an alias somebody gave by hand still
// counts. What the operator alone wrote there may mean anybody they know, but
// their own name is then more likely that of who they wrote to.
func (p *peopleDirs) namesNobody(e MemoryEntry, name string) bool {
	key, from := store.AliasKey(name), e.Source
	if key == "" || from.Operator || from.Person == "" && from.Chat == "" {
		return false
	}
	t, bare := p.subjects(), bareName(key)
	from.Person = firstNonEmpty(from.Person, from.Writer)
	with := firstNonEmpty(p.sender(from), p.other(e.Source))
	if t != nil && t.theirs[with] {
		return false
	}
	called, word := bare == "operator" || bare == "the operator", !strings.Contains(bare, " ")
	if from.WriterOperator {
		login, _, _ := strings.Cut(from.Chat, "@") // configured without its server
		return with == "" && word && !called && !from.several() && t.operators(name) &&
			!t.operators(from.Chat) && !t.operators(login) && !t.saysOperator(e.Content, bare)
	}
	if called {
		return true
	}
	if with != "" || !word {
		return false
	}
	if from.several() {
		known, _ := p.known()
		_, given := known.given(key)
		_, givenBare := known.given(bare)
		return !given && !givenBare
	}
	return true
}

// aboutAnother reports a text that is not plainly about who said it: only one
// that opens with I, that names them before anybody else, known or not, or that names nobody
// known and opens with he, she or they is. Names are told by their capital, as
// extracted notes are written.
func (p *peopleDirs) aboutAnother(text, sender string) bool {
	known, _ := p.known()
	if known.names == nil {
		return true
	}
	text = strings.TrimSpace(prefixRe.ReplaceAllString(text, ""))
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.Mn, r) && !unicode.Is(unicode.Mc, r) &&
			r != '\u200c' && r != '\u200d' // joiners, inside words of Indic scripts
	})
	if len(words) == 0 {
		return true
	}
	folded := make([]string, len(words))
	for i, w := range words {
		folded[i] = store.AliasKey(w)
	}
	if folded[0] == "i" {
		return false
	}
	capital := func(i int) bool {
		if i >= len(words) {
			return false
		}
		r, _ := utf8.DecodeRuneInString(words[i])
		return unicode.IsLetter(r) && !unicode.IsLower(r)
	}
	// opens reports a word that begins a sentence, where any word has a capital.
	from, begins := 0, make([]bool, len(words))
	for i, w := range words {
		at := from + strings.Index(text[from:], w)
		begins[i] = i == 0 || strings.ContainsAny(text[from:at], ".!?:;\n\u0964")
		from = at + len(w)
	}
	opens := func(i int) bool { return begins[i] && (i == 0 || !honorifics[folded[i-1]]) }
	start := 0 // the first word that is no honorific
	for start < len(words)-1 && honorifics[folded[start]] {
		start++
	}
	for i := range words {
		ids, n := known.at(folded[i:])
		whole := n > 0
		if !whole && capital(i) && !honorifics[folded[i]] && (p.asBefore || !ordinary[folded[i]] || !opens(i) || i+1 < len(words) && honorifics[folded[i+1]]) {
			ids = known.first[folded[i]]
		}
		if len(ids) == 0 {
			continue
		}
		if i > start && capital(start) && !openers[folded[start]] {
			return true // "Zoya told Omar about it", and nobody knows a Zoya
		}
		// "Omar Siddiqui" is not the Omar who is known by another surname.
		return !slices.Contains(ids, sender) || !whole && capital(i+1) && strings.Contains(text, words[i]+" "+words[i+1])
	}
	return !pronouns[folded[0]]
}

// ordinary are words that are also somebody's first name. Where a sentence
// begins with one, the capital does not tell which it is, so it names nobody
// unless a surname or an honorific follows.
var ordinary = wordSet(`a i an the this that these those it its he she they we you his her their our my your
in on at by for from to with of about after before since until during while when where what who how why if as
because but and or so also then now today tomorrow yesterday tonight last next every each all both some any no not
only once per ask remind call tell note here there new
am is are was were be been do did does done go got get had has have can may might must shall will would let see set yes ok okay
one two first second old more most such see say said
april august june march summer autumn dawn grace hope faith joy bliss mark bill art rich grant chase chance rose
amber ruby pearl crystal jade olive sage drew frank sue guy max miles skip chip major judge king prince sunny
aaj kal ab abhi aap hum tum main mein mai ye yeh wo woh vo kya kyu kyun kaise kab kahan kaun koi kuch sab sabhi bas haan
han ha na nahi nahin mat toh par pe se ka ki ke ko aur ya phir fir lekin agar jab tab jo iska uska mera meri tera apna
umeed asha puja pooja khushi sapna jai shubh bharat kripya subah shaam raat din dost`)

// pronouns open a note that may be about who said it: "He is on leave".
var pronouns = map[string]bool{"he": true, "she": true, "they": true}

// openers are words a sentence opens with that are nobody's name. Any other
// capital word before the first name known may be a name nobody knows.
var openers = wordSet(`a an the this that these those it its he she they we you i his her their our my your
in on at by for from to with without of about after before since until during while when whenever where what who
how why if as because although though but and or so also then now today tomorrow yesterday tonight last next every
each all both some any no not only once per according regarding please ask remind call tell note remember there here
new later earlier recently currently usually often always never sometimes still meanwhile however
monday tuesday wednesday thursday friday saturday sunday`)

func wordSet(words string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(words) {
		out[w] = true
	}
	return out
}

// nameIndex is the names of the directory, looked up by their words. It is
// only read once made.
type nameIndex struct {
	names, aliases map[string][]string // as Register has them
	first          map[string][]string // whose a name is that starts with a word
	bare           map[string][]string // the same, and by the name without its honorific
	short          map[string][]string // whose a name is when its leading initial is left out
	longest        int                 // words in the longest name
}

// leading are words before a first name that are no honorific said after one.
var leading = map[string]bool{"md": true, "mohd": true, "prof": true, "shri": true, "smt": true}

// initial reports a word of one letter, of a script that has capitals.
func initial(word string) bool {
	r, n := utf8.DecodeRuneInString(word)
	return n == len(word) && unicode.IsLetter(r) && unicode.ToUpper(r) != r
}

// afterInitials is a name from its first name on: "quinn rao" of "a quinn
// rao" and of "dr k v quinn rao". A name that is nothing else has none.
func afterInitials(words []string) []string {
	for len(words) > 0 && (initial(words[0]) || honorifics[words[0]] || leading[words[0]]) {
		words = words[1:]
	}
	return words
}

func indexNames(names, aliases map[string][]string) nameIndex {
	x := nameIndex{names: names, aliases: aliases, first: map[string][]string{}, bare: map[string][]string{}, short: map[string][]string{}}
	has := map[string][]string{} // whose names have a word anywhere
	for key, ids := range names {
		for _, w := range strings.Fields(key) {
			has[w] = append(has[w], ids...)
		}
	}
	add := func(to map[string][]string, key string, ids []string) {
		for _, id := range ids {
			if !slices.Contains(to[key], id) {
				to[key] = append(to[key], id)
			}
		}
	}
	for key, ids := range names {
		k := strings.Fields(key)
		if len(k) == 0 {
			continue
		}
		x.longest = max(x.longest, len(k))
		x.bare[k[0]] = append(x.bare[k[0]], ids...)
		if bare := bareName(key); bare != k[0] {
			x.bare[bare] = append(x.bare[bare], ids...)
		}
		rest := afterInitials(k)
		switch {
		case len(rest) == 0:
			continue // an initial alone, or an honorific, names nobody in a text
		case len(rest) == len(k):
			add(x.first, k[0], ids)
			continue
		}
		add(x.bare, rest[0], ids)
		if len(rest) == 1 {
			// What is left of "K V Rao" may be a surname others have too.
			others := slices.ContainsFunc(has[rest[0]], func(id string) bool { return !slices.Contains(ids, id) })
			if others || ordinary[rest[0]] {
				continue
			}
		}
		add(x.first, rest[0], ids)
		add(x.short, strings.Join(rest, " "), ids)
		// "B Bela" of "B Bela Kumar"; "a" and "i" are words of their own.
		if lead := k[len(k)-len(rest)-1]; len(rest) > 1 && initial(lead) && !openers[lead] {
			add(x.short, lead+" "+rest[0], ids)
		}
	}
	return x
}

// indexAsBefore is indexNames without the rules for initials (asBefore).
func indexAsBefore(names, aliases map[string][]string) nameIndex {
	x := nameIndex{names: names, aliases: aliases, first: map[string][]string{}, bare: map[string][]string{}}
	for key, ids := range names {
		k := strings.Fields(key)
		if len(k) == 0 {
			continue
		}
		x.longest = max(x.longest, len(k))
		x.first[k[0]] = append(x.first[k[0]], ids...)
		x.bare[k[0]] = append(x.bare[k[0]], ids...)
		if bare := bareName(key); bare != k[0] {
			x.bare[bare] = append(x.bare[bare], ids...)
		}
	}
	return x
}

// indexOf is the index of a register, which one that is read from memory has
// made already.
func indexOf(reg Register) nameIndex {
	if t, ok := reg.(interface{ index() nameIndex }); ok {
		return t.index()
	}
	return indexNames(reg.Names(), reg.Aliases())
}

// whole is whose a whole name is, or else whose it is without their initial.
func (x nameIndex) whole(key string) []string {
	if ids, ok := x.names[key]; ok {
		return ids
	}
	return x.short[key]
}

// at is whose the longest name of more than one word is that words open with,
// and how many words it has; 0 for none.
func (x nameIndex) at(words []string) (ids []string, n int) {
	for n := min(x.longest, len(words)); n > 1; n-- {
		if ids := x.whole(strings.Join(words[:n], " ")); len(ids) > 0 {
			return ids, n
		}
	}
	return nil, 0
}

// given is whose an alias is, exactly as it was given, when nobody else goes
// by it.
func (x nameIndex) given(key string) (string, bool) {
	if of := x.aliases[key]; len(of) == 1 && len(x.names[key]) == 1 && x.names[key][0] == of[0] {
		return of[0], true
	}
	return "", false
}

// firstOfOthers reports a bare first name that somebody but id has too, so
// that it is nobody's by itself.
func (x nameIndex) firstOfOthers(name, id string) bool {
	bare := bareName(name)
	if strings.Contains(bare, " ") {
		return false
	}
	return x.names == nil || // not known
		slices.ContainsFunc(x.bare[bare], func(of string) bool { return of != id })
}

// named is the one person a name names. The first name of who wrote a note, or
// else of whom its chat is with, is theirs there. An alias only one person was
// given is that person's: also there when it says more than a first name does
// ("Omar bhai"). A name of two people is nobody's, unless one of them is who the note
// came from; so is a bare first name that somebody else known has too.
func (p *peopleDirs) named(name, sender, other string) (string, bool) {
	key := store.AliasKey(name)
	known, whose := p.known()
	sender = cmp.Or(sender, other)
	if _, given := known.given(key); !given || bareName(key) == key {
		if id, ok := p.sendersOwn(key, sender); ok {
			return id, true
		}
	}
	for _, k := range slices.Compact([]string{key, bareName(key)}) {
		if id, ok := known.given(k); ok {
			return id, true
		}
		ids := whose(k)
		if len(ids) == 0 && len(known.names[k]) == 0 {
			ids = known.short[k]
		}
		switch {
		case len(ids) == 1 && !known.firstOfOthers(k, ids[0]):
			return ids[0], true
		case len(ids) == 1:
			return p.sendersOwn(k, sender)
		case len(ids) > 1 && sender != "" && slices.Contains(ids, sender):
			return sender, true
		case len(ids) > 1:
			return "", false // never one of two by a guess
		}
	}
	return p.sendersOwn(key, sender)
}

// sendersOwn is the sender, when a name is theirs or their first name.
func (p *peopleDirs) sendersOwn(key, sender string) (string, bool) {
	if sender == "" {
		return "", false
	}
	// A name nobody has in full may still be the sender's first name, as said
	// in their own chat: "Omar" in a chat with Omar Haddad.
	f, ok := p.reg.Would(sender) // only looked at: it gives no folder
	if !ok {
		return "", false
	}
	bare := bareName(key)
	for _, n := range append([]string{f.Name}, f.Names...) {
		nk := store.AliasKey(n)
		if words := strings.Fields(nk); nk == bare || len(words) > 0 && words[0] == bare && (p.asBefore || !initial(bare)) {
			return sender, true
		} else if rest := afterInitials(words); !p.asBefore && len(rest) > 0 && len(rest) < len(words) && (rest[0] == bare || strings.Join(rest, " ") == bare) {
			return sender, true
		}
	}
	return "", false
}

// subjectTag is the tag subjectOf files a note by, as written; empty when the
// note has none and its body would name the file.
func subjectTag(e MemoryEntry) string {
	for _, t := range e.Tags {
		t = strings.TrimSpace(t)
		if t == "" || genericTags[strings.ToLower(t)] || saysWhoOrWhere(t) {
			continue
		}
		if store.AliasKey(t) != "" { // also a name with no Latin letters
			return t
		}
	}
	return ""
}

// byOperator reports a note the operator said or wrote. A rule somebody else
// told is no rule of the operator's, only what they said.
func byOperator(s Source) bool { return s.Operator || s.WriterOperator }

// partFor is the file of the folder a note goes to: the kind the extractor
// gave, else what its own fields say.
func partFor(e MemoryEntry) string {
	if e.Part != "" {
		return folderPart(e.Part)
	}
	for _, t := range e.Tags {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "nickname", "name", "role", "company", "phone", "email", "relation", "handle":
			return PartProfile
		case "rule", "rules":
			return PartRules
		case "personality", "trait", "style", "likes", "dislikes":
			return PartPersonality
		}
	}
	return PartFacts
}

// StoreRegister is the register of the directory of people in the store.
type StoreRegister struct {
	DB *store.Store
	// Who, when set, is whose a login is as the directory of people tells
	// (identity.People, which knows a WhatsApp number by its other ids too);
	// without it the store's own handles answer.
	Who func(channel, account, handle string) (string, bool)
	Log *zap.Logger
}

func (r StoreRegister) fail(what string, err error) {
	if r.Log != nil {
		r.Log.Warn("memory: people dirs: "+what, zap.Error(err))
	}
}

// Named is everybody whose full name or alias a name is.
func (r StoreRegister) Named(name string) []string {
	key := store.AliasKey(name)
	if key == "" {
		return nil
	}
	aliases, err := r.DB.PersonAliasKeys()
	if err != nil {
		r.fail("could not read aliases", err)
		return nil
	}
	var ids []string
	all, err := r.DB.ListPeople()
	if err != nil {
		r.fail("could not read people", err)
		return nil
	}
	for _, p := range all {
		if p.Role != "operator" && store.AliasKey(p.Name) == key {
			ids = append(ids, p.ID)
		}
	}
	return peopleNamed(key, aliases, ids)
}

// peopleNamed is everybody a folded name is: those whose full name it is, and
// those who go by it.
func peopleNamed(key string, aliases map[string][]string, full []string) []string {
	// An alias said with another honorific is the same alias: "Ravi bhai" is
	// the "Ravi bhaiya" somebody was given as. Without one it is a bare name,
	// which may be anybody's: "Ravi" is not "Ravi bhaiya".
	ids := slices.Clone(full)
	for k, of := range aliases {
		if k == key || bareName(k) != k && bareName(key) != key && bareName(k) == bareName(key) {
			ids = append(ids, of...)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// Owner is whose a login is.
func (r StoreRegister) Owner(channel, account, handle string) (string, bool) {
	if r.Who != nil {
		return r.Who(channel, account, handle)
	}
	for _, acct := range slices.Compact([]string{account, ""}) {
		h, ok, err := r.DB.HandleOwner(channel, acct, handle)
		if err != nil {
			r.fail("could not read handles", err)
			return "", false
		}
		if ok {
			return h.PersonID, true
		}
	}
	return "", false
}

// Folder is a person's folder, given now when they may have one.
func (r StoreRegister) Folder(id string) (Folder, bool) { return r.folder(id, r.DB.GivePersonSlug) }

// Would is the folder Folder would answer with, and stores nothing.
func (r StoreRegister) Would(id string) (Folder, bool) { return r.folder(id, r.DB.WouldPersonSlug) }

func (r StoreRegister) folder(id string, name func(id, base string) (string, error)) (Folder, bool) {
	p, ok, err := r.DB.GetPerson(id)
	if err != nil || !ok || p.Role == "operator" {
		return Folder{}, false
	}
	slug, has, err := r.DB.PersonSlug(id)
	if err != nil {
		r.fail("could not read a folder", err)
		return Folder{}, false
	}
	if !has {
		handles, err := r.DB.PersonHandles(id)
		if err != nil {
			r.fail("could not read handles", err)
			return Folder{}, false
		}
		full := len(strings.Fields(store.AliasKey(p.Name))) > 1
		if !full && len(handles) == 0 {
			return Folder{}, false // a first name alone makes no folder
		}
		if slug, err = name(id, p.Name); errors.Is(err, store.ErrNoFolderName) {
			return Folder{}, false // known only by a number or a chat id
		} else if err != nil {
			r.fail("could not give a folder", err)
			return Folder{}, false
		}
	}
	names, err := r.DB.PersonAliases(id)
	if err != nil {
		r.fail("could not read aliases", err)
	}
	return Folder{Slug: slug, Name: p.Name, Names: names, Companies: p.Companies}, true
}

// Known is a person's folder if they have one.
func (r StoreRegister) Known(id string) (Folder, bool) {
	if _, has, err := r.DB.PersonSlug(id); err != nil || !has {
		return Folder{}, false
	}
	return r.Folder(id)
}

// Names is every full name and alias with whose it is.
func (r StoreRegister) Names() map[string][]string {
	out, err := r.DB.PersonAliasKeys()
	if err != nil {
		r.fail("could not read aliases", err)
		return nil
	}
	all, err := r.DB.ListPeople()
	if err != nil {
		r.fail("could not read people", err)
		return nil
	}
	for _, p := range all {
		if k := store.AliasKey(p.Name); k != "" && !slices.Contains(out[k], p.ID) {
			out[k] = append(out[k], p.ID)
		}
	}
	return out
}

// Aliases is every alias with whose it is.
func (r StoreRegister) Aliases() map[string][]string {
	out, err := r.DB.PersonAliasKeys()
	if err != nil {
		r.fail("could not read aliases", err)
	}
	return out
}

// BySlug is whose folder a slug is.
func (r StoreRegister) BySlug(slug string) (Folder, bool) {
	p, ok, err := r.DB.PersonBySlug(slug)
	if err != nil || !ok {
		return Folder{}, false
	}
	return r.Known(p.ID)
}

// Unresolved counts a name that is nobody's.
func (r StoreRegister) Unresolved(name, path string, at time.Time) {
	if err := r.DB.CountUnresolvedName(name, path, at); err != nil {
		r.fail("could not count a name", err)
	}
}

// moved is where a document (or a section of one) is after the moves of
// `karmax memory people move`: handle itself when it was never moved.
func (m *Manager) moved(handle string) string {
	if m.db == nil || handle == "" || isNote(handle) || strings.HasPrefix(handle, outboxID) {
		return handle
	}
	to, err := m.db.MovedMemoryPath(handle)
	if err != nil {
		m.log.Warn("memory: could not read where a document was moved", zap.String("path", logPath(handle, Source{})), zap.Error(err))
		return handle
	}
	return to
}
