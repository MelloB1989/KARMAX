package chatmemory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
	"github.com/MelloB1989/karmax/internal/sessionconsult"
)

// listener is a model that notes what it is shown and finds nothing in it.
type listener struct{ heard []string }

func (l *listener) Propose(_ context.Context, s Stretch) ([]Proposal, error) {
	for _, t := range s.Turns {
		l.heard = append(l.heard, strings.Trim(t.Text, "-"))
	}
	return nil, nil
}

func (l *listener) Judge(context.Context, []Proposal) ([]Verdict, error) { return nil, nil }

// placeRig is capture over transcripts it writes, restarted before each pass.
type placeRig struct {
	t   *testing.T
	dir string
	now time.Time
	kv  KV
	cur capCursors
	max int // characters read at once
}

func newPlaceRig(t *testing.T) *placeRig {
	return &placeRig{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC), kv: dayStore(t), cur: capCursors{}}
}

func (r *placeRig) path(dir, id string) string {
	return filepath.Join(r.dir, "projects", chatlog.Slug(dir), id+".jsonl")
}

// line is one turn, long enough that what a file is told by never reaches
// past the first and the last of them.
func (r *placeRig) line(id, turn string, at time.Time, text string) string {
	pad := strings.Repeat("-", markSize)
	b, err := json.Marshal(userLine(id, turn, dirAcme, at, pad+text+pad))
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b) + "\n"
}

func (r *placeRig) put(path, text string) {
	r.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Chtimes(path, r.now, r.now); err != nil {
		r.t.Fatal(err)
	}
}

// hears restarts KARMAX, runs a pass and says what the model was shown.
func (r *placeRig) hears() string {
	r.t.Helper()
	now := func() time.Time { return r.now }
	m := &listener{}
	c := NewCapturer(CaptureConfig{State: r.kv, MaxRead: r.max, MaxCalls: 1000, Now: now},
		&SessionSource{Config: sessionconsult.Config{ClaudeDir: r.dir, Now: now, Alive: func(int) bool { return false }}}, m, &onceMemory{}, r.cur, nil)
	if _, err := c.Run(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	r.now = r.now.Add(20 * time.Minute)
	return strings.Join(m.heard, "|")
}

func (r *placeRig) want(what, want string) {
	r.t.Helper()
	if got := r.hears(); got != want {
		r.t.Errorf("%s: the model was shown %q, want %q", what, got, want)
	}
}

// redated moves a turn's time to now without changing the file's length: a
// turn that is read again is then new to the cursor, and would be shown.
func (r *placeRig) redated(text string, was time.Time) string {
	r.t.Helper()
	b, a := was.UTC().Format(time.RFC3339Nano), r.now.UTC().Format(time.RFC3339Nano)
	if len(a) != len(b) || strings.Count(text, b) != 1 {
		r.t.Fatalf("cannot redate %q to %q", b, a)
	}
	return strings.Replace(text, b, a, 1)
}

func TestARestartGoesOnWhereAFileWasLeft(t *testing.T) {
	r := newPlaceRig(t)
	p := r.path(dirAcme, "s1")
	at := func(m int) time.Time { return r.now.Add(time.Duration(m) * time.Minute) }
	two := at(-20)
	text := r.line("s1", "u1", at(-30), "one") + r.line("s1", "u2", two, "two") + r.line("s1", "u3", at(-10), "three")
	r.put(p, text)
	r.want("first", "one|two|three")
	r.want("unchanged", "")

	text = r.redated(text, two)
	r.put(p, text)
	r.want("the part that was read", "")
	text += r.line("s1", "u4", r.now, "four")
	half := r.line("s1", "u5", r.now.Add(time.Minute), "five")
	r.put(p, text+half[:len(half)/2])
	r.want("grown", "four")
	r.put(p, text+half)
	r.want("the rest of a line", "five")

	// Without its cursor a file is read from its start, and only what is new
	// to capture is shown: here the turn that was given another time.
	clear(r.cur)
	r.want("the cursor is gone", "two")
	clear(r.cur)
	rows, err := r.kv.KVList(heardGroup)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range rows {
		if err := r.kv.KVDelete(heardGroup, e.Key); err != nil {
			t.Fatal(err)
		}
	}
	if got := r.hears(); !strings.Contains(got, "one") || !strings.Contains(got, "five") {
		t.Errorf("all that was known is gone: the model was shown %q", got)
	}
}

// A session longer than one pass reads is read on after a restart, and what
// waits for the person's next message is not lost by one.
func TestARestartInsideASession(t *testing.T) {
	r := newPlaceRig(t)
	r.max = maxTurn // one turn
	var text string
	for i := range 4 {
		text += r.line("s1", fmt.Sprintf("u%d", i), r.now.Add(time.Duration(i-10)*time.Minute), fmt.Sprintf("w%d", i))
	}
	r.put(r.path(dirAcme, "s1"), text)
	for i := range 4 {
		r.want("a pass", fmt.Sprintf("w%d", i))
	}
	r.want("the end", "")
}

// A file that is shorter, or another one under the same name, is read from
// its start.
func TestAFileWrittenAnewIsReadFromItsStart(t *testing.T) {
	for name, lines := range map[string]int{"shorter": 1, "as long": 3, "longer": 5} {
		t.Run(name, func(t *testing.T) {
			r := newPlaceRig(t)
			p := r.path(dirAcme, "s1")
			write := func(word string, n int) (want string) {
				var text string
				for i := range n {
					w := fmt.Sprintf("%s%d", word, i)
					text += r.line("s1", w, r.now.Add(time.Duration(i-10)*time.Minute), w)
					want += "|" + w
				}
				r.put(p, text)
				return want[1:]
			}
			r.want("first", write("old", 3))
			r.want("written anew", write("new", lines))
			r.want("unchanged", "")
		})
	}
	// One that only lost the line it was cut in shrank too.
	r := newPlaceRig(t)
	at, half := r.now.Add(-9*time.Minute), r.line("s1", "u4", r.now, "four")
	text := r.line("s1", "u1", r.now.Add(-10*time.Minute), "one") + r.line("s1", "u2", at, "two") + r.line("s1", "u3", r.now.Add(-8*time.Minute), "three")
	r.put(r.path(dirAcme, "s1"), text+half[:len(half)/2])
	r.want("cut in a line", "one|two|three")
	r.put(r.path(dirAcme, "s1"), r.redated(text, at))
	r.want("shrunk", "two")
	// Cut back to its first turn, and gone on with from there.
	r = newPlaceRig(t)
	p := r.path(dirAcme, "s1")
	one := r.line("s1", "u1", r.now.Add(-9*time.Minute), "one")
	r.put(p, one+r.line("s1", "u2", r.now.Add(-8*time.Minute), "two"))
	r.want("first", "one|two")
	r.put(p, one)
	r.want("cut", "")
	r.put(p, one+r.line("s1", "u3", r.now, "three"))
	r.want("gone on with", "three")
}

// Files of one name in two directories each have their place, whether they
// are one session or two.
func TestTwoFilesOfOneName(t *testing.T) {
	for name, other := range map[string]string{"one session": "s1", "two sessions": "s0"} {
		t.Run(name, func(t *testing.T) {
			r := newPlaceRig(t)
			a, b := r.path(dirAcme, "s1"), r.path(dirAcme+"-two", "s1")
			at := func(m int) time.Time { return r.now.Add(time.Duration(m) * time.Minute) }
			shared := r.line("s1", "u1", at(-9), "shared")
			if other != "s1" {
				shared = ""
			}
			ta := r.line("s1", "u1", at(-9), "shared") + r.line("s1", "a1", at(-8), "a1")
			tb := shared + r.line(other, "b1", at(-7), "b1") + r.line(other, "b2", at(-6), "b2")
			r.put(a, ta)
			r.put(b, tb)
			sorted := func(what string, want ...string) {
				t.Helper()
				got := strings.Split(r.hears(), "|")
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s: the model was shown %q, want %q", what, got, want)
				}
			}
			sorted("first", "a1", "b1", "b2", "shared")
			if rows, err := r.kv.KVList(placeGroup); err != nil || len(rows) != 2 {
				t.Errorf("%d places, %v", len(rows), err)
			}
			r.want("unchanged", "")
			ta += r.line("s1", "a2", r.now, "a2")
			r.put(a, ta)
			r.want("one grew", "a2")
			tb += r.line(other, "b3", r.now, "b3")
			r.put(b, tb)
			r.want("the other grew", "b3")
		})
	}
}

// 5,000 sessions at the first start stay inside the day, over restarts. What
// was not reached is not done with, and is read on the next days, once.
func TestManySessionsAtTheFirstStart(t *testing.T) {
	r := newDayRig(t)
	const sessions = 5000
	for i := range sessions {
		r.session(fmt.Sprintf("s%04d", i))
	}
	for day := 1; day <= 2; day++ {
		for range 3 {
			if _, err := r.capturer(r.mem).Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.now = r.now.Add(20 * time.Minute)
		}
		if got := len(r.mem.all()); got != day*30 {
			t.Fatalf("day %d: %d facts", day, got)
		}
		if r.model.asked > day*11 {
			t.Errorf("day %d: the model was asked %d times", day, r.model.asked)
		}
		r.now = r.now.Add(23 * time.Hour)
	}
	for key, n := range r.model.of {
		if n != 1 {
			t.Errorf("%s was judged %d times", key, n)
		}
	}
	rows, err := r.kv.KVList(placeGroup)
	if err != nil {
		t.Fatal(err)
	}
	cur := r.cur.(capCursors)
	for _, e := range rows {
		var p place
		if err := json.Unmarshal([]byte(e.Value), &p); err != nil {
			t.Fatal(err)
		}
		if _, read := cur[p.Chat]; !read {
			t.Errorf("%s was not read and is done with", p.Chat)
		}
	}
	if len(rows) != 20 || len(cur) != 20 {
		t.Errorf("%d places and %d cursors, want 20 of each: two days of ten sessions", len(rows), len(cur))
	}
	// Without a limit to stop it, the next pass reaches every one of them.
	r.limit = DayLimit{Facts: 1e6, Chars: 1e9, Read: 1e9, Calls: 1e6}
	r.model.n = 0
	if _, err := r.capturer(r.mem).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(cur) != sessions {
		t.Errorf("%d sessions were read of %d", len(cur), sessions)
	}
	asked := r.model.asked
	if _, err := r.capturer(r.mem).Run(context.Background()); err != nil || r.model.asked != asked {
		t.Errorf("asked %d times more after a restart, %v", r.model.asked-asked, err)
	}
}

func TestADryRunStoresNoPlace(t *testing.T) {
	r := newDayRig(t)
	r.session("a")
	if _, err := r.capturer(nil).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rows, _ := r.kv.KVList(placeGroup); len(rows) != 0 {
		t.Errorf("%d places", len(rows))
	}
}
