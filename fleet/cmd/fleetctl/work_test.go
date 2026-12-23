package main

import (
	"strings"
	"testing"
)

func TestRunWorkAndWorkNoteAskFleetd(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/run": `{"task":"T1","agent":"agent-03"}`, "/v1/work/note": `{"ok":true}`}}
	if _, err := fleetctl(t, f, "run", "--work", "w_1", "do it"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.reqs[0], `"work":"w_1"`) {
		t.Errorf("request %s", f.reqs[0])
	}
	if _, err := fleetctl(t, f, "work", "note", "half", "way"); err != nil {
		t.Fatal(err)
	}
	if r := f.reqs[len(f.reqs)-1]; !strings.Contains(r, `"text":"half way"`) {
		t.Errorf("request %s", r)
	}
	for _, args := range [][]string{{"work"}, {"work", "note"}, {"memory", "packs", "--since", "0d"}, {"memory", "packs", "--since", "soon"}} {
		if _, err := fleetctl(t, f, args...); err == nil {
			t.Errorf("%q was taken", args)
		}
	}
}

func TestTasksAndPacksShowWhoGotAPack(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/tasks": `[{"id":"T1","agent":"agent-03","work":{"item":"w_1","own":"yes","pack":"yes"}},
			{"id":"T2","agent":"agent-03","work":{"item":"w_2","own":"other","pack":"no","pack_why":"KARMAX says it is off"}},{"id":"T3","agent":"agent-03"}]`,
		"/v1/memory/packs": `{"since":"2026-01-02T15:04:05Z","tasks":326,"packs":15,"with_item":4,"not_the_operators":9,"without":[{"why":"KARMAX says it is off","tasks":311}]}`}}
	out, err := fleetctl(t, f, "tasks")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PACK", "no: KARMAX says it is off", "w_2 (another's)"} {
		if !strings.Contains(out, want) {
			t.Errorf("tasks lacks %q:\n%s", want, out)
		}
	}
	out, err = fleetctl(t, f, "memory", "packs", "--since", "14d")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"15 of 326", "311 without: KARMAX says it is off", "9 more"} {
		if !strings.Contains(out, want) {
			t.Errorf("packs lacks %q:\n%s", want, out)
		}
	}
}
