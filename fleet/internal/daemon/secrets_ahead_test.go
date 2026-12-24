package daemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// takes gives agent-03 the task id, as from.
func takes(t *testing.T, f *Fleet, id, from string) {
	t.Helper()
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-03", Task: id, From: from, AdminWork: true}, t0); err != nil {
		t.Fatalf("%s as %s: %v", id, from, err)
	}
}

func reads(f *Fleet) bool {
	v, err := f.SecretRead("agent-03", "openai", t0)
	return err == nil && string(v) == apiKey
}

func grantsOf(t *testing.T, f *Fleet) []ledger.Grant {
	t.Helper()
	ss, err := f.Secrets(t0)
	if err != nil || len(ss) != 1 {
		t.Fatalf("%+v %v", ss, err)
	}
	return ss[0].Grants
}

// said is what fleetd told a name about a grant, delivered or held.
func said(t *testing.T, f *Fleet, to string) []string {
	t.Helper()
	in, err := f.InboxOf(to, 0) // what is held for the orchestrator is in it
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range in {
		if strings.Contains(r.Text, "Your grant of secret") {
			out = append(out, r.Text)
		}
	}
	return out
}

// A grant given ahead opens for the task its granter's side gives, and ends when somebody else takes the id.
func TestAGrantAheadOpensOnlyForTheGrantersTask(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, by, from string
		opens          bool
		told           string
	}{
		{"the operator's own", "operator", "operator", true, ""},
		{"a session's, for the operator", "operator", "cc-1", true, ""},
		{"the orchestrator's, for a session", "karmax", "cc-1", true, ""},
		{"an admin's device, for the operator's side", "admin@example.com", "karmax", true, ""},
		{"a lead takes it", "operator", "lead-shop", false, "operator"},
		{"a lead takes the orchestrator's", "karmax", "lead-shop", false, "karmax"},
		{"a lead takes a session's with no inbox", "cc-1", "lead-shop", false, "operator"},
		{"a guest takes it", "operator", "ram@example.com", false, "operator"},
		{"a lead's, for its own project", "lead-shop", "lead-shop", true, ""},
		{"a lead's, taken by another", "lead-shop", "lead-web", false, "operator"},
		{"a lead's, taken by the operator", "lead-shop", "operator", false, "operator"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, _, _ := newFleet(t)
			putSecret(t, f, "openai", apiKey)
			if err := f.SecretGrant("openai", "T9", "", c.by, 0, t0); err != nil {
				t.Fatal(err)
			}
			if g := grantsOf(t, f); len(g) != 1 || !g[0].Ahead || g[0].By != c.by {
				t.Fatalf("the grant: %+v", g)
			}
			takes(t, f, "T9", c.from)
			if got := reads(f); got != c.opens {
				t.Errorf("opens %v, want %v", got, c.opens)
			}
			if n := len(grantsOf(t, f)); (n == 1) != c.opens {
				t.Errorf("%d grants after", n)
			}
			for _, who := range []string{"operator", "karmax"} {
				got := said(t, f, who)
				if who != c.told && len(got) > 0 || who == c.told && len(got) != 1 {
					t.Errorf("%s was told %q", who, got)
				}
				if held, err := f.db.Pending(who, time.Time{}); err != nil || (who == "karmax" && c.told == who) != (len(held) == 1) {
					t.Errorf("%s has %d lines to be delivered, %v", who, len(held), err)
				}
				for _, s := range got {
					if strings.Contains(s, "\n") || !strings.Contains(s, "openai") || !strings.Contains(s, "T9") || !strings.Contains(s, c.from) {
						t.Errorf("the line: %q", s)
					}
				}
			}
		})
	}
}

// Ended or used, a grant does not open for the same id later.
func TestAGrantAheadIsOverOnceItsIDWasUsed(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"operator", "lead-shop", "ram@example.com"} {
		f, _, _ := newFleet(t)
		putSecret(t, f, "openai", apiKey)
		if err := f.SecretGrant("openai", "T9", "", "operator", 0, t0); err != nil {
			t.Fatal(err)
		}
		takes(t, f, "T9", first)
		if err := f.Close("agent-03", "T9", "done", "", "", t0); err != nil {
			t.Fatal(err)
		}
		if err := f.SecretGrant("openai", "T9", "", "operator", 0, t0); !errors.Is(err, ErrConflict) {
			t.Errorf("a grant to a closed task: %v", err)
		}
		for _, again := range []string{"lead-shop", "operator"} {
			assignAs(t, f, "agent-03", "T9", again)
			if reads(f) {
				t.Errorf("after %s, %s's T9 reads it", first, again)
			}
		}
	}
}

// Who gave a grant, and that it was ahead, outlive fleetd.
func TestAGrantAheadOutlivesARestart(t *testing.T) {
	t.Parallel()
	for from, opens := range map[string]bool{"operator": true, "lead-shop": false} {
		f, _, out := newFleet(t)
		putSecret(t, f, "openai", apiKey)
		if err := f.SecretGrant("openai", "T9", "", "karmax", 0, t0); err != nil {
			t.Fatal(err)
		}
		f.Shutdown()
		f.db.Close()
		db, err := ledger.Open(filepath.Join(f.cfg.StateDir, "fleet.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		g, err := New(f.cfg, db, f.box, out, out)
		if err != nil {
			t.Fatal(err)
		}
		g.soonEvery = 0
		t.Cleanup(g.Shutdown)
		takes(t, g, "T9", from)
		if got := reads(g); got != opens {
			t.Errorf("%s's T9 reads it: %v, want %v", from, got, opens)
		}
		if n := len(said(t, g, "karmax")); (n == 0) != opens {
			t.Errorf("%s: the granter has %d lines", from, n)
		}
	}
}

// A grant that could not be ended, for a fleetd that died just then, is shut all the same.
func TestAGrantAheadLeftBehindStaysShut(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T9", "lead-shop")
	if err := f.db.AddGrant(ledger.Grant{Secret: "openai", Task: "T9", By: "operator", Granted: t0, Ahead: true}); err != nil {
		t.Fatal(err)
	}
	if reads(f) {
		t.Error("a lead's task reads a grant given ahead for the operator's")
	}
	// Given now, by name, it is meant for the task that is there.
	if err := f.SecretGrantLead("openai", "T9", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	if !reads(f) {
		t.Error("a grant to the lead's running task does not open")
	}
}

// Grants from before fleetd kept this open for the operator's tasks, and for the task that was there.
func TestAGrantOfAnOlderFleetd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		from    string
		granted time.Time
		opens   bool
	}{
		{"operator", t0.Add(-time.Hour), true},
		{"operator", t0.Add(time.Hour), true},
		{"lead-shop", t0.Add(-time.Hour), false},
		{"lead-shop", t0.Add(time.Hour), true}, // the task was there, and named
	} {
		f, _, _ := newFleet(t)
		putSecret(t, f, "openai", apiKey)
		assignAs(t, f, "agent-03", "T9", c.from)
		raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = raw.Exec(`INSERT INTO secret_grants_v2(secret, task, granted) VALUES('openai','T9',?)`, c.granted.Unix())
		raw.Close()
		if err != nil {
			t.Fatal(err)
		}
		if got := reads(f); got != c.opens {
			t.Errorf("%+v: opens %v", c, got)
		}
	}
}

// A grant to a task a lead gave opens the secret to them: it is refused, with why, until the granter says it is meant.
func TestAGrantToALeadsTaskIsAskedFirst(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	takes(t, f, "T9", "lead-shop")
	err := f.SecretGrant("openai", "T9", "", "operator", 0, t0)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "lead-shop") || !strings.Contains(err.Error(), "--yes") || !strings.Contains(err.Error(), "--project shop") {
		t.Errorf("%v", err)
	}
	if n := len(grantsOf(t, f)); n != 0 {
		t.Errorf("%d grants", n)
	}
	if err := f.SecretGrantLead("openai", "T9", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	if n := len(grantsOf(t, f)); n != 1 {
		t.Errorf("%d grants after yes", n)
	}
}

// A grant waits for a run under way, and then sees who took the id: it is
// refused, not given ahead to a lead's task.
func TestAGrantAndALeadAtOnce(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	putSecret(t, f, "openai", apiKey)
	f.runMu.Lock() // as a run does while it takes the id
	done := make(chan error, 1)
	go func() { done <- f.SecretGrant("openai", "T9", "", "operator", 0, t0) }()
	select {
	case err := <-done:
		t.Errorf("the grant did not wait for the run: %v", err)
		done <- err
	case <-time.After(300 * time.Millisecond):
	}
	err := f.assign("agent-01", "T9", "lead-shop", t0)
	f.runMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrConflict) {
		t.Errorf("the granter was told %v", err)
	}
	if gs := grantsOf(t, f); len(gs) > 0 {
		t.Errorf("%+v is left", gs)
	}
}

// No event of a grant or its end names the task as one its holder is shown by.
func TestAGrantsEventsDoNotNameTheTask(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	grant := func(id string) {
		t.Helper()
		if err := f.SecretGrant("openai", id, "", "operator", 0, t0); err != nil {
			t.Fatal(err)
		}
	}
	grant("T1")
	if err := f.SecretRevoke("openai", "T1", ""); err != nil {
		t.Fatal(err)
	}
	grant("T2")
	takes(t, f, "T2", "lead-shop") // ended by fleetd
	evs, err := f.db.EventsWhere(ledger.EventQuery{Kinds: []string{"fleet.secret.grant", "fleet.secret.revoke"}})
	if err != nil || len(evs) != 4 {
		t.Fatalf("%d events, %v", len(evs), err)
	}
	for _, e := range evs {
		var d map[string]any
		if err := json.Unmarshal([]byte(e.Detail), &d); err != nil || d["task"] != nil || d["id"] == nil {
			t.Errorf("%s %s", e.Kind, e.Detail)
		}
	}
}
