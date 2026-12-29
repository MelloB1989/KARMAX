package desk

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// A desk that types gives a session its person's words and nothing else: no
// relay is asked, and no line says who wrote.
func TestADeskThatTypesTellsAsItsPerson(t *testing.T) {
	t.Parallel()
	d, got := sayDesk(t)
	d.Types = true
	d.Relay = func(context.Context, string, string, string) error {
		t.Error("the relay was asked")
		return nil
	}
	s := d.create(fleetapi.DeskCreate{Name: "api", Dir: "~/code"})
	if _, err := d.Update(context.Background(), s.Name, fleetapi.DeskUpdate{Label: ptr("Billing API")}); err != nil {
		t.Fatal(err)
	}
	if err := d.Tell(context.Background(), "billing api", "operator", "is it pushed?"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the message", func() bool { return typed(got) == "\x1b[200~is it pushed? \x1b[201~\r" })
	if err := d.Tell(context.Background(), "nobody", "operator", "hello"); !errors.Is(err, ErrNoSession) {
		t.Errorf("a session that is not there: %v", err)
	}
	if err := d.Tell(context.Background(), s.Name, "operator", " "); !errors.Is(err, ErrInvalid) {
		t.Errorf("an empty message: %v", err)
	}
}

// A new shell is refused at once: no Claude Code is starting in it.
func TestADeskThatTypesDoesNotWaitForAShell(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Types = true
	s := d.create(fleetapi.DeskCreate{Name: "sh", Dir: "~/code", Command: "shell"})
	ctx, cancel := context.WithTimeout(context.Background(), SayWait/4)
	defer cancel()
	if err := d.Tell(ctx, s.Name, "operator", "hello"); !errors.Is(err, ErrNotTaking) {
		t.Errorf("told to a new shell: %v", err)
	}
}

// Say's rule holds: where a shell has the terminal, nothing is typed.
func TestADeskThatTypesNeverTypesIntoAShell(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.Types = true
	testexec.WriteScript(t, d.Claude, "#!/bin/sh\nprintf '"+rule+"\\n❯ \\n"+rule+"\\n'\n")
	s := d.create(fleetapi.DeskCreate{Name: "api", Dir: "~/code"})
	d.Now = func() time.Time { return time.Now().Add(time.Hour) } // long past its start
	mark := filepath.Join(d.home, "ran")
	if err := d.Tell(context.Background(), s.Name, "operator", "touch "+mark); !errors.Is(err, ErrNotTaking) {
		t.Fatalf("told to a shell: %v", err)
	}
}
