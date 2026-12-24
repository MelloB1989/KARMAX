package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// docStore is a GitLoom in memory: it finds every document whose tags match.
type docStore struct {
	mu   sync.Mutex
	docs map[string]map[string]any
}

func (d *docStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	q := r.URL.Query()
	out := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct{ Memories []map[string]any }
		_ = json.Unmarshal(body, &b)
		for _, m := range b.Memories {
			m["user_tags"], m["updated_at"] = m["tags"], time.Now().Unix()
			if days, rest, ok := strings.Cut(fmt.Sprint(m["ttl"]), "d"); ok {
				from := time.Now()
				if at, ok := m["occurred_at"].(float64); ok {
					from = time.Unix(int64(at), 0)
				}
				n, _ := strconv.Atoi(days)
				more, _ := time.ParseDuration(rest)
				m["expires_at"] = from.Add(time.Duration(n)*24*time.Hour + more).Unix()
			}
			d.docs[m["path"].(string)] = m
		}
		out(map[string]any{"written": len(b.Memories)})
	case r.Method == http.MethodDelete:
		for _, p := range strings.Split(q.Get("path"), ",") {
			delete(d.docs, p)
		}
		out(map[string]any{"status": "accepted"})
	case strings.HasPrefix(r.URL.Path, "/v1/memories") && q.Get("path") != "":
		if m, ok := d.docs[q.Get("path")]; ok {
			out(m)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		out(map[string]any{"error": map[string]any{"code": "not_found", "message": "none"}})
	default:
		var ask struct{ Tags []string }
		_ = json.Unmarshal(body, &ask)
		for _, t := range q["tags"] {
			ask.Tags = append(ask.Tags, strings.Split(t, ",")...)
		}
		hits := []any{}
		for _, p := range slices.Sorted(maps.Keys(d.docs)) {
			has := fmt.Sprint(d.docs[p]["tags"])
			if len(ask.Tags) > 0 && !slices.ContainsFunc(ask.Tags, func(t string) bool { return strings.Contains(has, t) }) {
				continue
			}
			m := maps.Clone(d.docs[p])
			m["score"] = 0.5
			hits = append(hits, m)
		}
		out(map[string]any{"memories": hits, "rank": "fused"})
	}
}

// split is a sentence of these sessions as its subject and the rest.
func split(s string) (string, string) {
	for _, w := range []string{" opens at ", " is shut", " belongs to "} {
		if a, b, ok := strings.Cut(s, w); ok {
			return a, strings.TrimSpace(w + strings.TrimSuffix(b, "."))
		}
	}
	return s, s
}

// everyday is a model for the Harbour Supplies sessions: it takes each line
// that starts with "remember:" for a fact, and a fact of the same subject and
// another ending for its update.
type everyday struct {
	mu    sync.Mutex
	calls map[string]int
}

func (e *everyday) ask(_ context.Context, key, prompt string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls[key]++
	if key == "memory-facts" {
		i := strings.LastIndex(prompt, "NOTE:")
		note := strings.TrimSpace(prompt[i+len("NOTE:"):])
		_, note, _ = strings.Cut(note, " ") // its number
		about, val := split(note)
		b, _ := json.Marshal(map[string]any{"note": "facts", "facts": []any{map[string]any{"fact": note, "about": about, "matter": "state",
			"value": val, "asked": []string{"What about " + about + "?"}, "kind": "stated", "until": "", "from": []int{1}}}})
		return string(b), nil
	}
	facts := []any{}
	for _, l := range strings.Split(prompt, "\n") {
		if _, f, ok := strings.Cut(l, "remember: "); ok {
			f, ends, _ := strings.Cut(f, " | until ")
			facts = append(facts, map[string]any{"fact": f, "basis": "said", "ends": ends})
		}
	}
	b, _ := json.Marshal(map[string]any{"facts": facts})
	return string(b), nil
}

func (e *everyday) decide(_ context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error) {
	raw, _ := json.Marshal(state)
	var all map[string]json.RawMessage
	_ = json.Unmarshal(raw, &all)
	held := map[string]struct{ Text string }{}
	for k, v := range all {
		var h struct{ Text string }
		if json.Unmarshal(v, &h) == nil {
			held[k] = h
		}
	}
	var facts []struct{ Ends string }
	_ = json.Unmarshal(all["facts"], &facts)
	words := func(s string) string { return strings.Join(strings.Fields(s)[:min(3, len(strings.Fields(s)))], " ") }
	out := &loopkit.Decision{Answers: map[string]loopkit.Answer{}}
	if _, ok := qs["pair"]; ok { // the second question of a mark: can both be so?
		var a, b string
		_ = json.Unmarshal(all["sentence_a"], &a)
		_ = json.Unmarshal(all["sentence_b"], &b)
		pick := "both"
		if a != b && words(a) == words(b) {
			pick = "one"
		}
		out.Answers["pair"] = loopkit.Answer{Choice: pick, Probabilities: map[string]float64{pick: 0.95}}
		return out, nil
	}
	for name := range qs {
		pick := "keep"
		switch h, isHeld := held["held_"+name]; {
		case len(facts) > 0 && name < fmt.Sprint(len(facts)) && facts[name[0]-'0'].Ends != "":
			pick = "until"
		case !isHeld:
		case words(h.Text) == words(held["new_fact"].Text) && h.Text != held["new_fact"].Text:
			pick = "updates"
		case h.Text == held["new_fact"].Text:
			pick = "same"
		default:
			pick = unrelated
		}
		out.Answers[name] = loopkit.Answer{Choice: pick, Probabilities: map[string]float64{pick: 0.95}}
	}
	return out, nil
}

// Capture, the memory rules and packs together, over a restart, for a made-up
// company: Harbour Supplies.
func TestCaptureFactsAndPacksTogether(t *testing.T) {
	for _, mode := range []string{"mark", "1"} {
		t.Run(mode, func(t *testing.T) {
			setPacks(t)
			for k, v := range map[string]string{"KARMAX_MEMORY_CAPTURE": "1", "KARMAX_MEMORY_FACTS": mode, "KARMAX_MEMORY_OUTBOX": "1", "KARMAX_MEMORY_RECONCILE": ""} {
				t.Setenv(k, v)
			}
			remote := &docStore{docs: map[string]map[string]any{}}
			srv := httptest.NewServer(remote)
			t.Cleanup(srv.Close)
			st, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { st.Close() })
			home := t.TempDir()
			now := time.Now().Add(-3 * time.Hour)
			model := &everyday{calls: map[string]int{}}
			ctx := context.Background()

			type running struct {
				rt   *KarmaxRuntime
				f    *memory.ManagerFactory
				m    *memory.Manager
				pass func()
			}
			start := func() running {
				t.Helper()
				f := memory.NewFactory(filepath.Join(home, "memory"), st, zap.NewNop())
				f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: packAgent})
				rt, _ := packRig(t, st, f)
				rt.loopDefaultAgent = packAgent
				t.Setenv("HOME", home)
				h := rt.newMemoryHost(model.decide)
				h.now, h.ask = func() time.Time { return now }, model.ask
				jobs := h.jobs()
				i := slices.IndexFunc(jobs, func(j job) bool { return j.every == captureEvery })
				if i < 0 {
					t.Fatal("nothing captures")
				}
				return running{rt, f, h.manager(), func() { jobs[i].do(ctx); now = now.Add(20 * time.Minute) }}
			}
			hear := func(r running, id, text string) {
				t.Helper()
				endedSession(t, id, now.Add(-time.Minute), text)
				r.pass()
				if err := r.f.FlushOutbox(ctx); err != nil {
					t.Fatal(err)
				}
			}
			said := func(r running, q string) string {
				t.Helper()
				got, err := r.m.Recall(ctx, memory.Query{Text: q}, memory.Asker{Operator: true})
				if err != nil {
					t.Fatal(err)
				}
				var b strings.Builder
				for _, x := range got.Results {
					b.WriteString(x.Entry.Content + "\n")
				}
				return b.String()
			}

			r := start()
			if _, err := r.rt.workRecord().SetMapping(ctx, work.DirKey("/work/app"), "harbour"); err != nil {
				t.Fatal(err)
			}
			task := asked(t, r.rt, "1", "chat-op")
			item := itemFor(t, st, task, "The roof of the depot", "chat-op")
			if _, err := r.m.Save(ctx, memory.MemoryEntry{Content: "The loading dock opens at seven.", Category: "context", Pinned: true, OccurredAt: now.Add(-time.Hour),
				Tags: append(pack.Tags(&work.Item{ID: item}, "", nil), memory.TagPinned), Source: memory.Source{Channel: "test", Chat: "chat-op", Person: "chat-op", Operator: true, MessageID: "m0", At: now.Add(-time.Hour)}}); err != nil {
				t.Fatal(err)
			}
			hear(r, "s1", "remember: The spare key belongs to Asha.")
			hear(r, "s2", "remember: The quay gate is shut. | until "+now.AddDate(0, 0, 20).Format(time.DateOnly))
			if gate := said(r, "Is the quay gate shut?"); !strings.Contains(gate, "The quay gate is shut.") {
				t.Errorf("the gate: %q", gate)
			}
			var notes int
			if err := st.DB().QueryRow("SELECT COUNT(*) FROM work_notes WHERE doc LIKE '%quay gate%'").Scan(&notes); err != nil {
				t.Fatal(err)
			}
			remote.mu.Lock()
			for p := range remote.docs {
				if strings.Contains(p, "-until-") {
					notes++
				}
			}
			remote.mu.Unlock()
			if notes != 1 {
				t.Errorf("the gate's end is kept %d times", notes)
			}
			// A task's pack has its notes; every part of one has the memories too.
			full := func(r running) string {
				t.Helper()
				p, err := pack.New(r.rt.workRecord(), r.m, pack.Options{Parts: pack.Every}).Build(ctx,
					pack.Session{ID: task.SessionKey, Kind: work.Task, Asker: memory.Asker{Operator: true}, AllCompanies: true, Item: item})
				if err != nil {
					t.Fatal(err)
				}
				return p.Text
			}
			ladder := func(end *time.Time) memory.MemoryEntry {
				return memory.MemoryEntry{Content: "The long ladder is lent out.", Category: "context", OccurredAt: now, ExpiresAt: end, EndsApart: end != nil,
					Source: memory.Source{Channel: "test", Chat: "chat-op", Person: "chat-op", Operator: true, Item: item, MessageID: "m" + now.String(), At: now}}
			}
			end := time.Now().Add(100 * time.Hour)
			if _, err := r.m.AddNote(ctx, ladder(&end)); err != nil {
				t.Fatal(err)
			}
			if before := r.rt.taskWithPack(ctx, task, "go"); !strings.Contains(before, "The roof of the depot") || !strings.Contains(before, "The long ladder is lent out.") {
				t.Errorf("the first pack: %s", before)
			}
			if before := full(r); !strings.Contains(before, "opens at seven") {
				t.Errorf("the first pack in full: %s", before)
			}
			r.f.StopAll()

			r = start()
			r.pass() // the same sessions, read again by a new start
			hear(r, "s3", "remember: The loading dock opens at six.")
			hear(r, "s4", "remember: The quay gate is shut.")
			hear(r, "s5", "remember: The spare key belongs to Asha.") // told again
			check := func(r running, when string) {
				t.Helper()
				dock := said(r, "When does the loading dock open?")
				for _, l := range strings.Split(dock, "\n") {
					if strings.Contains(l, "opens at seven") && !strings.Contains(l, "Earlier") {
						t.Errorf("%s: what is old is told as if it were so: %q", when, l)
					}
				}
				if !strings.Contains(dock, "opens at six") {
					t.Errorf("%s: the new time is not told: %q", when, dock)
				}
				if n := strings.Count(said(r, "Whose is the spare key?"), "The spare key belongs to Asha."); n != 1 {
					t.Errorf("%s: the key is told %d times", when, n)
				}
				if n := strings.Count(said(r, "Is the quay gate shut?"), "The quay gate is shut."); n != 1 {
					t.Errorf("%s: the gate is told %d times", when, n)
				}
				remote.mu.Lock()
				defer remote.mu.Unlock()
				for p, d := range remote.docs {
					end, ends := d["expires_at"].(int64)
					if strings.Contains(fmt.Sprint(d["content"]), "quay gate") && ends && time.Until(time.Unix(end, 0)) < 50*365*24*time.Hour {
						t.Errorf("%s: %s still ends, though it was told for good", when, p)
					}
				}
			}
			check(r, "after the news")
			r.f.StopAll()
			r = start()
			check(r, "after another start")
			after := full(r)
			if mode == "mark" && !strings.Contains(after, "The loading dock opens at seven") {
				t.Errorf("the pack in full: %s", after)
			}
			for _, l := range strings.Split(after, "\n") {
				if strings.Contains(l, "opens at seven") && !strings.Contains(l, "Earlier") {
					t.Errorf("the pack tells what is old as if it were so: %q", l)
				}
			}
			if _, err := r.m.Save(ctx, ladder(nil)); err != nil { // for good now
				t.Fatal(err)
			}
			if err := r.f.FlushOutbox(ctx); err != nil {
				t.Fatal(err)
			}
			if after := r.rt.taskWithPack(ctx, task, "go"); strings.Contains(after, "until") && strings.Contains(after, "ladder") {
				t.Errorf("the pack still has the note: %s", after)
			}
			if n := strings.Count(said(r, "Where is the long ladder?"), "The long ladder is lent out."); n != 1 {
				t.Errorf("the ladder is told %d times", n)
			}
			// And back: what is held for good ends with a later note.
			e := ladder(&end)
			e.OccurredAt = time.Now()
			if _, err := r.m.AddNote(ctx, e); err != nil {
				t.Fatal(err)
			}
			if err := r.f.FlushOutbox(ctx); err != nil {
				t.Fatal(err)
			}
			r.f.StopAll()
			r = start()
			remote.mu.Lock()
			for p, d := range remote.docs {
				stays := d["expires_at"] == nil || time.Unix(d["expires_at"].(int64), 0).After(end.Add(25*time.Hour))
				if strings.Contains(fmt.Sprint(d["content"]), "long ladder") && stays {
					t.Errorf("%s has the ladder for good: %v", p, d)
				}
			}
			remote.mu.Unlock()
			r.f.StopAll()
		})
	}
}
