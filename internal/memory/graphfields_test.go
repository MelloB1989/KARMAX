package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// loomDoc is a memory of the made-up store.
type loomDoc struct {
	path, title, summary       string
	occurred, created, updated time.Time
	content                    string
	tags                       []string
}

// datedLoom is a store with a graph, a tree and a listing by update time.
type datedLoom struct {
	mu        sync.Mutex
	docs      []loomDoc
	shown     map[string]bool // in the graph; nil is all
	exclusive bool            // until leaves its own second out
	listing   func(call int, r *http.Request) (status int)
	calls     int
}

func (l *datedLoom) listed() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

func (l *datedLoom) handle(w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	switch {
	case r.URL.Path == "/v1/graph":
		l.mu.Lock()
		defer l.mu.Unlock()
		nodes := []any{map[string]any{"path": "facts", "kind": "dir"}}
		for _, d := range l.docs {
			if l.shown == nil || l.shown[d.path] {
				nodes = append(nodes, map[string]any{"path": d.path, "kind": "file", "tier": "facts", "title": d.title})
			}
		}
		writeJSON(w, map[string]any{"nodes": nodes})
	case r.URL.Path == "/v1/tree":
		l.mu.Lock()
		defer l.mu.Unlock()
		var leaves []any
		for _, d := range l.docs {
			leaves = append(leaves, map[string]any{"path": d.path, "tier": "facts", "summary": d.summary})
		}
		writeJSON(w, map[string]any{"tree": map[string]any{"path": "", "children": leaves}})
	case r.URL.Path == "/v1/retrieve":
		l.mu.Lock()
		l.calls++
		call, hook := l.calls, l.listing
		docs := slices.Clone(l.docs)
		l.mu.Unlock()
		if hook != nil {
			if status := hook(call, r); status != 0 {
				http.Error(w, `{"error":"it broke at `+docs[0].path+`"}`, status)
				return true
			}
		}
		until, _ := time.Parse(time.RFC3339, q.Get("until"))
		limit, _ := strconv.Atoi(q.Get("limit"))
		folders := strings.Split(q.Get("paths"), ",")
		slices.SortStableFunc(docs, func(a, b loomDoc) int { return b.updated.Compare(a.updated) })
		out := []any{}
		for _, d := range docs {
			if !until.IsZero() && (d.updated.After(until) || l.exclusive && d.updated.Equal(until)) ||
				q.Get("paths") != "" && !slices.Contains(folders, path.Dir(d.path)) || len(out) == min(limit, listCap) {
				continue
			}
			m := map[string]any{"path": d.path, "tier": "facts", "content": cmp.Or(d.content, d.summary), "user_tags": d.tags, "tags": append([]string{"guessed"}, d.tags...)}
			for k, t := range map[string]time.Time{"occurred_at": d.occurred, "created_at": d.created, "updated_at": d.updated} {
				if !t.IsZero() {
					m[k] = t.Unix()
				}
			}
			out = append(out, m)
		}
		writeJSON(w, map[string]any{"memories": out})
	default:
		return false
	}
	return true
}

func waitFor(t *testing.T, d time.Duration) {
	t.Helper()
	was := graphDatesWait
	graphDatesWait = d
	t.Cleanup(func() { graphDatesWait = was })
}

func nodesOf(t *testing.T, m *Manager) map[string]GraphNode {
	t.Helper()
	g, err := m.As(TheOperator).Graph(context.Background(), 1200)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]GraphNode{}
	for _, n := range g.Nodes {
		out[n.ID] = n
	}
	return out
}

// walked waits for the walk under way, if there is one.
func walked(m *Manager) {
	d := &m.remote.dates
	d.mu.Lock()
	done := d.walking
	d.mu.Unlock()
	if done != nil {
		<-done
	}
}

func undated(nodes map[string]GraphNode) (n int) {
	for _, x := range nodes {
		if x.At == "" {
			n++
		}
	}
	return n
}

func may(day int) time.Time { return time.Date(2026, 5, day, 9, 30, 0, 0, time.UTC) }

func TestGraphDatesAreWhenAMemoryWasTold(t *testing.T) {
	soon := time.Now().Add(48 * time.Hour).Truncate(time.Second)
	tidied := may(28) // one run wrote all of them
	l := &datedLoom{docs: []loomDoc{
		{path: "facts/context/a.md", occurred: time.Date(1990, 3, 1, 12, 0, 0, 0, time.UTC), created: may(2), updated: tidied},
		{path: "facts/context/b.md", created: may(3), updated: tidied},
		{path: "facts/context/c.md", updated: tidied},
		{path: "facts/context/d.md", occurred: soon, created: may(4), updated: tidied},
		{path: "facts/context/e.md", occurred: soon, created: soon, updated: tidied},
		{path: "facts/context/f.md", occurred: may(5), updated: tidied},
		{path: "facts/context/g.md", occurred: tidied, created: tidied, updated: tidied, tags: []string{"merged"}},
		{path: "facts/context/h.md", occurred: tidied, created: tidied, updated: tidied, tags: []string{"merged"}},
		{path: "facts/people/ada/facts.md", created: tidied, updated: tidied},
		{path: "facts/context/i.md", occurred: may(6), created: may(6), updated: tidied},
	}}
	m, db := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	record := func(path string, s Source) {
		t.Helper()
		if err := db.AddMemorySources(sourceRows("test-ns", path, fmt.Sprint(s.At), s, time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	chat := func(at time.Time) Source { return ChatSource("chat", "acc", "room", "ada", "1", at) }
	record("facts/context/h.md", chat(may(7)))
	record("facts/context/h.md", chat(may(9)))
	record("facts/context/h.md", chat(may(8)))
	record("facts/context/h.md", chat(soon))
	record("facts/context/i.md", Source{Channel: "loop:tidy", Operator: true, Audience: AudienceOperator, At: tidied})

	nodes := nodesOf(t, m)
	for name, want := range map[string]string{
		"context/a": "2026-05-02T09:30:00Z", // not the day it is about, nor when it was tidied
		"context/b": "2026-05-03T09:30:00Z", // none told: when it was made
		"context/c": "",                     // only an update time, which tidying moves
		"context/d": "2026-05-04T09:30:00Z", // about a day to come
		"context/e": "",
		"context/f": "",                     // only the day it is about
		"context/g": "",                     // a merge wrote it, and nobody is recorded
		"context/h": "2026-05-09T09:30:00Z", // the newest telling recorded
		"context/i": "2026-05-06T09:30:00Z", // a loop tells nothing
		// A move into the folder made the document.
		"people/ada/facts": "",
	} {
		if got := nodes["facts/"+name+".md"].At; got != want {
			t.Errorf("%s: at %q, want %q", name, got, want)
		}
	}
}

func TestGraphSubjects(t *testing.T) {
	for _, c := range []struct {
		path string
		tags []string
		want string
	}{
		{"facts/people/ada-example/profile.md", nil, "ada example"},
		{"facts/people/ada-example/facts-part-2.md", nil, "ada example"},
		{"facts/people/ada-example.md", nil, "ada example"},
		{"facts/projects/atlas.md", nil, "atlas"},
		{"facts/projects/atlas-part-3.md", nil, "atlas"},
		{"facts/projects/atlas/2026-10.md", nil, "atlas"},
		{"facts/projects/2026-10.md", nil, ""},
		{"facts/answers/ada/birthday-1a2b3c4d.md", nil, "ada"},
		{"incidents/2026/10/answers/ada/trip-1a2b3c4d.md", nil, "ada"},
		{"facts/answers/it/is-1a2b3c4d.md", nil, ""},
		{"facts/answers/1a2b3c4d.md", nil, ""},
		{"facts/context/greenhouse.md", nil, ""},
		{"facts/context/greenhouse.md", []string{"garden", "Greenhouse"}, "greenhouse"},
		{"facts/context/greenhouse.md", []string{"garden"}, ""},
		{"facts/context/project.md", []string{"project"}, ""},
		{"incidents/2026/10/greenhouse-until-2026-10-31.md", []string{"greenhouse"}, "greenhouse"},
		{"facts/context/tidy/2026-10.md", []string{"loop", "tidy", "2026-10"}, ""},
		{"facts/context/2026-10.md", []string{"2026-10"}, ""},
		{"skills/howto/bake.md", []string{"bake"}, ""},
		{"rules/operator.md", []string{"profile"}, ""},
	} {
		if got := subjectAt(c.path, c.tags); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.path, c.tags, got, c.want)
		}
	}
	for _, c := range []struct {
		category, tags, want string
	}{
		{"project", `["project","Atlas"]`, "atlas"},
		{"context", `["boundary:home","person:ada","Green-House"]`, "green house"},
		{"context", `["high","context"]`, ""},
		{"context", ``, ""},
		{"log", `["tidy"]`, ""},
		{"context", `["loop","tidy"]`, ""},
		{"howto", `["bake"]`, ""},
	} {
		got := localManager(t).As(TheOperator).Filed([]store.StoredMemoryEntry{{ID: "x", Category: c.category, Tags: c.tags}})
		if got[0].Subject != c.want || got[0].At != "" {
			t.Errorf("row %s %s: %+v, want %q and no date", c.category, c.tags, got[0], c.want)
		}
	}
}

// What the store's own tagging adds is a guess, and no subject: such a node is
// drawn under its folder.
func TestGraphSubjectComesFromTheCallersTags(t *testing.T) {
	l := &datedLoom{docs: []loomDoc{
		{path: "facts/context/guessed.md", created: may(1), updated: may(1)},
		{path: "facts/context/fern.md", created: may(1), updated: may(1), tags: []string{"Fern"}},
	}}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	nodes := nodesOf(t, m)
	if n := nodes["facts/context/guessed.md"]; n.Subject != "context" || n.At == "" {
		t.Errorf("a date and the folder for a subject: %+v", n)
	}
	if n := nodes["facts/context/fern.md"]; n.Subject != "fern" {
		t.Errorf("its own tag: %+v", n)
	}
}

func TestTheGraphComesWithoutDates(t *testing.T) {
	doc := loomDoc{path: "facts/people/ada.md", title: "Ada", summary: "Ada keeps bees.", created: may(1), updated: may(1)}
	for name, slow := range map[string]bool{"it fails": false, "it is slow": true} {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			l := &datedLoom{docs: []loomDoc{doc}, listing: func(int, *http.Request) int {
				if slow {
					<-release
					return 0
				}
				return http.StatusBadRequest
			}}
			m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
			waitFor(t, 50*time.Millisecond)
			began := time.Now()
			n := nodesOf(t, m)[doc.path]
			if took := time.Since(began); took > 5*time.Second {
				t.Errorf("held up for %v", took)
			}
			if !reflect.DeepEqual(n, GraphNode{ID: doc.path, Title: "Ada", Content: doc.summary, Category: "facts", Subject: "ada"}) {
				t.Errorf("the node is %+v", n)
			}
			if ok, _ := m.remote.status(); !ok {
				t.Error("the store counts as down for want of dates")
			}
			close(release)
			walked(m)
			if slow {
				if n := nodesOf(t, m)[doc.path]; n.At == "" {
					t.Error("what came late is not kept for the next request")
				}
			}
		})
	}
}

func TestAForgottenMemoryIsToldNoMoreOf(t *testing.T) {
	l := &datedLoom{docs: []loomDoc{
		{path: "facts/people/ada.md", title: "Ada", summary: "Ada keeps bees.", created: may(1), updated: may(1)},
		{path: "facts/people/grace.md", title: "Grace", summary: "Grace sails.", created: may(2), updated: may(2)},
	}}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/v1/memories" {
			writeJSON(w, map[string]any{"path": "facts/people/ada.md", "content": "Ada keeps bees."})
			return true
		}
		return l.handle(w, r)
	}).URL)
	if n := nodesOf(t, m)["facts/people/ada.md"]; n.At == "" || n.Subject == "" {
		t.Fatalf("before: %+v", n)
	}
	if err := m.Forget(WithEveryMemory(context.Background()), "facts/people/ada.md"); err != nil {
		t.Fatal(err)
	}
	nodes := nodesOf(t, m)
	if n := nodes["facts/people/ada.md"]; n.At != "" || n.Subject != "" {
		t.Errorf("the store still lists it, and the graph tells %+v", n)
	}
	if n := nodes["facts/people/grace.md"]; n.At == "" || n.Subject != "grace" {
		t.Errorf("the other one: %+v", n)
	}
}

func TestOthersSeeNothingOfTheRules(t *testing.T) {
	l := &datedLoom{docs: []loomDoc{{path: PersonPath("ada", PartRules), created: may(1), updated: may(1)}, {path: PersonPath("ada", PartProfile), created: may(1), updated: may(1)}}}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	g, err := m.As(Asker{}).Graph(context.Background(), 1200)
	if err != nil || len(g.Nodes) != 1 || g.Nodes[0].ID != PersonPath("ada", PartProfile) {
		t.Errorf("%+v, %v", g, err)
	}
}

func many(n int, at func(i int) time.Time) []loomDoc {
	docs := make([]loomDoc, n)
	for i := range docs {
		docs[i] = loomDoc{path: fmt.Sprintf("facts/f%02d/n%d.md", i%60, i), title: "n", summary: "n", created: may(1), updated: at(i)}
	}
	return docs
}

func oldest(docs []loomDoc, n int) map[string]bool {
	out := map[string]bool{}
	for _, d := range docs[len(docs)-n:] {
		out[d.path] = true
	}
	return out
}

// The store's graph holds the 1200 oldest, which the newest-first listing
// brings last; the nodes come from the whole tree now and the newest told are
// the ones kept, so none of those shown is left undated.
func TestEveryShownMemoryGetsItsDate(t *testing.T) {
	apart := func(i int) time.Time { return may(28).Add(-time.Duration(i) * time.Minute) }
	for _, c := range []struct {
		name          string
		docs          []loomDoc
		exclusive     bool
		first, second int // undated
	}{
		{"1200 in all", many(1200, apart), false, 0, 0},
		{"of 4000", many(4000, apart), false, 0, 0},
		{"of 4000, until leaves its second out", many(4000, apart), true, 0, 0},
		{"of 7000", many(7000, apart), false, 0, 0},
		// No listing by time gets past that second, so they are found by folder.
		{"of 3000 written in one second", many(3000, func(int) time.Time { return may(28) }), false, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			waitFor(t, time.Minute) // for the whole walk
			l := &datedLoom{docs: c.docs, shown: oldest(c.docs, 1200), exclusive: c.exclusive}
			m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
			first := undated(nodesOf(t, m))
			calls := l.listed()
			second := undated(nodesOf(t, m))
			again := l.listed() - calls
			third := l.listed()
			nodesOf(t, m)
			third = l.listed() - third
			t.Logf("undated: first %d in %d calls, second %d in %d, third look %d calls", first, calls, second, again, third)
			if first != c.first || second != c.second {
				t.Errorf("undated: first %d, second %d; want %d and %d", first, second, c.first, c.second)
			}
			if calls > graphWalkCalls || again > graphWalkCalls {
				t.Errorf("%d and %d calls, over %d", calls, again, graphWalkCalls)
			}
			if third != 1 {
				t.Errorf("a look with everything held took %d listings, want 1", third)
			}
		})
	}
}

func inFolders(folders int, docs []loomDoc) []loomDoc {
	for i := range docs {
		docs[i].path = fmt.Sprintf("facts/f%d/n%d.md", i%folders, i)
	}
	return docs
}

// A folder of more than one call lists is read to its end once, whether that
// brings all of it or not.
func TestABigFolderIsReadOnce(t *testing.T) {
	second := func(int) time.Time { return may(20) }
	newer := many(5200, func(i int) time.Time { return may(28).Add(-time.Duration(i) * time.Minute) })
	apart := inFolders(1, many(700, func(i int) time.Time { return may(10).Add(-time.Duration(i) * time.Minute) }))
	for _, c := range []struct {
		name  string
		docs  []loomDoc
		shown int
		never int // of one second, past the first 200 of their folder
	}{
		{"1200 of one second in 4 folders", inFolders(4, many(1200, second)), 1200, 400},
		{"700 in one folder, past the reach of a walk", append(newer, apart...), 700, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			waitFor(t, time.Minute)
			l := &datedLoom{docs: c.docs, shown: oldest(c.docs, c.shown)}
			m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
			var calls []int
			none := 0
			for range 4 {
				was := l.listed()
				none = undated(nodesOf(t, m))
				calls = append(calls, l.listed()-was)
			}
			t.Logf("calls %v, %d never dated", calls, none)
			if none != c.never || calls[2] != 1 || calls[3] != 1 || max(calls[0], calls[1]) > graphWalkCalls {
				t.Errorf("calls %v and %d undated, want 1 call from the third look on and %d undated", calls, none, c.never)
			}
			l.mu.Lock() // one of the last is told again
			at := len(l.docs) - 1
			l.docs[at].created, l.docs[at].updated = may(29), may(29)
			l.mu.Unlock()
			if got := nodesOf(t, m)[c.docs[at].path].At; got != "2026-05-29T09:30:00Z" {
				t.Errorf("at %q after a new write", got)
			}
		})
	}
}

// The first look is not held up, and the walk it began serves the second.
func TestTheSecondLookIsComplete(t *testing.T) {
	waitFor(t, 50*time.Millisecond)
	docs := many(4000, func(i int) time.Time { return may(28).Add(-time.Duration(i) * time.Minute) })
	release := make(chan struct{})
	l := &datedLoom{docs: docs, shown: oldest(docs, 1200), listing: func(int, *http.Request) int { <-release; return 0 }}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	if n := undated(nodesOf(t, m)); n != 1200 {
		t.Fatalf("%d undated before any listing came", n)
	}
	nodesOf(t, m) // joins the walk under way
	close(release)
	walked(m)
	calls := l.listed()
	if calls > graphWalkCalls {
		t.Errorf("two requests at once made %d calls", calls)
	}
	waitFor(t, time.Minute)
	if n := undated(nodesOf(t, m)); n != 0 || l.listed() != calls+1 {
		t.Errorf("second look: %d undated, %d calls more", n, l.listed()-calls)
	}
}

func TestAMemoryToldSinceGetsItsNewDate(t *testing.T) {
	waitFor(t, time.Minute)
	docs := many(700, func(i int) time.Time { return may(20).Add(-time.Duration(i) * time.Minute) })
	l := &datedLoom{docs: docs}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	nodesOf(t, m)
	l.mu.Lock()
	l.docs[650].created, l.docs[650].updated = may(27), may(27)
	l.mu.Unlock()
	if got := nodesOf(t, m)[docs[650].path].At; got != "2026-05-27T09:30:00Z" {
		t.Errorf("at %q after it was told again", got)
	}
}

// A walk that broke off before it met the last one leaves a gap, which the
// next one fills.
func TestABrokenWalkLeavesNoGap(t *testing.T) {
	waitFor(t, time.Minute)
	docs := many(1000, func(i int) time.Time { return may(10).Add(-time.Duration(i) * time.Minute) })
	l := &datedLoom{docs: docs}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	nodesOf(t, m)
	l.mu.Lock()
	for i := range 600 { // all told again, more than two pages of them
		l.docs[i].created, l.docs[i].updated = may(20), may(20).Add(-time.Duration(i)*time.Minute)
	}
	broke := l.calls + 2
	l.listing = func(call int, _ *http.Request) int {
		if call == broke {
			return http.StatusBadRequest
		}
		return 0
	}
	l.mu.Unlock()
	nodesOf(t, m)
	nodes := nodesOf(t, m)
	for i := range 600 {
		if got := nodes[docs[i].path].At; got != "2026-05-20T09:30:00Z" {
			t.Fatalf("memory %d keeps its old date %q", i, got)
		}
	}
}

// More was told since than one walk reads: no old date is passed off as new.
func TestAWalkThatCannotReachTheLastOneStartsAnew(t *testing.T) {
	waitFor(t, time.Minute)
	docs := many(6000, func(i int) time.Time { return may(10).Add(-time.Duration(i) * time.Minute) })
	l := &datedLoom{docs: docs, shown: oldest(docs, 1200)}
	m, _ := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	nodesOf(t, m)
	nodesOf(t, m)
	l.mu.Lock()
	for i := range l.docs {
		l.docs[i].created, l.docs[i].updated = may(20), may(20).Add(-time.Duration(i)*time.Minute)
	}
	l.mu.Unlock()
	for look := range 2 {
		none := 0
		for id, n := range nodesOf(t, m) {
			if n.At == "" {
				none++
			} else if n.At != "2026-05-20T09:30:00Z" {
				t.Fatalf("look %d: %s keeps its old date %q", look, id, n.At)
			}
		}
		if look == 1 && none > 0 {
			t.Errorf("%d undated on the second look", none)
		}
	}
}

// A correction is a telling, and a loop, a timer or a job that rewords a memory tells nothing.
func TestACorrectedMemoryHasTheDateOfItsCorrection(t *testing.T) {
	const handle, text = "facts/context/bees.md", "Ada keeps bees."
	told := ChatSource("chat", "acc", "room", "ada", "1", may(3))
	loop := WithSource(context.Background(), Internal("loop:tidy"))
	page := WithSource(context.Background(), Correction())
	// Set in the chat on 10 May, and fired since.
	set := CarrySource(WithSource(context.Background(), ChatSource("chat", "acc", "room", "ada", "2", may(10))), nil)
	fired := func(evt bus.Event) context.Context { return WithSource(context.Background(), SourceOf(evt)) }
	timer := fired(bus.NewEvent(bus.EventTimerFired, "a", set))
	job := fired(bus.NewEvent(bus.EventScheduledJob, "a", map[string]any{"job_id": "once:a:b", "payload": set}))
	nobodys := fired(bus.NewEvent(bus.EventTimerFired, "a", map[string]any{"source": "self.remind"}))
	session := WithSource(context.Background(), SourceFrom(timer).Asker().Source())
	handed := fired(bus.NewEvent(bus.EventDelegationDone, "a", CarrySource(timer, nil)))
	asked := fired(bus.NewEvent(bus.EventDelegationDone, "a", set))
	for name, c := range map[string]struct {
		ctx       context.Context
		recorded  bool
		corrected bool
	}{
		"on the review page":              {page, true, true},
		"on the review page, no record":   {page, false, true},
		"by a loop, in the chat's record": {loop, true, false},
		"by a timer set in a chat":        {timer, true, false},
		"by a job set in a chat":          {job, true, false},
		"by a timer that names no chat":   {nobodys, true, false},
		"by a session on that timer":      {session, true, false},
		"by what that timer delegated":    {handed, true, false},
		"by what a chat delegated":        {asked, true, true},
	} {
		check := func(t *testing.T, began time.Time, at string) {
			t.Helper()
			got, _ := time.Parse(time.RFC3339, at)
			if c.corrected && got.Before(began) || !c.corrected && !got.Equal(may(3)) {
				t.Errorf("at %q", at)
			}
		}
		t.Run(name+", local", func(t *testing.T) {
			m := localManager(t)
			row := store.StoredMemoryEntry{ID: "row", Namespace: "test-ns", Content: text, CreatedAt: may(1)}
			if err := m.db.InsertMemoryEntry(row); err != nil {
				t.Fatal(err)
			}
			if c.recorded {
				m.recordSource("row", text, told)
			}
			began := time.Now().Truncate(time.Second)
			for _, words := range []string{"Ada keeps goats.", text} { // and back to the first words
				if _, err := m.Correct(WithEveryMemory(c.ctx), "row", words); err != nil {
					t.Fatal(err)
				}
				check(t, began, m.As(TheOperator).Filed([]store.StoredMemoryEntry{row})[0].At)
			}
		})
		t.Run(name+", GitLoom", func(t *testing.T) {
			l := &datedLoom{docs: []loomDoc{{path: handle, summary: text, created: may(1), updated: may(3)}}}
			m, _ := managerWithGitLoom(t, fakeGitLoom(t, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/v1/memories" {
					return l.handle(w, r)
				}
				writeJSON(w, map[string]any{"path": handle, "content": text, "created_at": may(1).Unix(), "updated_at": may(3).Unix()})
				return true
			}).URL)
			if c.recorded {
				m.recordSource(handle, text, told)
			}
			began := time.Now().Truncate(time.Second)
			if _, err := m.Correct(WithEveryMemory(c.ctx), handle, "Ada keeps goats."); err != nil {
				t.Fatal(err)
			}
			check(t, began, nodesOf(t, m)[handle].At)
		})
	}
}

func TestLocalRowsAreDatedByTheirTelling(t *testing.T) {
	m := localManager(t)
	told := ChatSource("chat", "acc", "room", "ada", "1", may(3))
	if err := m.db.AddMemorySources(slices.Concat(sourceRows("test-ns", "told", "Ada keeps bees.", told, time.Now()),
		sourceRows("test-ns", "both", "Ada keeps bees.", told, time.Now()))); err != nil {
		t.Fatal(err)
	}
	made, rows := may(20), []store.StoredMemoryEntry{}
	for _, id := range []string{"told", "made", "merged", "both"} {
		e := store.StoredMemoryEntry{ID: id, CreatedAt: made.In(time.FixedZone("x", 19800))}
		if id == "merged" || id == "both" {
			e.Tags = `["bees","merged"]`
		}
		rows = append(rows, e)
	}
	var got []string
	for _, f := range m.As(TheOperator).Filed(rows) {
		got = append(got, f.At)
	}
	if want := []string{"2026-05-03T09:30:00Z", "2026-05-20T09:30:00Z", "", "2026-05-03T09:30:00Z"}; !slices.Equal(got, want) {
		t.Errorf("at %q, want %q", got, want)
	}
}

func TestTheGraphLogsNothingOfAMemory(t *testing.T) {
	core, logs := observer.New(zapcore.DebugLevel)
	l := &datedLoom{docs: []loomDoc{{path: "facts/people/ada-secret.md", title: "Ada secret", summary: "secret bees", updated: may(1), tags: []string{"secret"}}}}
	m, db := managerWithGitLoom(t, fakeGitLoom(t, l.handle).URL)
	m.log, m.remote.log = zap.New(core), zap.New(core)
	nodesOf(t, m)
	l.mu.Lock()
	l.listing = func(int, *http.Request) int { return http.StatusBadRequest }
	l.mu.Unlock()
	nodesOf(t, m)
	db.Close()
	nodesOf(t, m)
	m.As(TheOperator).Filed([]store.StoredMemoryEntry{{ID: "secret", Content: "secret", Tags: `["secret"]`}})
	if logs.Len() < 4 {
		t.Fatalf("only %d lines were logged", logs.Len())
	}
	for _, e := range logs.All() {
		line, _ := json.Marshal(e.ContextMap())
		if s := strings.ToLower(e.Message + string(line)); strings.Contains(s, "secret") || strings.Contains(s, "ada") {
			t.Errorf("logged: %s %s", e.Message, line)
		}
	}
}

// datesIn are the dates of the structured facts' documents that begin with a text.
func datesIn(t *testing.T, m *Manager, text string) (out []string) {
	t.Helper()
	f := m.rules()
	f.mu.Lock()
	sp, err := f.space(m.namespace)
	var paths []string
	if err == nil {
		for p, d := range sp.docs {
			var e MemoryEntry
			if json.Unmarshal([]byte(d.Entry), &e) == nil && strings.HasPrefix(e.Content, text) {
				paths = append(paths, p)
			}
		}
	}
	f.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	told, err := m.toldAt(paths, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		out = append(out, rfc3339(told[docKey(m.namespace, p)]))
	}
	return out
}

func TestAStructuredFactThatATimerRewordsKeepsItsDate(t *testing.T) {
	set := CarrySource(WithSource(context.Background(), direct("ana").Source()), nil)
	for name, c := range map[string]struct {
		by   Source
		want time.Time
	}{
		"a timer":  {SourceOf(bus.NewEvent(bus.EventTimerFired, "a", set)), dayOne.Add(10 * day)},
		"a person": {Internal("app"), dayOne.Add(20 * day)},
	} {
		b, h := movedHandle(t)
		b.later(10 * day)
		const text = "The staging host of Kite is cedar."
		if err := b.m.Update(WithEveryMemory(WithSource(context.Background(), c.by)), h, text); err != nil {
			t.Fatal(err)
		}
		if got, want := datesIn(t, b.m, text), []string{rfc3339(c.want)}; !slices.Equal(got, want) {
			t.Errorf("%s: dated %q, want %q", name, got, want)
		}
	}
}

// What a note ends is dated by its telling, not by the day the note is about.
func TestAFactThatANoteEndsHasTheDateOfTheTelling(t *testing.T) {
	b := newFacts(t, FactsTold, 0)
	b.say("ana", "team", host("alder", KindStated))
	b.later(10 * day)
	f, ends := b.m.rules(), b.now.Add(30*day)
	entry := MemoryEntry{Content: host("alder", KindStated).Text, CreatedAt: b.now, OccurredAt: dayOne.Add(5 * day), ExpiresAt: &ends,
		Source: ChatSource("chat", "acct", "team", "ana", "note", b.now)}
	if err := b.m.answersEnd(context.Background(), f, entry); err != nil {
		t.Fatal(err)
	}
	if got, want := datesIn(t, b.m, entry.Content), []string{rfc3339(b.now)}; !slices.Equal(got, want) {
		t.Errorf("dated %q, want %q", got, want)
	}
}
