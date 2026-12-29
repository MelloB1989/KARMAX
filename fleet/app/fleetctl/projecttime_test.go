package fleetctl

import (
	"bytes"
	"flag"
	"os"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var updateTime = flag.Bool("update-time", false, "rewrite testdata/project_time.golden")

func TestProjectTimeFitsATerminalOf80Columns(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 3, 2, h, m, 0, 0, time.UTC) }
	rec := at(8, 30)
	var b bytes.Buffer
	printProjectTime(&b, fleetapi.ProjectTime{Project: "wordcount", From: at(8, 0), To: at(18, 5), Closed: true, Seconds: 36300, RecordedFrom: &rec, AnswersFrom: &rec,
		Parts: []fleetapi.TimePart{{Kind: "agents", Seconds: 12000}, {Kind: "ready", Seconds: 45}, {Kind: "not_given", Seconds: 7200}, {Kind: "jobs_queued", Seconds: 600}, {Kind: "jobs_running", Seconds: 5400},
			{Kind: "lead_answer", Seconds: 10380}, {Kind: "person", Seconds: 3600}, {Kind: "lead", Unknown: true}, {Kind: "pipelines.ci", Seconds: 1500},
			{Kind: "not_recorded", Seconds: 1200}, {Kind: "closed", Seconds: 900}, {Kind: "nobody", Unknown: true}},
		Tasks: []fleetapi.TimeTask{{Item: "count", Task: "T1", Queued: 45, Worked: 7200, Waited: 6780, Reworks: 1, Skills: &fleetapi.TaskSkills{ReadAt: &rec, Given: []string{"go-test", "postgres"},
			Opened: []fleetapi.SkillUse{{Skill: "go-test", First: rec, Times: 2}, {Skill: "worktrunk", First: rec, Times: 1}}, NotOpened: []string{"postgres"}}},
			{Task: "20260302-a-task-outside-of-the-plan-with-a-very-long-name-1a2b", Worked: 4800, Waited: 3600}},
		Waits: []fleetapi.TimeWait{
			{Kind: "lead_answer", Item: "count", Task: "T1", What: "question", From: at(9, 24), To: at(11, 17), Seconds: 6780},
			{Kind: "person", What: "approval 7 (merge)", From: at(12, 0), To: at(13, 0), Seconds: 3600},
			{Kind: "pipelines.ci", What: "a run whose name is much longer than the line has room for, so it is cut there", From: at(17, 0), To: at(18, 5), Seconds: 3900, Open: true}},
		Missing: []string{"reviews"}, LeadSkills: []fleetapi.SkillUse{{Skill: "grilling", First: rec, Times: 1}}}, time.FixedZone("IST", 330*60))
	const file = "testdata/project_time.golden"
	if *updateTime {
		if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(want, b.Bytes()) {
		t.Errorf("%v; got:\n%s\nwant:\n%s", err, b.Bytes(), want)
	}
	for _, l := range bytes.Split(b.Bytes(), []byte("\n")) {
		if n := utf8.RuneCount(l); n > 80 {
			t.Errorf("%d columns: %s", n, l)
		}
	}
}

// Both names stand there when the clocks changed while the project ran.
func TestProjectTimeNamesTheZoneOfTheReader(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	var b bytes.Buffer
	printProjectTime(&b, fleetapi.ProjectTime{Project: "wordcount", From: time.Date(2026, 3, 28, 12, 0, 0, 0, time.UTC), To: time.Date(2026, 3, 30, 12, 0, 0, 0, time.UTC), Closed: true}, zone)
	if want := "wordcount: 0s, 28 Mar 13:00 to 30 Mar 14:00 (CET/CEST)\n"; !bytes.HasPrefix(b.Bytes(), []byte(want)) {
		t.Errorf("got %q, want it to begin %q", b.String(), want)
	}
}
