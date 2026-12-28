package main

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// With the folders off again a plan may still lead out of them, and only out.
func TestTheWayBackNeedsNoSwitch(t *testing.T) {
	const (
		out      = `{"from":"facts/people/omar-haddad/profile.md","person":"omar-haddad","to":"facts/people/omar.md","facts":["Omar leads delivery."],"sure":true}`
		incident = `{"from":"incidents/2026/12/omar-haddad.md","person":"omar-haddad","to":"facts/people/omar.md","facts":["Omar is away."],"sure":true}`
		into     = `{"from":"facts/people/omar.md","person":"omar-haddad","file":"profile","sure":true}`
		across   = `{"from":"facts/people/omar-haddad/profile.md","person":"omar-haddad","to":"facts/people/priya-raman/profile.md","facts":["x"],"sure":true}`
		flat     = `{"from":"facts/people/omar.md","person":"omar-haddad","to":"facts/people/o.md","facts":["x"],"sure":true}`
		others   = `{"from":"incidents/2026/12/launch.md","person":"omar-haddad","to":"facts/people/omar.md","facts":["x"],"sure":true}`
	)
	held := strings.Replace(into, `"sure":true`, `"sure":false`, 1)
	for name, c := range map[string]struct {
		lines []string
		may   bool
	}{
		"out": {[]string{out}, true}, "out of incidents": {[]string{out, incident}, true}, "out, and a line held back": {[]string{out, held}, true},
		"into": {[]string{into}, false}, "both": {[]string{out, into}, false}, "to another person": {[]string{across}, false},
		"between flat files": {[]string{flat}, false}, "an incident of no person": {[]string{others}, false}, "nothing": {[]string{held}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("HOME", dir)
			t.Setenv("GITLOOM_API_KEY", "")
			t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "k.db"))
			db := filepath.Join(dir, "k.db")
			if err := os.WriteFile("karmax.yaml", []byte("{}\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := store.New(db, zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{"Omar Haddad", "Priya Raman"} {
				p, err := s.CreatePerson(store.Person{Name: n, Role: "colleague"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.GivePersonSlug(p.ID, n); err != nil {
					t.Fatal(err)
				}
			}
			s.Close()
			plan := writePlan(t, c.lines...)
			for _, mode := range []string{"", "shadow"} {
				t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", mode)
				cmd := memoryPeopleMoveCmd()
				cmd.SetArgs([]string{"--plan", plan, "--apply", "--undo", "undo.jsonl"})
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				// Without a key the command stops right after the switch.
				want := "KARMAX_MEMORY_PEOPLE_DIRS=on"
				if c.may {
					want = "GITLOOM_API_KEY"
				}
				if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("%q: %v, want %s", mode, err, want)
				}
				if _, err := os.Stat("undo.jsonl"); err == nil {
					t.Error("an undo file was made")
				}
			}
		})
	}
}

// A note moved in with the folders on comes out by its undo file with them off,
// a rule too.
func TestAnUndoWithTheFoldersOff(t *testing.T) {
	r := newMoveRig(t)
	r.tell("Omar leads delivery at Fabrikam.", "Omar", "", memory.Internal("t"))
	const flat = "facts/people/omar.md"
	nothing := func(string) {}
	r.run(writePlan(t, `{"from":"`+flat+`","person":"omar-haddad","file":"rules","sure":true}`), "undo.jsonl", nothing)
	if docs := r.loom.contents(); !strings.Contains(docs["facts/people/omar-haddad/rules.md"], "leads delivery") {
		t.Fatalf("not moved in: %q", docs)
	}
	r.f.UsePeopleDirs(memory.PeopleDirsOff, nil)
	undo := filepath.Join(r.dir, "undo.jsonl")
	if p, err := readPlan(undo, r.s); err != nil || !p.leadsOut() {
		t.Fatalf("the undo file leads out: %+v %v", p, err)
	}
	r.run(undo, "redo.jsonl", nothing)
	docs := r.loom.contents()
	if !strings.Contains(docs[flat], "leads delivery") || strings.Contains(docs["facts/people/omar-haddad/rules.md"], "leads delivery") {
		t.Fatalf("not moved back: %q", docs)
	}
}

// With the folders off a rule comes out of a rules.md only if the operator
// alone reads it afterwards; else the line is refused and says why, an undo's
// too.
func TestARuleComesOutOnlyForTheOperator(t *testing.T) {
	const own, written = "Omar is never called on Sundays.", "Omar gets no advance."
	const plain = `{"from":"facts/people/omar-haddad/rules.md","person":"omar-haddad","to":"facts/people/omar.md","facts":["` + own + `"],"sure":true}`
	for _, c := range []struct {
		name, scopes, plan, why string
	}{
		{"the operator's", "on", plain, ""},
		{"written in Omar's chat", "on", strings.Replace(plain, own, written, 1), "whoever was in the chat"},
		{"without scopes", "", plain, "KARMAX_MEMORY_SCOPES is not on"},
		{"in shadow", "shadow", plain, "KARMAX_MEMORY_SCOPES is not on"},
		{"an undo without scopes", "", strings.Replace(plain, `"sure"`, `"was":{},"sure"`, 1), "KARMAX_MEMORY_SCOPES is not on"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newMoveRig(t)
			r.tell(own, "Omar Haddad", "rule", memory.Internal("t"))
			r.tell(written, "Omar Haddad", "rule", chat(omarChat, "", "m1"))
			r.f.UsePeopleDirs(memory.PeopleDirsOff, nil)
			t.Setenv("KARMAX_MEMORY_SCOPES", c.scopes)
			before := r.loom.contents()
			counts := r.run(writePlan(t, c.plan), "undo.jsonl", func(string) {
				for _, who := range []string{omarChat, zoyaChat} {
					e, err := r.m.As(chat(who, who, "q").Asker()).Load(context.Background(), flat)
					if err == nil && e != nil && (strings.Contains(e.Content, own) || strings.Contains(e.Content, written)) {
						t.Errorf("%s reads %q", who, e.Content)
					}
				}
			})
			docs := r.loom.contents()
			if c.why == "" {
				if counts[memory.MoveDone] != 1 || !strings.Contains(docs[flat], own) || strings.Contains(docs[rulesPage], own) {
					t.Fatalf("not moved: %v %q", counts, docs)
				}
				return
			}
			if counts[moveRefused] != 1 || !strings.Contains(r.out.String(), c.why) || !maps.Equal(docs, before) {
				t.Fatalf("want refused for %q: %v %s %q", c.why, counts, r.out.String(), docs)
			}
		})
	}
}
