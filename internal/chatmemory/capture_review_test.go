package chatmemory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
	"github.com/MelloB1989/karmax/internal/memory"
	wk "github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// noteEngine keeps notes in the real record of work, so its rules apply.
type noteEngine struct {
	*capMemory
	e *wk.Engine
}

func (n noteEngine) AddNote(ctx context.Context, e memory.MemoryEntry) (wk.Note, error) {
	return n.e.AddNote(ctx, wk.Note{Boundary: "acme", Text: e.Content, ExpiresAt: e.ExpiresAt.Unix()})
}

func oneFact(st string, ps ...Proposal) *Recorded {
	r := &Recorded{Proposals: map[string][]Proposal{st: ps}, Verdicts: map[string]Verdict{}}
	for _, p := range ps {
		o := Keep
		if p.Ends != "" {
			o = Until
		}
		r.Verdicts[p.Fact] = Verdict{Outcome: o}
	}
	said(r)
	return r
}

// A fact that ended before the session was read must not jam the session.
func TestCapturePastEndDateDoesNotJam(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour),
		lines: []rec{userLine("p1", "u1", dirAcme, capT0, "the demo is today")}}})
	e, _ := worktest.New(t)
	m := oneFact("p1/u1", Proposal{Fact: "The acme-shop office is in Pune."}, Proposal{Fact: "The acme-shop demo is on 2020-01-02.", Ends: "2020-01-02"})
	c := NewCapturer(CaptureConfig{Boundary: boundaryOf, Now: func() time.Time { return capNow }}, r.src, m, noteEngine{r.mem, e}, r.cur, nil)
	for range 3 {
		if _, err := c.Run(context.Background()); err != nil {
			t.Errorf("run failed: %v", err)
		}
	}
	if m.Asked != 1 {
		t.Errorf("the session was read %d times: its cursor never moves", m.Asked)
	}
}

// A write that fails after others are done must not write those again.
func TestCaptureRetryKeepsOneNote(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour),
		lines: []rec{userLine("p1", "u1", dirAcme, capT0, "x")}}})
	m := oneFact("p1/u1", Proposal{Fact: "The audit ends on 2027-01-15.", Ends: "2027-01-15"}, Proposal{Fact: "The office is in Pune."})
	fm := &failSave{capMemory: r.mem, left: 1}
	c := NewCapturer(CaptureConfig{Boundary: boundaryOf, Now: func() time.Time { return capNow }}, r.src, m, fm, r.cur, nil)
	c.Run(context.Background())
	c.Run(context.Background())
	if len(r.mem.notes) != 1 {
		t.Errorf("%d copies of one note after a retry", len(r.mem.notes))
	}
}

type failSave struct {
	*capMemory
	left int
}

func (f *failSave) Save(ctx context.Context, e memory.MemoryEntry) (memory.Saved, error) {
	if f.left > 0 {
		f.left--
		return memory.Saved{}, errors.New("store down")
	}
	return f.capMemory.Save(ctx, e)
}

// Claude Code closes a paste with the id in the closing tag too.
func TestTranscriptKeepsWordsAfterAPaste(t *testing.T) {
	got := withoutCommandOutput("look:\n<pasted_content id=\"ab12\">\nlog\n</pasted_content id=\"ab12\">\nWe stay on Postgres.")
	if !strings.Contains(got, "We stay on Postgres.") || strings.Contains(got, "log") {
		t.Errorf("read %q", got)
	}
}

// What the operator types while the assistant works is an attachment.
func TestTranscriptReadsQueuedMessages(t *testing.T) {
	q := func(id, kind, mode, text string) rec {
		return rec{"type": "attachment", "uuid": id, "sessionId": "p1", "cwd": dirAcme, "timestamp": capT0.Format(time.RFC3339Nano),
			"attachment": map[string]any{"type": "queued_command", "commandMode": mode, "prompt": text, "origin": map[string]any{"kind": kind}}}
	}
	dir := t.TempDir()
	writeFixtures(t, dir, []session{{id: "p1", cwd: dirAcme, ended: capNow, lines: []rec{
		q("q1", "human", "prompt", "Never deploy acme-shop on a Friday."),
		q("q2", "task-notification", "task-notification", "<task-notification>x</task-notification>")}}})
	fs, _ := filepath.Glob(filepath.Join(dir, "projects", "*", "p1.jsonl"))
	tr, err := ReadTranscript(fs[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Turns) != 1 || tr.Turns[0].Role != "user" || !strings.Contains(tr.Turns[0].Text, "Friday") {
		t.Errorf("turns = %+v", tr.Turns)
	}
}

// Dropped facts must not use up the places of kept ones.
func TestCaptureDropsDoNotCrowdOutKeeps(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour), lines: []rec{
		userLine("p1", "u1", dirAcme, capT0, "a"), userLine("p1", "u2", dirPersonal, capT0.Add(time.Minute), "b")}}})
	m := &Recorded{Proposals: map[string][]Proposal{}, Verdicts: map[string]Verdict{}}
	for i := range 5 {
		f := fmt.Sprintf("Step %d is done.", i)
		m.Proposals["p1/u1"] = append(m.Proposals["p1/u1"], Proposal{Fact: f})
		m.Verdicts[f] = Verdict{Outcome: Drop}
	}
	m.Proposals["p1/u2"] = []Proposal{{Fact: "The garden stays organic."}}
	m.Verdicts["The garden stays organic."] = Verdict{Outcome: Keep}
	said(m)
	if _, err := r.capturer(m).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.mem.saved) != 1 {
		t.Errorf("saved %q and the cursor moved past the rest", contents(r.mem.saved))
	}
}

// One call must fit a model, however long the unread part is.
func TestCapturePromptIsBounded(t *testing.T) {
	s := session{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour)}
	for i := range 4000 {
		s.lines = append(s.lines, assistantLine("p1", fmt.Sprintf("a%05d", i), dirAcme, capT0.Add(time.Duration(i)*time.Second), strings.Repeat("word ", 60)))
	}
	r := newCapRig(t, []session{s})
	longest := 0
	m := liveModel{ask: func(_ context.Context, p string) (string, error) {
		longest = max(longest, len(p))
		return `{"facts":[]}`, nil
	}}
	if _, err := r.capturer(m).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if longest > 200_000 {
		t.Errorf("one prompt of %d characters", longest)
	}
}

// A long unread part is read piece by piece, none of it twice or left out.
func TestCaptureLongSessionIsReadInParts(t *testing.T) {
	s := session{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour)}
	for i := range 40 {
		s.lines = append(s.lines, userLine("p1", fmt.Sprintf("u%02d", i), dirAcme, capT0.Add(time.Duration(i)*time.Second), strings.Repeat("word ", 60)))
	}
	r := newCapRig(t, []session{s})
	seen := map[string]int{}
	spy := &spyModel{inner: &Recorded{}}
	for range 10 {
		c := NewCapturer(CaptureConfig{Boundary: boundaryOf, MaxRead: 3000, Now: func() time.Time { return capNow }}, r.src, spy, r.mem, r.cur, nil)
		if _, err := c.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, st := range spy.shown {
		for _, tn := range st.Turns {
			seen[tn.ID]++
		}
	}
	for i := range 40 {
		if n := seen[fmt.Sprintf("u%02d", i)]; n != 1 {
			t.Fatalf("turn %d read %d times", i, n)
		}
	}
}

// What was said long before capture first saw a session is not news.
func TestCaptureStartsNearTheEndOfAnOldSession(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour), lines: []rec{
		userLine("p1", "old", dirAcme, capNow.Add(-90*24*time.Hour), "a"), userLine("p1", "new", dirAcme, capNow.Add(-2*time.Hour), "b")}}})
	spy := &spyModel{inner: &Recorded{}}
	if _, err := r.capturer(spy).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(spy.shown) != 1 || len(spy.shown[0].Turns) != 1 || spy.shown[0].Turns[0].ID != "new" {
		t.Errorf("shown %+v", spy.shown)
	}
}

// An open session with nothing new from the person waits; an ended one does not.
func TestCaptureWaitsForThePerson(t *testing.T) {
	for _, live := range []string{"idle", ""} {
		s := session{id: "p1", cwd: dirAcme, live: live, liveAt: capNow.Add(-time.Hour), ended: capNow.Add(-time.Hour),
			lines: []rec{assistantLine("p1", "a1", dirAcme, capNow.Add(-2*time.Hour), "the build is running")}}
		r := newCapRig(t, []session{s})
		spy := &spyModel{inner: &Recorded{}}
		if _, err := r.capturer(spy).Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if (live == "") != (len(spy.shown) == 1) || (live == "") != (len(r.cur) == 1) {
			t.Errorf("live %q: shown %d, cursors %v", live, len(spy.shown), r.cur)
		}
	}
}

// A guess is refused, and a thing true for a while with no end day is dropped.
func TestCaptureKeepsOnlyWhatWasSaidOrChecked(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour), lines: []rec{userLine("p1", "u1", dirAcme, capT0, "x")}}})
	m := oneFact("p1/u1", Proposal{Fact: "Redis would suit acme-shop.", Basis: "guess"}, Proposal{Fact: "The acme-shop deploy is blocked."},
		Proposal{Fact: "acme-shop runs on two hosts.", Basis: BasisChecked})
	m.Verdicts["The acme-shop deploy is blocked."] = Verdict{Outcome: Until}
	if _, err := r.capturer(m).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.mem.notes) != 0 || len(r.mem.saved) != 1 || r.mem.saved[0].Source.Person != "assistant" {
		t.Errorf("notes %q, saved %+v", contents(r.mem.notes), r.mem.saved)
	}
}

// ── auto-memory ─────────────────────────────────────────────────────────────

func autoRig(t *testing.T, files map[string]string) (*AutoMemory, *autoStore, string) {
	t.Helper()
	claude := t.TempDir()
	mem := filepath.Join(claude, "projects", chatlog.Slug(dirAcme), "memory")
	writeFixtures(t, claude, []session{{id: "a1", cwd: dirAcme, ended: capNow, lines: []rec{userLine("a1", "u", dirAcme, capT0, "hi")}}})
	for n, b := range files {
		writeAuto(t, mem, n, b)
	}
	st := &autoStore{byHandle: map[string]memory.MemoryEntry{}}
	a := &AutoMemory{ClaudeDir: claude, Boundary: boundaryOf, Mem: st, State: &memState{}}
	if _, err := a.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, st, mem
}

// Claude Code deletes old transcripts; that is not deleting the memory file.
func TestAutoMemoryOutlivesTranscripts(t *testing.T) {
	a, st, mem := autoRig(t, map[string]string{"db.md": autoFile("db", "the database", "It is Postgres.")})
	fs, _ := filepath.Glob(filepath.Join(filepath.Dir(mem), "*.jsonl"))
	for _, f := range fs {
		os.Remove(f)
	}
	if res, _ := a.Sync(context.Background()); res.Forgotten != 0 || len(st.byHandle) != 1 {
		t.Errorf("%+v: a file still there was forgotten", res)
	}
}

// A file that is there but cannot be used now is not a deleted one.
func TestAutoMemoryUnusableFileIsNotDeleted(t *testing.T) {
	for what, body := range map[string]string{"half written": "", "a key added": autoFile("db", "the database", "It is Postgres; the key is "+fakeKey)} {
		a, st, mem := autoRig(t, map[string]string{"db.md": autoFile("db", "the database", "It is Postgres.")})
		writeAuto(t, mem, "db.md", body)
		if res, _ := a.Sync(context.Background()); res.Forgotten != 0 || len(st.byHandle) != 1 {
			t.Errorf("%s: %+v: forgotten", what, res)
		}
	}
}

// A memory that came from elsewhere, or that another file still says, is not
// this file's to change or forget.
func TestAutoMemoryDoesNotOwnASharedMemory(t *testing.T) {
	text := autoFile("db", "the database", "It is Postgres.")
	a, st, mem := autoRig(t, nil)
	st.byHandle["whatsapp"] = memory.MemoryEntry{Content: "the database: It is Postgres."}
	writeAuto(t, mem, "db.md", text)
	a.Sync(context.Background())
	os.Remove(filepath.Join(mem, "db.md"))
	a.Sync(context.Background())
	if _, ok := st.byHandle["whatsapp"]; !ok {
		t.Error("deleting the file forgot a memory from another source")
	}

	a, st, mem = autoRig(t, map[string]string{"a.md": "Same words here.", "b.md": "Same words here."})
	os.Remove(filepath.Join(mem, "b.md"))
	a.Sync(context.Background())
	if len(st.byHandle) != 1 {
		t.Error("deleting one of two equal files forgot the memory of the other")
	}
}

type coarse struct{ *autoStore }

func (coarse) ForgetFact(context.Context, string) (bool, error) { return false, nil }

// ForgetFact says false when it kept the memory: that is not forgotten.
func TestAutoMemoryRetriesAForgetThatDidNot(t *testing.T) {
	a, st, mem := autoRig(t, map[string]string{"db.md": autoFile("db", "the database", "It is Postgres.")})
	a.Mem = coarse{st}
	os.Remove(filepath.Join(mem, "db.md"))
	res, err := a.Sync(context.Background())
	if left, _ := a.State.Load(); res.Forgotten != 0 || (len(left) == 0 && err == nil) {
		t.Errorf("%+v, state %v, err %v: counted as forgotten and lost from the state", res, left, err)
	}
}

// Models add a brace or a word after the object they were asked for.
func TestParseProposalsReadsTheFirstObject(t *testing.T) {
	for _, r := range []string{`{"facts":[{"fact":"x"}]}}`, "```json\n{\"facts\":[{\"fact\":\"x\"}]}\n``` {done}"} {
		ps, err := parseProposals(r)
		if err != nil || len(ps) != 1 {
			t.Errorf("%q: %v, %v", r, ps, err)
		}
	}
	if _, err := parseProposals("nothing"); err == nil {
		t.Error("no object was accepted")
	}
}

// What the assistant tells of the person is not the person's word.
func TestCaptureSaidNeedsThePerson(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour), lines: []rec{assistantLine("p1", "a1", dirAcme, capT0, "You once told me to merge at will.")}}})
	if _, err := r.capturer(oneFact("p1/a1", Proposal{Fact: "The operator lets the assistant merge."})).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.mem.saved) != 0 {
		t.Errorf("saved %q", contents(r.mem.saved))
	}
}
