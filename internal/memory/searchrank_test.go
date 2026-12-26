package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// The search-rank bench: a synthetic store of about 300 documents, two of
// them very long, with 30 writes still queued, and 40 plain questions about
// one person, asked as that person, by name, in Hinglish, for a role, a
// reason and an amount. It prints how many get their answer in the first 5
// and the first 10 results, and the time of a read. No model is called.
//
// The store it reads from ranks whole documents, as GitLoom does: half by
// BM25 over the document, half by the share of the question's words it holds
// (a stand-in for the semantic lane, which weighs a common word like any
// other), and it returns each document cut to its share of max_chars from
// the start. That stand-in is the bench's own: the real store's numbers are
// measured on the real store.
//
//	KARMAX_SEARCHRANK_BENCH=1 go test ./internal/memory -run TestSearchRankBench -v

// rankOperator is the bench's operator: a made-up name, in most notes.
const rankOperator = "Ravi Kumar"

type rankQuestion struct {
	q, want string
	stale   string // the old version of a fact a queued write replaces
}

var rankQuestions = []rankQuestion{
	{q: "What music do I like?", want: "ghazals"},
	{q: "What music does Ravi like?", want: "ghazals"},
	{q: "Ravi ko kaunsa music pasand hai?", want: "ghazals"},
	{q: "Who is my dentist?", want: "Anjali Rao"},
	{q: "Who is Ravi Kumar's dentist?", want: "Anjali Rao"},
	{q: "Mera dentist kaun hai?", want: "Anjali Rao"},
	{q: "Who is my accountant?", want: "Suresh Menon"},
	{q: "Who files Ravi's GST returns?", want: "Suresh Menon"},
	{q: "How much rent do I pay?", want: "42,000"},
	{q: "Ravi ka rent kitna hai?", want: "42,000"},
	{q: "Why did I cancel the Goa trip?", want: "knee surgery"},
	{q: "Why did Ravi cancel the trip to Goa?", want: "knee surgery"},
	{q: "How much did my laptop cost?", want: "1,38,000"},
	{q: "Who is the tech lead on Kestrel?", want: "Priya Nair"},
	{q: "Kestrel ka tech lead kaun hai?", want: "Priya Nair"},
	{q: "Why did Kestrel move to Postgres?", want: "needed joins"},
	{q: "What is the Kestrel budget for Q1?", want: "85,000"},
	{q: "When do I go to the gym?", want: "6:30"},
	{q: "Ravi gym kab jaata hai?", want: "6:30"},
	{q: "When is my wife's birthday?", want: "14 August"},
	{q: "When is Neha's birthday?", want: "14 August"},
	{q: "What car does Ravi drive?", want: "Creta"},
	{q: "What am I allergic to?", want: "penicillin"},
	{q: "Which school does my son go to?", want: "Greenwood"},
	{q: "How much is my health insurance premium?", want: "18,500"},
	{q: "Who is Ravi's landlord?", want: "Mohan Shetty"},
	{q: "Why did I switch my salary account?", want: "international payments"},
	{q: "What is my favourite food?", want: "masala dosa"},
	{q: "Ravi ka favourite khana kya hai?", want: "masala dosa"},
	{q: "When is my yoga class?", want: "Thursday", stale: "Tuesday evening"},
	{q: "When does Kestrel 2.0 release?", want: "24 January", stale: "10 January"},
	{q: "Who is my manager?", want: "Farah Siddiqui"},
	{q: "Who is Ravi's manager?", want: "Farah Siddiqui"},
	{q: "Who operated on my mother's knee?", want: "Kiran Patil"},
	{q: "Who is my plumber?", want: "Raju"},
	{q: "How much are Aarav's school fees?", want: "1,85,000"},
	{q: "Mere bete ki school fees kitni hai?", want: "1,85,000"},
	{q: "Why does Ravi take the metro to work?", want: "Silk Board"},
	{q: "Who is Ravi Kumar's lawyer?", want: "Shalini Iyer"},
	{q: "How much did I lend Vikram?", want: "25,000"},
}

// rankNotes are the notes that answer, by document; a document in rankLong
// holds them among 300 notes.
var rankNotes = map[string][]string{
	"facts/people/ravi-kumar.md": {
		"Ravi's music taste: ghazals and old jazz records; his favourite singer is Meera Talwade.",
		"Ravi works as a product manager at Brightline in Whitefield.",
	},
	"facts/people/anjali-rao.md":   {"Dr. Anjali Rao is Ravi's dentist at Smile Dental in Indiranagar."},
	"facts/people/suresh-menon.md": {"Suresh Menon is Ravi's chartered accountant; he files the GST returns every quarter."},
	"facts/context/home.md": {
		"Ravi pays rent of ₹42,000 a month for the flat in HSR Layout.",
		"The flat has two bedrooms and a balcony facing the park.",
	},
	"facts/context/health.md": {
		"Ravi goes to the Cult gym in Koramangala at 6:30 am on weekdays.",
		"Ravi is allergic to peanuts and penicillin.",
		"Ravi's yoga class is on Tuesday evening at Sattva studio.",
	},
	"facts/people/neha-kumar.md":  {"Neha, Ravi's wife, has her birthday on 14 August."},
	"facts/context/vehicles.md":   {"Ravi drives a grey Hyundai Creta, bought in 2023."},
	"facts/people/aarav-kumar.md": {"Aarav, Ravi's son, studies in class 4 at Greenwood High.", "Aarav's school fees are ₹1,85,000 a year."},
	"facts/context/finance.md": {
		"Ravi's health insurance is with Star Health: cover ₹10 lakh, premium ₹18,500 a year.",
		"Ravi moved his salary account to HDFC because ICICI kept blocking international payments.",
	},
	"facts/people/mohan-shetty.md":      {"Mohan Shetty is Ravi's landlord and lives on the ground floor."},
	"facts/people/kiran-patil.md":       {"Dr. Kiran Patil is the orthopaedic surgeon who operated on Ravi's mother's knee."},
	"facts/people/raju.md":              {"Raju is the plumber Ravi calls for the flat."},
	"facts/people/shalini-iyer.md":      {"Advocate Shalini Iyer is Ravi's lawyer for the property case."},
	"facts/people/vikram-rao.md":        {"Ravi lent Vikram ₹25,000 in October; Vikram will pay it back by March."},
	"facts/projects/kestrel-release.md": {"Kestrel 2.0 releases on 10 January."},
}

// rankLong are the two long documents and the notes hidden in them, by place.
var rankLong = map[string]map[int]string{
	"facts/context/ravi-journal.md": {
		137: "Ravi cancelled the Goa trip because his mother had knee surgery in March.",
		211: "Ravi bought a ThinkPad X1 laptop for ₹1,38,000 on EMI.",
		262: "Ravi takes the metro to work because it is faster than driving through Silk Board.",
	},
	"facts/projects/kestrel.md": {
		88:  "Priya Nair is the tech lead for Kestrel.",
		190: "Kestrel moved from MongoDB to Postgres because the reporting queries needed joins.",
		244: "The Kestrel budget for Q1 is $85,000.",
	},
}

// rankQueued are the writes still waiting for the store: answers, two
// corrections (was → now), and the rest of a day's notes.
var rankQueuedFacts = []string{
	"Ravi's favourite food is Udupi masala dosa.",
	"Ravi's new manager at Brightline is Farah Siddiqui.",
}

var rankCorrections = []struct{ doc, was, now string }{
	{"facts/context/health.md", "Ravi's yoga class is on Tuesday evening at Sattva studio.", "Ravi's yoga class is on Thursday evening at Sattva studio."},
	{"facts/projects/kestrel-release.md", "Kestrel 2.0 releases on 10 January.", "Kestrel 2.0 release moved to 24 January."},
}

var (
	rankPeople   = []string{"Asha", "Vikram", "Deepa", "Arjun", "Kavya", "Rohan", "Sneha", "Imran", "Lakshmi", "Tarun", "Pooja", "Farhan", "Meghna", "Sanjay", "Divya", "Karthik", "Nisha", "Gautam", "Ritu", "Anil"}
	rankProjects = []string{"Kestrel", "Heron", "Osprey", "Falcon", "Magpie", "Plover"}
	rankTopics   = []string{"invoices", "onboarding", "roadmap", "hiring", "API", "dashboard", "offsite", "payroll", "launch", "audit", "migration", "demo", "pricing", "contract"}
	rankPlaces   = []string{"Indiranagar", "Whitefield", "Jayanagar", "Pune", "Mysore", "Koramangala", "the office", "Third Wave Coffee"}
	rankRoles    = []string{"designer", "recruiter", "architect", "electrician", "tutor", "driver", "consultant", "carpenter"}
	rankThings   = []string{"the conference tickets", "a new chair", "the team lunch", "the printer", "a birthday gift", "the cab", "the domain renewal", "the books"}
	rankDays     = []string{"Monday", "Wednesday", "Friday", "Saturday", "Sunday"}
	rankDoing    = []string{"play badminton", "go cycling", "cook biryani", "watch cricket", "read on the balcony", "walk in Cubbon Park"}
)

// rankFiller is one note about nothing a question asks, in the store's voice.
func rankFiller(rng *rand.Rand) string {
	pick := func(xs []string) string { return xs[rng.IntN(len(xs))] }
	p, q, proj, topic := pick(rankPeople), pick(rankPeople), pick(rankProjects), pick(rankTopics)
	switch rng.IntN(10) {
	case 0:
		return fmt.Sprintf("Ravi met %s at %s to talk about the %s %s.", p, pick(rankPlaces), proj, topic)
	case 1:
		return fmt.Sprintf("%s told Ravi that the %s %s is running a week late.", p, proj, topic)
	case 2:
		return fmt.Sprintf("Ravi likes to %s on %s with %s.", pick(rankDoing), pick(rankDays), p)
	case 3:
		return fmt.Sprintf("Ravi paid %s ₹%d,%03d for %s.", p, 2+rng.IntN(90), 100+rng.IntN(899), pick(rankThings))
	case 4:
		return fmt.Sprintf("%s is the %s at %s; Ravi knows %s from %s.", p, pick(rankRoles), proj, q, pick(rankPlaces))
	case 5:
		return fmt.Sprintf("Ravi asked %s why the %s %s slipped; %s said the review took much longer.", p, proj, topic, q)
	case 6:
		return fmt.Sprintf("Ravi ne %s ko %s %s ke baare mein bataya.", p, proj, topic)
	case 7:
		return fmt.Sprintf("Ravi and %s picked the music for the %s %s party.", p, proj, topic)
	case 8:
		return fmt.Sprintf("%s will send Ravi the %s %s notes before %s.", p, proj, topic, pick(rankDays))
	default:
		return fmt.Sprintf("Ravi wants %s to own the %s %s from next quarter.", q, proj, topic)
	}
}

// rankChatter is a note of the day still on its way: about the operator and
// something else, it shares a word with one of the questions, as the day's
// notes do with what is asked about that day.
func rankChatter(rng *rand.Rand) string {
	// The topic of an English question, its longest word that is not the
	// operator's name: a note of the day is about "music", not "like", "ka"
	// or "mera".
	w := ""
	for w == "" {
		q := rankQuestions[rng.IntN(len(rankQuestions))].q
		if !slices.Contains([]string{"What", "Who", "When", "Why", "How", "Which"}, strings.Fields(q)[0]) {
			continue
		}
		for _, x := range findWords(q) {
			if !strings.Contains(strings.ToLower(rankOperator), x) && len(x) > len(w) {
				w = x
			}
		}
	}
	p := rankPeople[rng.IntN(len(rankPeople))]
	switch rng.IntN(3) {
	case 0:
		return fmt.Sprintf("Ravi talked with %s about %s today.", p, w)
	case 1:
		return fmt.Sprintf("%s asked Ravi about %s; Ravi will reply tomorrow.", p, w)
	default:
		return fmt.Sprintf("Ravi wrote down %s in his notes after the call with %s.", w, p)
	}
}

// rankDoc is a document of notes as KARMAX writes them, one dated section each.
func rankDoc(notes []string) string {
	var b strings.Builder
	day := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i, n := range notes {
		fmt.Fprintf(&b, "## %s — note %d\n%s\n\n", day.AddDate(0, 0, i).Format("2006-01-02"), i+1, n)
	}
	return b.String()
}

// rankCorpus is the store: every document by path.
func rankCorpus() map[string]string {
	rng := rand.New(rand.NewPCG(7, 11))
	files := map[string]string{}
	for doc, answers := range rankNotes {
		notes := slices.Clone(answers)
		for range 1 + rng.IntN(4) {
			notes = slices.Insert(notes, rng.IntN(len(notes)+1), rankFiller(rng))
		}
		files[doc] = rankDoc(notes)
	}
	for doc, hidden := range rankLong {
		notes := make([]string, 300)
		for i := range notes {
			if h, ok := hidden[i]; ok {
				notes[i] = h
				continue
			}
			var b strings.Builder
			for b.Len() < 560 {
				b.WriteString(rankFiller(rng) + " ")
			}
			notes[i] = strings.TrimSpace(b.String())
		}
		files[doc] = rankDoc(notes)
	}
	kinds := []string{"people", "projects", "context", "events"}
	for i := 0; len(files) < 300; i++ {
		doc := fmt.Sprintf("facts/%s/%s-%d.md", kinds[i%len(kinds)], strings.ToLower(rankPeople[i%len(rankPeople)]), i)
		notes := make([]string, 2+rng.IntN(6))
		for j := range notes {
			notes[j] = rankFiller(rng)
		}
		files[doc] = rankDoc(notes)
	}
	return files
}

// rankStore answers a search as the bench's store: see the top of the file.
// The time it takes is kept in storeTook, which the bench does not count as
// KARMAX's.
func rankStore(s *outStore, storeTook *atomic.Int64) func(w http.ResponseWriter, r *http.Request) bool {
	type doc struct {
		path        string
		bm25, share float64
		words       map[string]int
		length      int
	}
	var (
		counted    []*doc
		df         map[string]int
		total      int
		countedFor = -1
	)
	return func(w http.ResponseWriter, r *http.Request) bool {
		q := r.URL.Query()
		if !strings.HasPrefix(r.URL.Path, "/v1/retrieve") || strings.TrimSpace(q.Get("q")) == "" {
			return false
		}
		start := time.Now()
		defer func() { storeTook.Add(int64(time.Since(start))) }()
		words := slices.Compact(slices.Sorted(slices.Values(findWords(q.Get("q")))))
		// The words of the documents are counted once for as long as they
		// stay as they are: the bench holds its writes.
		key := 0
		for p, text := range s.files {
			key += len(p) + len(text)
		}
		if key != countedFor {
			counted, df, total, countedFor = nil, map[string]int{}, 0, key
			for p, text := range s.files {
				d := &doc{path: p, words: map[string]int{}}
				for _, w := range findWords(p + " " + text) {
					d.words[w]++
					d.length++
				}
				for w := range d.words {
					df[w]++
				}
				total += d.length
				counted = append(counted, d)
			}
		}
		docs := make([]*doc, len(counted))
		for i, d := range counted {
			c := *d
			docs[i] = &c
		}
		if len(docs) == 0 || len(words) == 0 {
			writeJSON(w, map[string]any{"memories": []any{}, "rank": "fused"})
			return true
		}
		avg, all, best := float64(total)/float64(len(docs)), float64(len(docs)), 0.0
		for _, d := range docs {
			for _, x := range words {
				c := float64(d.words[x])
				if c == 0 {
					continue
				}
				idf := math.Log(1 + (all-float64(df[x])+0.5)/(float64(df[x])+0.5))
				d.bm25 += idf * c * 2.2 / (c + 1.2*(0.25+0.75*float64(d.length)/avg))
				d.share++
			}
			d.share /= float64(len(words))
			best = max(best, d.bm25)
		}
		score := func(d *doc) float64 { return 0.5*d.bm25/max(best, 1e-9) + 0.5*d.share }
		docs = slices.DeleteFunc(docs, func(d *doc) bool { return d.share == 0 })
		slices.SortFunc(docs, func(a, b *doc) int {
			if c := -cmpFloat(score(a), score(b)); c != 0 {
				return c
			}
			return strings.Compare(a.path, b.path)
		})
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit > 0 && len(docs) > limit {
			docs = docs[:limit]
		}
		per := 1200
		if mc, _ := strconv.Atoi(q.Get("max_chars")); mc > 0 && len(docs) > 0 {
			per = max(per, mc/len(docs))
		}
		hits := []any{}
		for _, d := range docs {
			c := s.files[d.path]
			if len(c) > per {
				cut := per
				for cut > 0 && !utf8.RuneStart(c[cut]) {
					cut--
				}
				c = c[:cut]
			}
			hits = append(hits, map[string]any{"path": d.path, "content": c, "score": score(d), "updated_at": storedAt})
		}
		writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
		return true
	}
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// rankScore is what the bench prints.
type rankScore struct {
	in5, in10, stale int
	queuedFirst      int // a queued write that does not answer comes first
	queuedAbove      int // a queued write that does not answer comes above the answer
	ms               float64
}

func (s rankScore) String() string {
	n := len(rankQuestions)
	return fmt.Sprintf("right-in-5 %d/%d (%.0f%%)  right-in-10 %d/%d (%.0f%%)  stale-in-5 %d  queued-noise-first %d  queued-noise-above-answer %d  %.1f ms/search",
		s.in5, n, 100*float64(s.in5)/float64(n), s.in10, n, 100*float64(s.in10)/float64(n), s.stale, s.queuedFirst, s.queuedAbove, s.ms)
}

const rankRounds = 5

// runRankBench fills a store, queues the writes, and asks every question.
func runRankBench(t *testing.T) (rankScore, []string) {
	t.Setenv("KARMAX_OPERATOR_NAME", rankOperator)
	r := findRig(t, true)
	files := rankCorpus()
	var storeTook atomic.Int64
	r.st.set(func() {
		r.st.limited = true
		r.st.extra = rankStore(r.st, &storeTook)
		for p, c := range files {
			r.st.files[p] = c
		}
	})
	r.filled()
	// From here the store takes writes and does not show them.
	r.st.set(func() { r.st.held = true })
	rng := rand.New(rand.NewPCG(3, 5))
	var noise []string
	for len(noise) < 30-len(rankQueuedFacts)-len(rankCorrections) {
		noise = append(noise, rankChatter(rng))
	}
	for _, n := range append(slices.Clone(rankQueuedFacts), noise...) {
		r.save("ravi-today", n)
	}
	for _, c := range rankCorrections {
		was := textsOf(rankSection(files[c.doc], c.was))
		if len(was) == 0 {
			t.Fatalf("no note %q in %s", c.was, c.doc)
		}
		if _, err := r.o.queue(r.m.namespace, r.m.agentID, rowFact, c.doc, fact("ravi-today", c.now), was, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.pass()

	var s rankScore
	var misses []string
	// The time is that of the fastest of rankRounds rounds of all the
	// questions, less the store's: one round is too noisy on a shared box.
	took := time.Duration(math.MaxInt64)
	for range rankRounds {
		storeTook.Store(0)
		start := time.Now()
		for _, q := range rankQuestions {
			if _, err := r.m.Recall(context.Background(), Query{Text: q.q, TopK: 10}, TheOperator); err != nil {
				t.Fatal(err)
			}
		}
		took = min(took, time.Since(start)-time.Duration(storeTook.Load()))
	}
	for _, q := range rankQuestions {
		got, err := r.m.Recall(context.Background(), Query{Text: q.q, TopK: 10}, TheOperator)
		if err != nil {
			t.Fatal(err)
		}
		at := -1
		for i, x := range got.Results {
			if strings.Contains(strings.ToLower(x.Entry.Content), strings.ToLower(q.want)) {
				at = i
				break
			}
		}
		if at >= 0 && at < 5 {
			s.in5++
		}
		if at >= 0 && at < 10 {
			s.in10++
		}
		if q.stale != "" {
			for _, x := range got.Results[:min(5, len(got.Results))] {
				if strings.Contains(x.Entry.Content, q.stale) {
					s.stale++
					break
				}
			}
		}
		answers := append(slices.Clone(rankQueuedFacts), rankCorrections[0].now, rankCorrections[1].now)
		noise := func(x SearchResult) bool {
			return strings.HasPrefix(x.Entry.ID, outboxID) && !slices.ContainsFunc(answers, func(f string) bool { return strings.Contains(x.Entry.Content, f) })
		}
		if len(got.Results) > 0 && noise(got.Results[0]) {
			s.queuedFirst++
		}
		if os.Getenv("KARMAX_SEARCHRANK_DEBUG") == q.q {
			for i, x := range got.Results {
				t.Logf("all %d %s %.80q", i, x.Entry.ID, x.Entry.Content)
			}
		}
		if at > 0 && slices.ContainsFunc(got.Results[:at], noise) {
			s.queuedAbove++
			if os.Getenv("KARMAX_SEARCHRANK_DEBUG") != "" {
				for i, x := range got.Results[:at+1] {
					t.Logf("above %q %d %s %.60q", q.q, i, x.Entry.ID, x.Entry.Content)
				}
			}
		}
		if at < 0 || at >= 5 {
			var ids []string
			for _, x := range got.Results[:min(5, len(got.Results))] {
				ids = append(ids, x.Entry.ID)
			}
			misses = append(misses, fmt.Sprintf("%-45q at %2d  top: %s", q.q, at, strings.Join(ids, " ")))
		}
	}
	s.ms = float64(took.Microseconds()) / 1000 / float64(len(rankQuestions))
	return s, misses
}

// rankSection is the section of doc that holds text, as "## header\nbody".
func rankSection(doc, text string) string {
	for _, f := range splitFacts(doc) {
		if strings.Contains(f.body, text) {
			return "## " + f.header + "\n" + f.body
		}
	}
	return ""
}

func TestSearchRankBench(t *testing.T) {
	if os.Getenv("KARMAX_SEARCHRANK_BENCH") == "" {
		t.Skip("KARMAX_SEARCHRANK_BENCH=1 runs the bench")
	}
	s, misses := runRankBench(t)
	for _, m := range misses {
		t.Log("miss: " + m)
	}
	out, _ := json.Marshal(s)
	t.Logf("%s %s", s, out)
}

func TestAQueuedNoteIsRankedByItsFit(t *testing.T) {
	stored := []SearchResult{
		{Entry: MemoryEntry{ID: "facts/people/anjali.md", Content: "## 2026-01-02 — note 1\nDr. Anjali Rao is Ravi's dentist in Indiranagar."}},
		{Entry: MemoryEntry{ID: "facts/context/day.md", Content: "## 2026-01-03 — note 1\nRavi met Deepa in Indiranagar."}},
	}
	queued := []SearchResult{
		{Entry: MemoryEntry{ID: outboxID + "1", Content: "Ravi talked with Asha about the offsite today."}},
		{Entry: MemoryEntry{ID: outboxID + "2", Content: "Ravi's new dentist is Dr. Meera Shah in Jayanagar."}},
	}
	q := "Who is my dentist in Jayanagar?"
	var texts []string
	for _, r := range append(slices.Clone(stored), queued...) {
		texts = append(texts, r.Entry.Content)
	}
	got := ids(mergeByFit(fitOf(nil, q, texts), stored, queued))
	if want := []string{outboxID + "2", "facts/people/anjali.md", "facts/context/day.md", outboxID + "1"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v: a queued note that answers better comes first, one that does not answer comes last", got, want)
	}
}
