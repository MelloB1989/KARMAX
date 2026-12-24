package memory

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// TestReplay writes a recorded stream of changes through the memory rules, on
// top of a recorded store, and answers questions from it. It is a measurement
// on somebody's own data, which stays where it is: without MEMREPLAY_DIR it is
// skipped. The files in that directory:
//
//	base.jsonl     the documents to start from: {"path","content","tags","cues",…}
//	events.jsonl   {"k":"add|replace|forget|forget_section","time","path","text","old","paths",…}
//	read.json      what a model made of each note, by key; missing ones go to want-read.jsonl
//	pairs.json     how a statement stands to a held one, by key; missing ones go to want-pairs.jsonl
//	near.json      optional: what each event is closest to by meaning, {"path"} or {"event"}, best first
//	ops.jsonl      written: every document as it was sent, for a real store
//	hits.jsonl     what that store found for each question: {"id","memories":[…]}
//	questions.jsonl, answers.jsonl   {"id","q"} and what KARMAX shows for it
//
// MEMREPLAY_STEP is write or answer; answer needs the database of write.
func TestReplay(t *testing.T) {
	dir := os.Getenv("MEMREPLAY_DIR")
	if dir == "" {
		t.Skip("MEMREPLAY_DIR is not set")
	}
	step := os.Getenv("MEMREPLAY_STEP")
	r := &replay{t: t, dir: dir, st: &replayStore{docs: map[string]gitloom.StoredMemory{}, index: map[string]map[string]int{}, posted: map[int][]string{}}, clock: &testClock{t: time.Now()}}
	replayLines(t, dir, "base.jsonl", func(d gitloom.StoredMemory) { r.st.put(d) })
	file := filepath.Join(dir, "k.db")
	if step == "write" {
		for _, x := range []string{"", "-wal", "-shm"} {
			if err := os.Truncate(file+x, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	db, err := store.New(file, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r.st.now = r.clock.now
	srv := httptest.NewServer(r.st)
	defer srv.Close()
	log := zap.NewNop()
	r.m = NewManager("replay", "replay-ns", t.TempDir(), db, log)
	defer r.m.Stop()
	r.m.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: srv.URL, Namespace: "replay-ns", Timezone: os.Getenv("MEMREPLAY_TZ")})
	if r.o, err = newOutbox(db, log, true, func(string, string) *gitloomBackend { return r.m.remote }); err != nil {
		t.Fatal(err)
	}
	r.o.now, r.m.remote.now, r.m.remote.out = r.clock.now, r.clock.now, r.o
	r.m.scopes = ScopesOn
	r.m.reconcile, r.m.reconcileCfg = r, ReconcileConfig{}
	r.m.facts = &facts{FactsConfig: FactsConfig{Mode: FactsTold, People: newOffice(), Now: r.clock.now, Read: r.read}, db: db, log: log, spaces: map[string]*space{}}
	r.pairs, r.notes = map[string]Decision{}, map[string]Reading{}
	replayJSON(t, dir, "pairs.json", &r.pairs)
	replayJSON(t, dir, "read.json", &r.notes)
	replayJSON(t, dir, "near.json", &r.st.near)
	switch step {
	case "write":
		r.write()
	case "answer":
		r.answer()
	default:
		t.Fatalf("MEMREPLAY_STEP=%q", step)
	}
}

type replay struct {
	t     *testing.T
	dir   string
	st    *replayStore
	m     *Manager
	o     *outbox
	clock *testClock
	pairs map[string]Decision
	notes map[string]Reading
	cands []any
	wantP map[string]any
	wantN map[string]any
}

type replayEvent struct {
	K, Time, Path, Text, Src, Cat, TTL, ID string
	Imp                                    int
	Tags, Old, Paths                       []string
	Occ                                    any
	Occurred                               string `json:"occurred_at"`
	I                                      int
}

func (r *replay) read(_ context.Context, e MemoryEntry) (Reading, error) {
	key := shortHash(e.Content)
	c, ok := r.notes[key]
	if !ok {
		tag := ""
		if len(e.Tags) > 0 {
			tag = e.Tags[0]
		}
		r.wantN[key] = map[string]any{"key": key, "text": e.Content, "subject": tag, "written": e.Source.At.Format("2006-01-02")}
	}
	c.Claims = slices.Clone(c.Claims)
	return c, nil
}

// Reconcile answers from the recorded pairs, as the decision model does: how
// the fact stands to each held one, and the surest of those that is not "new".
func (r *replay) Reconcile(_ context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	best := Decision{Verdict: VerdictNew}
	var texts []string
	for _, h := range held {
		texts = append(texts, h.Text)
	}
	r.cands = append(r.cands, map[string]any{"event": r.st.event, "fact": e.Content, "held": texts})
	for _, h := range held {
		key := shortHash(e.Content, h.Text)
		d, ok := r.pairs[key]
		if !ok {
			r.wantP[key] = map[string]any{"key": key, "fact": e.Content, "day": e.OccurredAt.Format("2006-01-02"), "held": h.Text, "held_day": h.OccurredAt.Format("2006-01-02")}
			continue
		}
		if d.Verdict != VerdictNew && d.P > best.P {
			best = Decision{Verdict: d.Verdict, Of: h.ID, P: d.P}
		}
	}
	return best, nil
}

func (r *replay) at(when time.Time) {
	r.clock.mu.Lock()
	r.clock.t = when
	r.clock.mu.Unlock()
}

func (r *replay) sent() {
	r.t.Helper()
	for range 600 {
		if _, err := r.o.pass(context.Background(), false); err != nil {
			r.t.Fatal(err)
		}
		if st, err := r.o.status(); err == nil && st.Unsaved == 0 {
			return
		}
		r.clock.advance(time.Minute)
	}
	st, _ := r.o.status()
	r.t.Fatalf("still unsaved: %+v", st)
}

func (r *replay) write() {
	r.wantP, r.wantN = map[string]any{}, map[string]any{}
	states := map[string]int{}
	type written struct {
		text, path string
		src        Source
	}
	var wrote []written
	ctx := context.Background()
	unix := func(v any) time.Time {
		switch x := v.(type) {
		case float64:
			return time.Unix(int64(x), 0)
		case string:
			if n, err := strconv.ParseInt(x, 10, 64); err == nil {
				return time.Unix(n, 0)
			}
			at, _ := time.Parse(time.RFC3339, x)
			return at
		}
		return time.Time{}
	}
	started := len(r.st.docs)
	var first, last time.Time
	per := map[string]map[string]int{}
	replayLines(r.t, r.dir, "events.jsonl", func(e replayEvent) {
		at, err := time.Parse(time.RFC3339, e.Time)
		if err != nil {
			r.t.Fatal(err)
		}
		if first.IsZero() {
			first = at
		}
		last = at
		r.at(at)
		r.st.mu.Lock()
		r.st.event = e.I
		r.st.mu.Unlock()
		state := e.K
		gone := func(text, path string) {
			for i, w := range wrote {
				if text != "" && w.text == text || path != "" && w.path == path {
					if err := r.m.Unsay(ctx, w.src); err != nil {
						r.t.Fatal(err)
					}
					wrote[i] = written{}
				}
			}
		}
		save := func() {
			occ := firstTime(unix(e.Occ), unix(e.Occurred), at)
			src := Source{Operator: true, Channel: "note", MessageID: fmt.Sprint("e", e.I), At: occ}
			entry := MemoryEntry{Role: "system", Content: e.Text, Category: e.Cat, Importance: max(e.Imp, 1), Tags: e.Tags, OccurredAt: occ, Source: src}
			if d, ok := strings.CutSuffix(e.TTL, "d"); ok {
				if n, err := strconv.Atoi(d); err == nil {
					until := at.AddDate(0, 0, n)
					entry.ExpiresAt = &until
				}
			}
			got, err := r.m.Save(ctx, entry)
			if err != nil {
				r.t.Fatalf("event %d: %v", e.I, err)
			}
			src.MessageID += ":note:" + factHash(e.Text)
			wrote = append(wrote, written{e.Text, e.Path, src})
			state = e.K + " " + cmp.Or(string(got.State), "stored")
			switch n := r.notes[shortHash(e.Text)]; {
			case n.Drop != "":
				state += ", not worth keeping"
			case !n.Note.IsZero():
				state += fmt.Sprintf(", a story with %d facts", len(n.Claims))
			case len(n.Claims) == 0:
				state += ", as it is"
			default:
				state += fmt.Sprintf(", %d facts", len(n.Claims))
			}
		}
		switch e.K {
		case "add":
			save()
		case "replace":
			if old := r.st.holding(e.Old); old != "" {
				r.st.edit(old, e.Old, e.Text)
			} else {
				save()
			}
		case "forget":
			for _, p := range e.Paths {
				gone("", p)
				r.st.remove(p)
			}
		case "forget_section":
			for _, o := range e.Old {
				gone(o, "")
			}
			if old := r.st.holding(e.Old); old != "" {
				r.st.edit(old, e.Old, "")
			}
		}
		states[state]++
		if per[e.Src] == nil {
			per[e.Src] = map[string]int{}
		}
		per[e.Src][state]++
		r.sent()
	})
	r.lines("ops.jsonl", r.st.ops)
	r.lines("cands.jsonl", r.cands)
	r.lines("want-read.jsonl", replayValues(r.wantN))
	r.lines("want-pairs.jsonl", replayValues(r.wantP))
	facts, old, bytes := 0, 0, 0
	for p, d := range r.st.docs {
		if IsFactPath(p) {
			facts++
			bytes += len(d.Content)
			old += b2i(strings.HasPrefix(d.Content, "Earlier"))
		}
	}
	r.t.Logf("wanted: %d notes read, %d pairs judged", len(r.wantN), len(r.wantP))
	r.t.Logf("%.1f days; %d files, then %d; %d of them facts (%d ended), %d bytes", last.Sub(first).Hours()/24, started, len(r.st.docs), facts, old, bytes)
	b, _ := json.Marshal(states)
	r.t.Logf("states: %s", b)
	b, _ = json.Marshal(per)
	r.t.Logf("by writer: %s", b)
}

func (r *replay) answer() {
	r.wantP, r.wantN = map[string]any{}, map[string]any{}
	if at, err := time.Parse(time.RFC3339, os.Getenv("MEMREPLAY_AS_OF")); err == nil {
		r.at(at)
	}
	// What the store held after the replay, for a memory that is read again.
	replayLines(r.t, r.dir, "ops.jsonl", func(o replayOp) { r.st.redo(o) })
	hits := map[string]json.RawMessage{}
	replayLines(r.t, r.dir, "hits.jsonl", func(h struct {
		ID       string
		Memories json.RawMessage
	}) {
		hits[h.ID] = h.Memories
	})
	top, _ := strconv.Atoi(cmp.Or(os.Getenv("MEMREPLAY_TOP"), "5"))
	var out []any
	replayLines(r.t, r.dir, "questions.jsonl", func(q struct{ ID, Q string }) {
		found, ok := hits[q.ID]
		if !ok {
			r.t.Fatalf("no hits for %s", q.ID)
		}
		r.st.answer = found
		got, err := r.m.Recall(context.Background(), Query{Text: q.Q, TopK: top}, TheOperator)
		if err != nil {
			r.t.Fatal(err)
		}
		shown := []map[string]any{}
		for _, x := range got.Results {
			shown = append(shown, map[string]any{"path": x.Entry.ID, "content": x.Entry.Content, "score": x.Score})
		}
		out = append(out, map[string]any{"id": q.ID, "memories": shown})
	})
	r.lines("answers.jsonl", out)
}

func (r *replay) lines(name string, all []any) {
	var b strings.Builder
	for _, x := range all {
		l, err := json.Marshal(x)
		if err != nil {
			r.t.Fatal(err)
		}
		b.Write(append(l, '\n'))
	}
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(b.String()), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func replayValues(m map[string]any) (out []any) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		out = append(out, m[k])
	}
	return out
}

func replayJSON(t *testing.T, dir, name string, to any) {
	b, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err == nil {
		err = json.Unmarshal(b, to)
	}
	if err != nil {
		t.Fatal(name, err)
	}
}

func replayLines[T any](t *testing.T, dir, name string, each func(T)) {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for r := bufio.NewReader(f); ; {
		l, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(l))) > 0 {
			var v T
			if err := json.Unmarshal(l, &v); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			each(v)
		}
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// replayStore is a store with a plain word search. While it answers from a
// recording, the search is that of the real store.
type replayStore struct {
	mu     sync.Mutex
	docs   map[string]gitloom.StoredMemory
	index  map[string]map[string]int // word to documents
	size   int
	answer json.RawMessage
	ops    []any
	now    func() time.Time

	// near is what an event is closest to by meaning, and posted what each
	// event so far has written: a store searches by words and by meaning.
	near   map[string][]replayNear
	posted map[int][]string
	event  int
}

type replayNear struct {
	Path  string
	Event int
}

type replayOp struct {
	Op         string   `json:"op"`
	Time       string   `json:"time"`
	Path       string   `json:"path,omitempty"`
	Paths      []string `json:"paths,omitempty"`
	Content    string   `json:"content,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Cues       []string `json:"cues,omitempty"`
	Related    []string `json:"related,omitempty"`
	Confidence float64  `json:"confidence,omitempty"`
	TTL        string   `json:"ttl,omitempty"`
	Supersedes string   `json:"supersedes,omitempty"`
	Occurred   string   `json:"occurred_at,omitempty"`
}

func replayWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r < 128 })
}

func (s *replayStore) put(d gitloom.StoredMemory) {
	s.take(d.Path)
	s.docs[d.Path] = d
	for _, w := range replayWords(d.Content + " " + strings.Join(d.Cues, " ")) {
		if s.index[w] == nil {
			s.index[w] = map[string]int{}
		}
		s.index[w][d.Path]++
		s.size++
	}
}

func (s *replayStore) take(path string) {
	d, ok := s.docs[path]
	if !ok {
		return
	}
	for _, w := range replayWords(d.Content + " " + strings.Join(d.Cues, " ")) {
		if s.index[w][path]--; s.index[w][path] <= 0 {
			delete(s.index[w], path)
		}
		s.size--
	}
	delete(s.docs, path)
}

func (s *replayStore) redo(o replayOp) {
	if o.Op == "forget" {
		for _, p := range o.Paths {
			s.take(p)
		}
		return
	}
	s.put(gitloom.StoredMemory{Path: o.Path, Content: o.Content, Cues: o.Cues, Tags: o.Tags})
}

func (s *replayStore) find(q string, limit int) []any {
	score := map[string]float64{}
	seen := map[string]bool{}
	mean := float64(s.size) / float64(max(len(s.docs), 1))
	for _, w := range replayWords(q) {
		if seen[w] {
			continue
		}
		seen[w] = true
		idf := math.Log(1 + (float64(len(s.docs)-len(s.index[w]))+0.5)/(float64(len(s.index[w]))+0.5))
		for p, n := range s.index[w] {
			long := float64(len(s.docs[p].Content)) / 6 / mean
			score[p] += idf * float64(n) * 2.2 / (float64(n) + 1.2*(0.25+0.75*long))
		}
	}
	paths := slices.Sorted(maps.Keys(score))
	slices.SortStableFunc(paths, func(a, b string) int { return cmp.Compare(score[b], score[a]) })
	fused := map[string]float64{}
	for i, p := range paths[:min(len(paths), 50)] {
		fused[p] += 1 / float64(60+i)
	}
	i := 0
	for _, n := range s.near[strconv.Itoa(s.event)] {
		for _, p := range append(slices.Clone(s.posted[n.Event]), n.Path) {
			if _, ok := s.docs[p]; ok {
				fused[p] += 1 / float64(60+i)
				i++
			}
		}
	}
	paths = slices.Sorted(maps.Keys(fused))
	slices.SortStableFunc(paths, func(a, b string) int { return cmp.Compare(fused[b], fused[a]) })
	var out []any
	for _, p := range paths[:min(limit, len(paths))] {
		out = append(out, map[string]any{"path": p, "content": s.docs[p].Content, "score": score[p] / (score[p] + 10), "updated_at": storedAt})
	}
	return out
}

// holding is the document from before the replay that says one of these.
func (s *replayStore) holding(old []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range slices.Sorted(maps.Keys(s.docs)) {
		for _, o := range old {
			if o != "" && !IsFactPath(p) && strings.Contains(s.docs[p].Content, o) {
				return p
			}
		}
	}
	return ""
}

func (s *replayStore) edit(path string, old []string, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.docs[path]
	for _, o := range old {
		if o != "" && strings.Contains(d.Content, o) {
			d.Content, text = strings.Replace(d.Content, o, text, 1), ""
		}
	}
	s.put(d)
	s.wrote(d, "")
}

func (s *replayStore) wrote(d gitloom.StoredMemory, supersedes string) {
	o := replayOp{Op: "write", Time: s.now().Format(time.RFC3339), Path: d.Path, Content: d.Content, Tags: d.Tags, Cues: d.Cues, Related: d.Related, Confidence: d.Confidence, Supersedes: supersedes}
	if !d.OccurredAt.IsZero() {
		o.Occurred = strconv.FormatInt(d.OccurredAt.Unix(), 10)
	}
	s.ops = append(s.ops, o)
}

func (s *replayStore) remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.docs[path]; ok {
		s.take(path)
		s.ops = append(s.ops, replayOp{Op: "forget", Time: s.now().Format(time.RFC3339), Paths: []string{path}})
	}
}

func (s *replayStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/v1/namespaces":
		writeJSON(w, map[string]any{"status": "ok"})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var body struct{ Memories []json.RawMessage }
		_ = decodeJSON(r, &body)
		for _, b := range body.Memories {
			var m gitloom.NewMemory
			var d gitloom.StoredMemory
			if json.Unmarshal(b, &m) != nil || json.Unmarshal(b, &d) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.put(d)
			s.wrote(d, m.Supersedes)
			if !slices.Contains(s.posted[s.event], d.Path) {
				s.posted[s.event] = append(s.posted[s.event], d.Path)
			}
			o := s.ops[len(s.ops)-1].(replayOp)
			o.TTL = m.TTL
			s.ops[len(s.ops)-1] = o
		}
		writeJSON(w, map[string]any{"written": len(body.Memories)})
	case r.Method == http.MethodDelete:
		for _, p := range strings.Split(q.Get("path"), ",") {
			file, slug, section := strings.Cut(p, "#")
			if d, ok := s.docs[file]; ok && section {
				d.Content = cutSection(d.Content, slug)
				s.put(d)
				s.wrote(d, "")
			} else if ok {
				s.take(file)
				s.ops = append(s.ops, replayOp{Op: "forget", Time: s.now().Format(time.RFC3339), Paths: []string{file}})
			}
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		d, ok := s.docs[q.Get("path")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "not_found", "message": "not_found"}})
			return
		}
		d.UserTags, d.UpdatedAt = d.Tags, time.Unix(storedAt, 0)
		writeJSON(w, d)
	case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
		if s.answer != nil {
			writeJSON(w, map[string]any{"memories": s.answer, "rank": "fused"})
			return
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		writeJSON(w, map[string]any{"memories": s.find(q.Get("q"), max(limit, 5)), "rank": "fused"})
	default:
		http.NotFound(w, r)
	}
}
