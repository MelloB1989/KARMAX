package desk

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestScreenIsASessionsLastLines(t *testing.T) {
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code/api", Command: "claude --model opus"})
	eventually(t, "the screen", func() bool {
		s, err := d.Screen(context.Background(), "lead-shop", 50)
		return err == nil && strings.Contains(s, "fake claude")
	})
	if _, err := d.Screen(context.Background(), "nope", 50); !errors.Is(err, ErrNoSession) {
		t.Fatal(err)
	}
}

func TestTranscriptIsTheSessionsJSONL(t *testing.T) {
	d := newTestDesk(t)
	id := "0b5e7c1a-1111-4222-8333-944455556666"
	os.MkdirAll(filepath.Join(d.ClaudeDir, "projects", "-code-shop"), 0o755)
	os.WriteFile(filepath.Join(d.ClaudeDir, "projects", "-code-shop", id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0o600)
	var b bytes.Buffer
	if err := d.CopyTranscript(context.Background(), "", id, &b); err != nil || b.String() != `{"type":"user"}`+"\n" {
		t.Fatalf("%q %v", b.String(), err)
	}
	if err := d.CopyTranscript(context.Background(), "", "1c2d3e4f-0000-4000-8000-000000000000", &b); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := d.CopyTranscript(context.Background(), "", "../../etc", &b); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	yes, _ := d.Resumable("", id)
	if no, err := d.Resumable("", "1c2d3e4f-0000-4000-8000-000000000000"); !yes || no || err != nil {
		t.Fatal("resumable")
	}
}

// The anti-goal: an archived lead never comes back on the desk after a reboot; the other sessions do.
func TestAnEndedLeadIsNotBroughtBackAfterAReboot(t *testing.T) {
	d := newTestDesk(t)
	if !strings.HasPrefix(d.Socket, "dt-") {
		t.Fatalf("not a scratch socket: %s", d.Socket)
	}
	d.create(fleetapi.DeskCreate{Name: "keep", Dir: "~", Command: "shell"})
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code/api", Command: "claude --model opus"})
	if err := d.End(context.Background(), "lead-shop"); err != nil {
		t.Fatal(err)
	}
	if out := d.tmux("has-session", "-t", "=keep"); out != "" {
		t.Fatalf("keep was ended too: %q", out)
	}
	d.tmux("kill-server") // the test's own scratch server, standing in for the reboot
	d.boot = "boot-2"
	d.restart()
	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := names(d.list(0)); !slices.Equal(got, []string{"keep:0"}) {
		t.Fatalf("after the reboot: %v", got)
	}
}

func TestRunningAsksTmuxNotTheRecords(t *testing.T) {
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~", Command: "shell"})
	if !d.Running(context.Background(), "lead-shop") || d.Running(context.Background(), "lead-web") {
		t.Fatal("Running")
	}
	if err := d.End(context.Background(), "lead-shop"); err != nil {
		t.Fatal(err)
	}
	if d.Running(context.Background(), "lead-shop") {
		t.Fatal("an ended session still runs")
	}
}
