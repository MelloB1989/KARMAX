package fleetctl

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestPrintSkillsUsed(t *testing.T) {
	at := time.Date(2026, 3, 2, 9, 4, 0, 0, time.Local)
	for name, c := range map[string]struct {
		s    *fleetapi.TaskSkills
		want string
	}{
		"nothing known": {},
		"not read yet":  {&fleetapi.TaskSkills{Given: []string{"go-test"}}, "skills given: go-test (which were opened is not known yet)\n"},
		"none opened":   {&fleetapi.TaskSkills{Given: []string{"go-test"}, NotOpened: []string{"go-test"}, ReadAt: &at}, "skills opened: none\ngiven but not opened: go-test\n"},
		"two opened": {&fleetapi.TaskSkills{ReadAt: &at, Opened: []fleetapi.SkillUse{{Skill: "go-test", First: at, Times: 2}, {Skill: "postgres", First: at, Early: true}}},
			"skills opened: go-test  2×, first 2026-03-02 09:04\n               postgres  0×, and on other work before, first 2026-03-02 09:04\n"},
	} {
		var b bytes.Buffer
		printSkillsUsed(&b, c.s)
		if b.String() != c.want {
			t.Errorf("%s:\n%q, want\n%q", name, b.String(), c.want)
		}
	}
}

func TestASkillsNameCannotDriveTheTerminal(t *testing.T) {
	at := time.Now()
	for _, name := range []string{"x\x1b]0;owned\a\x1b[2J\nskills opened: edit-video", strings.Repeat("a", 1<<20)} {
		us := []fleetapi.SkillUse{{Skill: name, First: at, Times: 1}}
		var b bytes.Buffer
		printSkillsUsed(&b, &fleetapi.TaskSkills{Opened: us, NotOpened: []string{name}, ReadAt: &at})
		if strings.ContainsAny(b.String(), "\x1b\a") || strings.Count(b.String(), "\n") != 2 || b.Len() > 400 {
			t.Errorf("result: %.500q", b.String())
		}
		b.Reset()
		printProjectTime(&b, fleetapi.ProjectTime{Project: "p", From: at, To: at, LeadSkills: us}, time.UTC)
		if strings.ContainsAny(b.String(), "\x1b\a") || b.Len() > 2000 {
			t.Errorf("project time: %.500q", b.String())
		}
	}
}
