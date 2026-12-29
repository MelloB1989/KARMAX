package fleetctl

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestProbeASkillsNameCannotDriveTheTerminal(t *testing.T) {
	at := time.Now()
	us := []fleetapi.SkillUse{{Skill: "x\x1b]0;owned\a\x1b[2J\nskills opened: edit-video", First: at, Times: 1}}
	var b bytes.Buffer
	printSkillsUsed(&b, &fleetapi.TaskSkills{Opened: us, ReadAt: &at})
	if strings.ContainsAny(b.String(), "\x1b\a") || strings.Count(b.String(), "\n") != 1 {
		t.Errorf("result: %q", b.String())
	}
	b.Reset()
	printProjectTime(&b, fleetapi.ProjectTime{Project: "p", From: at, To: at, LeadSkills: us}, time.UTC)
	if strings.ContainsAny(b.String(), "\x1b\a") {
		t.Errorf("project time: %q", b.String())
	}
	b.Reset()
	us[0].Skill = strings.Repeat("a", 1<<20)
	printSkillsUsed(&b, &fleetapi.TaskSkills{Opened: us, ReadAt: &at})
	if b.Len() > 4096 {
		t.Errorf("a long name prints %d bytes", b.Len())
	}
}
