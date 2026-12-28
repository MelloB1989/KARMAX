package desk

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// A tmux that does not answer leaves open whether a session runs.
func TestASessionUnseenIsSaidSo(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "one", Dir: "~", Command: "shell"})
	if s := d.list(0)[0]; !s.Running || s.Unseen {
		t.Fatalf("%+v", s)
	}
	real := d.Manager.Tmux
	d.Manager.Tmux = filepath.Join(t.TempDir(), "tmux")
	testexec.WriteScript(t, d.Manager.Tmux, "#!/bin/sh\necho 'something is wrong' >&2; exit 1\n")
	l, err := d.List(context.Background(), 0)
	if err != nil || len(l.Sessions) != 1 || !l.Sessions[0].Unseen {
		t.Errorf("%+v %v", l, err)
	}
	d.Manager.Tmux = real
	if s := d.list(0)[0]; !s.Running || s.Unseen {
		t.Errorf("%+v", s)
	}
}
