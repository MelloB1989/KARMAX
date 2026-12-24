package memory

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"
)

// Showing: one line for each question. What is so now comes first, then what
// was, each with its date, so that a line cut to any length still says what
// is so.

const (
	// clearPart is what every caller shows of a result, at least nearly.
	clearPart  = 400
	shownText  = 220 // of what was said
	shownValue = 60  // of a value that was
	shownPast  = 5   // values that were
	shownWords = 240 // of the note's own words beside a claim
)

// fill works out what follows from what was said of a question.
func (f *facts) fill(sp *space, q *question) {
	q.values = settle(q.said, f.off)
	if f.off&RuleClaimActed == 0 {
		sp.acted(q)
	}
	q.names, q.words = nil, map[string]bool{}
	name := func(s string) {
		if n := normal(s); n != "" && !slices.Contains(q.names, n) {
			q.names = append(q.names, n)
		}
	}
	for _, t := range q.said {
		name(t.About)
		name(sp.meant(t.About, f.off))
		login, _, _ := strings.Cut(t.Handle, "@")
		name(login)
		for _, w := range terms(t.What + " " + t.Text + " " + t.Words + " " + strings.Join(t.Asked, " ")) {
			q.words[w] = true
		}
	}
	for _, n := range q.names {
		for _, w := range terms(n) {
			q.words[w] = true
		}
	}
}

// terms are a text's words for comparing, a plural as its singular.
func terms(s string) []string {
	w := wordsIn(s)
	for i := range w {
		if len(w[i]) > 4 {
			w[i] = strings.TrimSuffix(w[i], "s")
		}
	}
	return w
}

// ranked is a question that may answer a query. named is how much of the
// query is its subject's name, 0 when it does not name it.
type ranked struct {
	q     *question
	named int
	score float64
}

// rank orders the questions by how well they answer a text: those whose
// subject it names first, then by the words they share, rare ones counting
// more. may leaves out those it is false for.
func (sp *space) rank(text string, may func(*question) bool) []ranked {
	low := " " + normal(text) + " "
	want := terms(text)
	slices.Sort(want)
	want = slices.Compact(want)
	var in []*question
	df := map[string]int{}
	for _, id := range sp.ids() {
		q := sp.questions[id]
		if len(q.said) == 0 || may != nil && !may(q) {
			continue
		}
		in = append(in, q)
		for _, w := range want {
			if q.words[w] {
				df[w]++
			}
		}
	}
	all := 0.0
	idf := map[string]float64{}
	for _, w := range want {
		if df[w] > 0 {
			idf[w] = math.Log(1 + float64(len(in))/float64(df[w]))
			all += idf[w]
		}
	}
	var out []ranked
	for _, q := range in {
		r := ranked{q: q}
		for _, n := range q.names {
			if strings.Contains(low, " "+n+" ") {
				r.named = max(r.named, len(n))
			}
		}
		for _, w := range want {
			if q.words[w] {
				r.score += idf[w] / all
			}
		}
		if r.score > 0 || r.named > 0 {
			out = append(out, r)
		}
	}
	slices.SortStableFunc(out, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(b2i(b.named > 0), b2i(a.named > 0)), cmp.Compare(b.score, a.score), cmp.Compare(b.named, a.named))
	})
	return out
}

// answers are the results for a query: a line for each question, those it
// names first, then in the order the store found them.
func (m *Manager) recallFacts(ctx context.Context, f *facts, q Query, who Asker, scopes Scoping, found []SearchResult, since time.Time, ferr error) (Recalled, error) {
	now := f.now()
	r, err := f.readers(who, now)
	r.query = q.Text
	if err != nil {
		return Recalled{}, err
	}
	// The plain memories go by their own rule, as ever.
	var plain []SearchResult
	for _, x := range found {
		switch {
		case IsFactPath(x.Entry.ID):
		case IsLoopLogPath(x.Entry.ID) && f.Mode != FactsMark && f.off&RuleLoopLogs == 0:
			// What a loop did is its own log, and no memory.
		default:
			plain = append(plain, x)
		}
	}
	out := Recalled{Results: plain}
	if ferr == nil {
		if out, err = m.scoped(ctx, q, who, scopes, plain, since); err != nil {
			return Recalled{}, err
		}
	}
	// Only after the rule: around the match is where a cut at the start would
	// have hidden, by luck, what they may not see.
	for i := range out.Results {
		focus(&out.Results[i], q.Text)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	sp, err := f.space(m.namespace)
	if err != nil {
		if ferr != nil {
			return Recalled{}, ferr
		}
		f.log.Warn("memory: the facts cannot be read; answering without them", zap.Error(err))
		return out, nil
	}
	text := q.Text
	if f.off&RuleNicknames == 0 {
		text = sp.withNames(text)
	}
	var ours []SearchResult
	seen, ahead := map[string]bool{}, sp.ahead(r)
	var add func(to *[]SearchResult, x *question, score float64)
	before := func(to *[]SearchResult, id string, score float64) {
		for _, u := range ahead[id] {
			add(to, u, score)
		}
	}
	add = func(to *[]SearchResult, x *question, score float64) {
		if x == nil || seen[x.id] {
			return
		}
		seen[x.id] = true
		before(to, x.id, score)
		if !q.asks(x, r) {
			return
		}
		*to = append(*to, x.lines(r, f.loc(), score)...)
	}
	near := sp.rank(text, func(x *question) bool { return slices.ContainsFunc(x.said, r.may) })
	for _, x := range near {
		if x.named > 0 && f.off&RuleNamedFirst == 0 {
			add(&ours, x.q, 1+x.score)
		}
	}
	for _, x := range near {
		if x.score >= minMatch {
			add(&ours, x.q, x.score)
		}
	}
	// The store ranks by meaning, over every memory; the words and names above
	// find what it does not have yet, or not by its name.
	theirs, past := make([]SearchResult, 0, len(found)), []SearchResult(nil)
	seen = map[string]bool{}
	left := map[string][]SearchResult{}
	for _, x := range out.Results {
		left[x.Entry.ID] = append(left[x.Entry.ID], x)
	}
	// One place a question: a plain memory that its answer ended is shown in
	// that answer's line, and the store's best match stays first.
	onePlace := f.off&RuleOnePlace == 0
	var enders map[string][]*question
	earlier := map[string][]string{}
	if onePlace {
		enders = sp.enders()
	}
	for i, x := range found {
		id := x.Entry.ID
		if IsFactPath(id) {
			if u := sp.at(id); onePlace && i == 0 && u != nil && !seen[u.id] && q.asks(u, r) {
				seen[u.id] = true
				theirs = append(theirs, u.lines(r, f.loc(), x.Score)...)
				before(&theirs, u.id, x.Score)
				continue
			}
			add(&theirs, sp.at(id), x.Score)
		} else if l := left[id]; len(l) > 0 {
			if left[id] = l[1:]; l[0].past {
				if qs := enders[docKey(m.namespace, id)]; onePlace && len(qs) > 0 {
					for _, u := range qs {
						add(&theirs, u, x.Score)
						earlier[factHandle(u.id)] = append(earlier[factHandle(u.id)], l[0].Entry.Content)
					}
					continue
				}
				past = append(past, l[0])
			} else if onePlace && i == 0 {
				theirs = append(theirs, l[0])
				before(&theirs, docKey(m.namespace, id), x.Score)
			} else {
				before(&theirs, docKey(m.namespace, id), x.Score)
				theirs = append(theirs, l[0])
			}
		}
	}
	facts := len(ours)
	out.Results = append(interleave(ours, theirs), past...)
	for i, x := range out.Results {
		if ws := earlier[x.Entry.ID]; len(ws) > 0 {
			line := x.Entry.Content
			for _, w := range ws {
				line += " (" + clipText(oneLine(w), shownText) + ")"
			}
			out.Results[i].set(line, "", false)
		}
	}
	if f.Mode == FactsMark {
		if err := m.mark(out.Results, who, q.Text, q.TopK); err != nil { // the notes stand without their marks
			f.log.Warn("memory: could not read the marks", zap.Error(err))
		}
	}
	if q.TopK > 0 && len(out.Results) > q.TopK {
		out.Results = out.Results[:q.TopK]
	}
	if ferr != nil && facts == 0 {
		return Recalled{}, ferr
	}
	return out, nil
}

// interleave takes the first of theirs, then one of ours and two of theirs in
// turn, each result once: words alone put nothing before what the store, which
// goes by meaning, holds to be the best.
func interleave(ours, theirs []SearchResult) []SearchResult {
	var out []SearchResult
	seen := map[string]bool{}
	take := func(from *[]SearchResult, n int) {
		for n > 0 && len(*from) > 0 {
			x := (*from)[0]
			*from = (*from)[1:]
			if IsFactPath(x.Entry.ID) && seen[x.Entry.ID] {
				continue
			}
			seen[x.Entry.ID] = true
			out = append(out, x)
			n--
		}
	}
	take(&theirs, 1)
	for len(ours)+len(theirs) > 0 {
		take(&ours, 1)
		take(&theirs, 2)
	}
	return out
}

// asks applies a query's own filters to a question.
func (q Query) asks(x *question, r readers) bool {
	if !q.filtered() {
		return true
	}
	return slices.ContainsFunc(x.said, func(t telling) bool {
		if !r.may(t) || !q.Since.IsZero() && t.At.Before(q.Since) || !q.Until.IsZero() && t.At.After(q.Until) {
			return false
		}
		return tagged([]string{t.About, t.What, PersonTag(t.Source.Person), PersonTag(t.Handle), ChatTag(t.Source.Chat), t.Source.Channel}, q.SearchOpts)
	})
}

// seenValue is a value as some readers were told it.
type seenValue struct {
	*heldValue
	t telling // the first time they were
}

// lines are what a question says to its readers: one, or none.
func (q *question) lines(r readers, loc *time.Location, score float64) []SearchResult {
	var now, past, ideas []seenValue
	if q.faded(r.now) {
		return nil
	}
	hidden := false // something holds that they were not told
	for _, v := range q.values {
		if v.over(r.now) && r.off&RuleExpiry == 0 && v.live() {
			ended := *v // by itself, as was said of it
			ended.to, ended.disputed = v.until, false
			v = &ended
		}
		if v.slip || v.over(r.now) && (v.idea || v.claim) {
			continue
		}
		s := seenValue{heldValue: v}
		for _, t := range v.said {
			if r.may(t) && (s.t.ID == "" || !t.At.Before(v.from) && s.t.At.Before(v.from)) {
				s.t = t
			}
		}
		if s.t.ID != "" && r.off&RuleOwnWords == 0 {
			s.t.Words = wordsOf(v.said, r.may, r.query)
		}
		switch {
		case s.t.ID == "":
			hidden = hidden || v.live()
		case v.idea || v.claim:
			ideas = append(ideas, s)
		case v.live():
			now = append(now, s)
		default:
			past = append(past, s)
		}
	}
	newest := func(a, b seenValue) int { return b.from.Compare(a.from) }
	for _, l := range [][]seenValue{now, past, ideas} {
		slices.SortStableFunc(l, newest)
	}
	if r.off&RuleOneLine != 0 { // each as it was said
		var out []SearchResult
		for _, v := range slices.Concat(now, past, ideas) {
			out = append(out, v.result(clipText(v.t.Text, shownText), score))
		}
		return out
	}
	date := func(t time.Time) string { return t.In(loc).Format("2006-01-02") }
	since := func(v seenValue) string {
		at := v.from
		if v.t.At.After(at) {
			at = v.t.At
		}
		return date(at) + ", " + cmp.Or(v.t.ByName, "somebody") + in(v.t.Place)
	}
	var b strings.Builder
	said := map[string]bool{}
	add := func(prefix string, v seenValue, stamp string) {
		if n := normal(v.value); !said[n] {
			said[n] = true
			b.WriteString(prefix + clipText(v.t.whole(), shownText) + stamp)
		}
	}
	was := func(v seenValue) { // the line above says of what
		if n := normal(v.value); !said[n] {
			said[n] = true
			stamp := " [from " + date(v.from)
			if !v.to.IsZero() {
				stamp += " to " + date(v.to)
			}
			b.WriteString(" Earlier, no longer so: " + clipText(v.value, shownValue) + stamp + "]")
		}
	}
	if q.open(r) {
		b.WriteString(unsettled)
	}
	for i, v := range now {
		switch {
		case v.disputed && hidden: // they do not hear that others say otherwise
			add("As last said here: ", v, " ["+since(v)+"]")
		case v.disputed && i == 0:
			add("Disputed, nobody has settled it: ", v, " [since "+since(v)+"]")
		case v.disputed:
			add(" | also said, disputed: ", v, " [since "+since(v)+"]")
		case i == 0:
			add("", v, " [since "+since(v)+"]")
		default:
			was(v)
		}
	}
	for i, v := range past[:min(len(past), shownPast)] {
		if len(now) == 0 && i == 0 {
			if v.ender != nil && !r.may(*v.ender) { // they were not told what came after, nor that anything did
				add("As last said here: ", v, " ["+since(v)+"]")
			} else {
				add("Earlier, no longer so: ", v, " [from "+date(v.from)+" to "+date(v.to)+"]")
			}
			continue
		}
		was(v)
	}
	if len(ideas) > 0 {
		v, prefix := ideas[0], "Idea, not decided: "
		if v.claim {
			prefix = "Not confirmed, " + cmp.Or(v.t.ByName, "somebody") + ", who is not known here, claims: "
		}
		if b.Len() > 0 {
			prefix = " | " + prefix
		}
		add(prefix, v, " [since "+since(v)+"]")
	}
	if len(now)+len(past)+len(ideas) == 0 {
		return nil
	}
	lead := slices.Concat(now, past, ideas)[0]
	return []SearchResult{lead.result(strings.TrimSpace(b.String()), score)}
}

func (v seenValue) result(line string, score float64) SearchResult {
	s := v.t.Source
	return SearchResult{Entry: MemoryEntry{ID: factHandle(v.t.Question), Role: RoleGitLoom, Content: line, Tags: []string{v.t.About, v.t.What},
		CreatedAt: v.t.Heard, OccurredAt: v.from, Source: s}, Score: score, Excerpt: clipText(line, 200)}
}

// factHandle names a question to whoever wants to correct or forget it.
func factHandle(question string) string {
	return "facts/" + factDir + "/" + shortHash(question) + ".md"
}

func in(place string) string {
	if place == "" {
		return ""
	}
	return " in " + place
}

// whole is what was said, with the login of whom it is about when it was
// given: two people may have one name.
func (t telling) whole() string {
	text := oneLine(t.Text)
	if t.Handle != "" {
		text += " (" + t.About + " is " + t.Handle + ")"
	}
	return text + t.said()
}

// wordsOf are the note's own words of every telling of a value that may be
// shown, newest first, each sentence once: a repeat of a value may carry
// details the first telling did not.
func wordsOf(said []telling, may func(telling) bool, query string) string {
	var out []string
	for i := len(said) - 1; i >= 0; i-- {
		if !may(said[i]) {
			continue
		}
		for _, s := range Sentences(said[i].Words) {
			if !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	if query != "" { // what the question asks for first
		slices.SortStableFunc(out, func(a, b string) int { return cmp.Compare(matchScore(query, b), matchScore(query, a)) })
	}
	return strings.Join(out, " ")
}

// said is the note's own words beside the claim, when they tell more.
func (t telling) said() string {
	w := oneLine(t.Words)
	if w == "" || strings.Contains(normal(t.Text), normal(w)) {
		return ""
	}
	by := "as written"
	if t.ByName != "" { // "I" in them is somebody
		by = "as " + t.ByName + " wrote"
	}
	return ` (` + by + `: "` + clipText(w, shownWords) + `")`
}

// focus has a long memory start with what answers the query, as callers show
// only its first part: the facts of a file in the order they answer it, and of
// a single long text the part around the match.
func focus(r *SearchResult, query string) {
	text, more, related := strings.Cut(r.Entry.Content, relationMark)
	if len(text) <= clearPart {
		return
	}
	facts := splitFacts(text)
	if len(facts) > 1 {
		best := map[int]float64{}
		order := make([]int, len(facts))
		for i, x := range facts {
			best[i], order[i] = matchScore(query, x.text()), i
			if isPast(x) {
				best[i] /= 2
			}
		}
		slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(best[b], best[a]) })
		if best[order[0]] == 0 {
			return
		}
		sortedFacts := make([]docFact, len(facts))
		for i, k := range order {
			sortedFacts[i] = facts[k]
		}
		text = joinFacts(sortedFacts)
		if len(facts[order[0]].text()) <= clearPart {
			r.set(text, more, related)
			return
		}
	}
	first := splitFacts(text)[0].text()
	if at := matchStart(first, query); at > 0 {
		text = "… " + first[at:] + "\n\n" + strings.TrimSpace(strings.TrimPrefix(text, first))
	}
	r.set(strings.TrimSpace(text), more, related)
}

func (r *SearchResult) set(text, more string, related bool) {
	if related {
		text += relationMark + more
	}
	r.Entry.Content, r.Excerpt = text, clipText(text, 200)
}

// matchStart is where a window over a long text should start: at the sentence
// from which the next stretch holds the most of the query's words.
func matchStart(text, query string) int {
	const window = 240
	starts := []int{0}
	for i := 1; i < len(text)-1; i++ {
		if text[i] == ' ' && strings.IndexByte(".!?;\n", text[i-1]) >= 0 {
			starts = append(starts, i+1)
		}
	}
	best, at := matchScore(query, clipText(text, window)), 0
	for _, s := range starts[1:] {
		if n := matchScore(query, clipText(text[s:], window)); n > best || n == best && at > 0 { // the last of equals, so that any cut keeps it
			best, at = n, s
		}
	}
	return at
}
