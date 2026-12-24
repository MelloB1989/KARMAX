package workroute

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Weights of a candidate's score. They only choose which 12 are asked about
// and in which order; whether an event joins is the model's answer.
const (
	weightWords   = 1.0
	weightMeaning = 1.0 // embeddings, when there are any
	weightRecent  = 0.5 // in the event's own chat
	weightElse    = 0.1 // recent, elsewhere
	// mustAsk puts an item code has a reason to suspect before all others.
	mustAsk    = 10.0
	recentHalf = 3 * time.Hour
)

// single are the refs that name exactly one object, so two different ones are
// two pieces of work. A thread is not one: two threads can be about one thing.
var single = map[string]bool{work.RefPR: true, work.RefAlarm: true, work.RefTask: true, work.RefEvent: true}

// hints are items code suspects, with what to tell the model about them.
type hints map[string]string

type pooled struct {
	it    work.Item
	last  time.Time // its newest event up to the one being placed
	first *said
	news  []said // newest first
	chats map[string]bool
}

// offered are the states an event may be asked about. A finished matter can go
// on, but only its own ref opens it again: a judgement links to it, or every
// "thanks" would. A dropped one was called no work.
var offered = []work.State{work.Open, work.Active, work.Blocked, work.Done, work.Folding, work.Folded}

// shortlist is at most Policy.Shortlist recent items of the boundary, best
// first, ties by item id, so that the same input is always the same question.
// own is the item the event already has, when it is asked about late: then
// only what was there before that item counts.
func (r *Router) shortlist(ctx context.Context, boundary string, ev Event, h hints, own string) ([]candidate, error) {
	pool, err := r.pool(ctx, boundary, ev, h, own)
	if err != nil || len(pool) == 0 {
		return nil, err
	}
	before, err := r.justBefore(ev)
	if err != nil {
		return nil, err
	}
	words := wordScores(ev.Title+" "+ev.Text, pool)
	meaning := r.meaning(ctx, ev, pool)
	pol := r.o.Policy
	var rare rarity
	q := tokens(ev.Text) // the title of a chat message is only who and where
	if pol.StickyUnsureWords > 0 || pol.OldAfter > 0 {
		rare = newRarity(pool)
	}
	out := make([]candidate, 0, len(pool))
	for i, p := range pool {
		c := candidate{item: p.it.ID, title: p.it.Title, kind: string(p.it.Kind), last: p.last,
			justBefore: p.it.ID == before, hint: h[p.it.ID], first: p.first}
		c.linkOnly = ev.Object || ev.Unverified || !p.it.Status.Live() || differs(ev, p.it) || r.closed(ev, p.it)
		weight := weightElse
		if ev.Chat() != "" && p.chats[ev.Chat()] {
			weight = weightRecent
		}
		age := max(ev.At.Sub(c.last), 0)
		c.score = weightWords*words[i] + weight*math.Exp2(-age.Hours()/recentHalf.Hours())
		if meaning != nil {
			c.score += weightMeaning * meaning[i]
		}
		if c.justBefore || c.hint != "" {
			c.score += mustAsk
		}
		if pol.Context || pol.Sticky > 0 || pol.Unsure {
			if c.chatLast, err = r.chatLast(ev, p.it.ID); err != nil {
				return nil, err
			}
		}
		if rare.n > 0 {
			c.rare = rare.shared(q, i)
			c.old = pol.OldAfter > 0 && age > pol.OldAfter
			c.named = c.old && rare.names(q, i)
		}
		c.score = round(c.score)
		for _, s := range p.news[:min(len(p.news), shownPerItem)] {
			if p.first == nil || s.event != p.first.event {
				c.recent = append([]said{s}, c.recent...)
			}
		}
		out = append(out, c)
	}
	if i := r.sticky(ev, out); i >= 0 {
		out[i].sticky = true
		out[i].score = round(out[i].score + mustAsk)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].item < out[j].item
	})
	n := min(len(out), pol.Shortlist)
	named := func(c candidate) bool { return c.named }
	if n > 0 && !slices.ContainsFunc(out[:n], named) {
		// One place is kept for an old matter the event names, however many
		// newer ones there are.
		if i := slices.IndexFunc(out[n:], named); i >= 0 {
			out[n-1] = out[n+i]
			out[n-1].kept = true
		}
	}
	return out[:n], nil
}

// pool is every item the event may be asked about.
func (r *Router) pool(ctx context.Context, boundary string, ev Event, h hints, own string) ([]pooled, error) {
	items, err := r.svc.List(ctx, work.Query{Boundary: boundary, States: offered, Limit: poolSize})
	if err != nil {
		return nil, err
	}
	for id := range h {
		if it, err := r.svc.Get(ctx, id); err == nil && it.Boundary == boundary && slices.Contains(offered, it.Status) && !slices.ContainsFunc(items, func(it work.Item) bool { return it.ID == id }) {
			items = append(items, it)
		}
	}
	var out []pooled
	for _, it := range items {
		if own != "" && it.ID >= own { // ids sort by when the item began
			continue
		}
		_, hinted := h[it.ID]
		if !hinted && ev.At.Unix()-it.LastEvent.At > int64(r.o.Policy.Idle/time.Second) {
			continue
		}
		p := pooled{it: it, last: time.Unix(it.LastEvent.At, 0), chats: map[string]bool{}}
		var rows, oldest []store.RoutedEvent
		if err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
			if rows, err = t.RoutedOn(it.ID, ev.At.Unix(), false, wordsPerItem); err == nil {
				oldest, err = t.RoutedOn(it.ID, ev.At.Unix(), true, 1)
			}
			return err
		}); err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			p.last = time.Unix(rows[0].At, 0)
		}
		for _, row := range rows {
			p.chats[row.Chat] = true
			if s, ok := r.words(ctx, row); ok {
				p.news = append(p.news, s)
			}
		}
		for _, row := range oldest {
			p.chats[row.Chat] = true
			if s, ok := r.words(ctx, row); ok {
				p.first = &s
			}
		}
		if work.IsIsland(boundary) && !p.chats[ev.Chat()] {
			// Nobody knows whose an island is, so only its own chat may join.
			continue
		}
		out = append(out, p)
	}
	return r.withoutContinued(ev, out), nil
}

// differs: the event is about one object and the item about another of the
// same kind.
func differs(ev Event, it work.Item) bool {
	for _, a := range ev.Refs {
		if !single[a.Kind] {
			continue
		}
		for _, b := range it.Refs {
			if b.Kind == a.Kind && b.How != work.Judged && b.Key != a.Key {
				return true
			}
		}
	}
	return false
}

// closed: a chat item that has run its length takes no more judged messages;
// the next one starts an item linked to it.
func (r *Router) closed(ev Event, it work.Item) bool {
	p := r.o.Policy
	if !p.CloseChats || it.Audience == work.AudienceOperator {
		return false
	}
	for _, ref := range it.Refs {
		if ref.How != work.Judged {
			return false // about an object or a thread, which has an end of its own
		}
	}
	return it.Count >= p.CloseAfterMessages || ev.At.Unix()-it.LastEvent.At >= int64(p.CloseAfterQuiet/time.Second)
}

// withoutContinued drops closed chat items that another item continues.
func (r *Router) withoutContinued(ev Event, pool []pooled) []pooled {
	continued := map[string]bool{}
	for _, p := range pool {
		for _, rel := range p.it.Related {
			if rel.Item < p.it.ID {
				continued[rel.Item] = true
			}
		}
	}
	out := pool[:0]
	for _, p := range pool {
		if !continued[p.it.ID] || !r.closed(ev, p.it) {
			out = append(out, p)
		}
	}
	return out
}

// justBefore is the item holding the message just before the event in its
// chat, "" when that was too long ago.
func (r *Router) justBefore(ev Event) (item string, err error) {
	if ev.Chat() == "" {
		return "", nil
	}
	err = r.st.WorkRead(func(t *store.WorkTx) error {
		rows, err := t.RoutedIn(ev.Chat(), ev.At.Unix(), ev.ID, 1)
		if len(rows) == 1 && ev.At.Unix()-rows[0].At <= int64(r.o.Policy.JustBefore/time.Second) {
			item = rows[0].ItemID
		}
		return err
	})
	return
}

// chatLast is when an item last had a message of the event's chat before
// it, zero when never.
func (r *Router) chatLast(ev Event, item string) (at time.Time, err error) {
	if ev.Chat() == "" {
		return time.Time{}, nil
	}
	err = r.st.WorkRead(func(t *store.WorkTx) error {
		row, ok, err := t.RoutedOnIn(item, ev.Chat(), ev.At.Unix(), ev.ID)
		if ok {
			at = time.Unix(row.At, 0)
		}
		return err
	})
	return
}

// sticky is the one candidate Policy.Sticky holds for, -1 when none: the only
// item that may be joined whose last message in the event's chat is recent
// enough. Never for an unsigned sender or a system's object, and never when
// two items that may be joined are recent in the chat: then the model decides
// alone.
func (r *Router) sticky(ev Event, cands []candidate) int {
	if r.o.Policy.Sticky <= 0 || ev.Chat() == "" || ev.Unverified || ev.Object {
		return -1
	}
	at := -1
	for i, c := range cands {
		if c.linkOnly || c.chatLast.IsZero() || ev.At.Sub(c.chatLast) > r.o.Policy.Sticky {
			continue
		}
		if at >= 0 {
			return -1
		}
		at = i
	}
	return at
}

// earlier are the messages just before the event in its chat, oldest first.
func (r *Router) earlier(ctx context.Context, ev Event) ([]said, error) {
	if !r.o.Policy.Context || ev.Chat() == "" {
		return nil, nil
	}
	var rows []store.RoutedEvent
	if err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
		rows, err = t.RoutedIn(ev.Chat(), ev.At.Unix(), ev.ID, ContextMessages)
		return err
	}); err != nil {
		return nil, err
	}
	var out []said
	for _, row := range rows {
		if s, ok := r.words(ctx, row); ok {
			out = append([]said{s}, out...)
		}
	}
	return out, nil
}

// words reads an earlier event's text back from the log.
func (r *Router) words(ctx context.Context, row store.RoutedEvent) (said, bool) {
	r.mu.Lock()
	s, ok := r.read[row.BusID]
	r.mu.Unlock()
	if !ok {
		if r.o.Words == nil {
			return said{}, false
		}
		ev, found := r.readBack(ctx, row.BusID)
		if !found {
			return said{}, false
		}
		s = said{from: ev.From, where: ev.Where, text: ev.Text, at: ev.At}
		r.mu.Lock()
		if len(r.read) >= 5000 {
			r.read = map[string]said{}
		}
		r.read[row.BusID] = s
		r.mu.Unlock()
	}
	s.event, s.item = row.EventID, row.ItemID
	return s, true
}

// meaning is how close each item is by embedding, nil when there are none:
// the shortlist then goes by words and recency alone.
func (r *Router) meaning(ctx context.Context, ev Event, pool []pooled) []float64 {
	if r.o.Embed == nil {
		return nil
	}
	texts := []string{short(r.o.Filter(ev.Text), 2000)}
	for _, p := range pool {
		texts = append(texts, short(r.o.Filter(p.words()), 2000))
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	vs, err := r.o.Embed(ctx, texts)
	if err != nil || len(vs) != len(texts) {
		r.log.Warn("work routing: no embeddings, shortlisting by words", zap.String("event", ev.ID), zap.Error(err))
		return nil
	}
	out := make([]float64, len(pool))
	for i := range pool {
		out[i] = cosine(vs[0], vs[i+1])
	}
	return out
}

func (p pooled) words() string {
	parts := []string{p.it.Title}
	if p.first != nil {
		parts = append(parts, p.first.text)
	}
	for _, s := range p.news {
		if p.first == nil || s.event != p.first.event {
			parts = append(parts, s.text)
		}
	}
	return strings.Join(parts, "\n")
}

func cosine(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		if i < len(b) {
			dot += a[i] * b[i]
		}
		na += a[i] * a[i]
	}
	for _, v := range b {
		nb += v * v
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

// wordScores is each item's tf-idf cosine with the event, weighted over the
// pool: live routing cannot weigh words by messages still to come.
func wordScores(text string, pool []pooled) []float64 {
	docs := make([]map[string]float64, len(pool))
	in := map[string]float64{}
	for i, p := range pool {
		docs[i] = tokens(p.words())
		for w := range docs[i] {
			in[w]++
		}
	}
	idf := func(w string) float64 { return math.Log(1 + float64(len(pool)+1)/(in[w]+1)) }
	q := tokens(text)
	out := make([]float64, len(pool))
	qn := norm(q, idf)
	for i, d := range docs {
		dot := 0.0
		for _, w := range sorted(q) { // a fixed order: adding floats is not associative
			if n := d[w]; n > 0 {
				dot += tf(q[w]) * tf(n) * idf(w) * idf(w)
			}
		}
		if dn := norm(d, idf); dot > 0 && dn > 0 && qn > 0 {
			out[i] = dot / (qn * dn)
		}
	}
	return out
}

func tf(n float64) float64 { return 1 + math.Log(n) }

func norm(d map[string]float64, idf func(string) float64) float64 {
	sum := 0.0
	for _, w := range sorted(d) {
		v := tf(d[w]) * idf(w)
		sum += v * v
	}
	return math.Sqrt(sum)
}

func sorted(d map[string]float64) []string {
	out := make([]string, 0, len(d))
	for w := range d {
		out = append(out, w)
	}
	sort.Strings(out)
	return out
}

func tokens(s string) map[string]float64 {
	out := map[string]float64{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	}) {
		out[w]++
	}
	return out
}
