package runtime

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// The source memory loops start from their settings: GitHub only with an
// organisation, the organiser only with GitLoom, the weekly health post only
// when switched on and given a space.
func TestSourceMemoryLoopsStartFromTheirSettings(t *testing.T) {
	defer func() { meetMemoryOn = false }()
	env := map[string]string{}
	var loops []string
	d := chatMemoryDeps{Store: testStore(t), Getenv: func(k string) string { return env[k] }, Home: t.TempDir(),
		Log: zap.NewNop(), Covered: &sources.MemorySync{}, Register: func(l loopkit.Loop) { loops = append(loops, l.Name) },
		Extract: func(context.Context, string, string) (string, error) { return `{"ops":[]}`, nil }}

	startSourceMemory(d, nil)
	if strings.Join(loops, ",") != "meet-memory" || !meetMemoryOn {
		t.Fatalf("with no settings: loops = %v, meet-memory on %v", loops, meetMemoryOn)
	}

	loops = nil
	env["KARMAX_GITHUB_MEMORY_ORGS"] = "example-org"
	env["GITLOOM_API_KEY"] = "k"
	env["KARMAX_MEMORY_ORGANISE"] = "on"
	env["KARMAX_MEMORY_HEALTH"] = "on" // no space and no Google client: still off
	startSourceMemory(d, nil)
	sort.Strings(loops)
	if strings.Join(loops, ",") != "github-memory,meet-memory,memory-organise" {
		t.Fatalf("loops = %v", loops)
	}

	loops = nil
	env["KARMAX_MEET_MEMORY"] = "off"
	env["KARMAX_MEMORY_ORGANISE"] = "off"
	startSourceMemory(d, nil)
	if strings.Join(loops, ",") != "github-memory" || meetMemoryOn {
		t.Fatalf("switched off: loops = %v, meet-memory on %v", loops, meetMemoryOn)
	}
	if !strings.Contains(saveStep(), "memory.ingest") {
		t.Error("with meet-memory off the notes turn must save the notes itself")
	}
}

func TestEveryMemoryLoopIsToldWhoIsTrusted(t *testing.T) {
	d := chatMemoryDeps{Getenv: func(k string) string {
		if k == "KARMAX_MEMORY_TRUSTED" {
			return "Priya Raman, Omar Haddad"
		}
		return ""
	}}
	cfg, _ := gmailMemory.config(d.Getenv, t.TempDir())
	memoryTune(d, nil, nil)(&cfg)
	if len(cfg.Trusted) != 2 || cfg.Trusted[1] != "Omar Haddad" || cfg.Material != "emails" || cfg.Guidance == "" {
		t.Errorf("cfg = %+v", cfg)
	}
}
