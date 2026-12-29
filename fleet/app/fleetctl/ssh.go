package fleetctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
	"github.com/MelloB1989/karmax/fleet/internal/ttylink"
)

// sshCmd is `ssh <worker> [--type] [--shell] [--force]`, and attach, which
// is ssh --type: a worker's live session in this terminal, through fleetd.
func sshCmd(cmd string, args []string) error {
	var typ, shell, force bool
	_, pos, err := flags(cmd, args, func(fs *flag.FlagSet) {
		fs.BoolVar(&typ, "type", cmd == "attach", "")
		fs.BoolVar(&shell, "shell", false, "")
		fs.BoolVar(&force, "force", false, "")
	})
	if err != nil {
		return err
	}
	if err := need(pos, 1, cmd+" <agent> [--type] [--shell] [--force]"); err != nil {
		return err
	}
	mode := fleetapi.TermWatch
	switch {
	case typ && shell:
		return errors.New("--type or --shell, not both")
	case shell:
		mode = fleetapi.TermShell
	case typ:
		mode = fleetapi.TermType
	}
	return attach(newClient, pos[0], mode, force, os.Stdin, os.Stdout, os.Stderr)
}

// AttachCommand is a terminal session on a worker for the TUI to suspend
// into (tea.Exec): the same as fleetctl ssh.
func AttachCommand(worker string, mode fleetapi.TermMode) tea.ExecCommand {
	return attachOn(newClient)(worker, mode)
}

// attachOn is AttachCommand on the host of conn.
func attachOn(conn func() (*hosts.Conn, error)) func(worker string, mode fleetapi.TermMode) tea.ExecCommand {
	return func(worker string, mode fleetapi.TermMode) tea.ExecCommand {
		return &attachCmd{conn: conn, worker: worker, mode: mode, stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	}
}

type attachCmd struct {
	conn           func() (*hosts.Conn, error)
	worker         string
	mode           fleetapi.TermMode
	stdin          io.Reader
	stdout, stderr io.Writer
}

func (a *attachCmd) Run() error {
	return attach(a.conn, a.worker, a.mode, false, a.stdin, a.stdout, a.stderr)
}
func (a *attachCmd) SetStdin(r io.Reader)  { a.stdin = r }
func (a *attachCmd) SetStdout(w io.Writer) { a.stdout = w }
func (a *attachCmd) SetStderr(w io.Writer) { a.stderr = w }

// attach runs the session with this terminal in raw mode, and says how it
// left.
func attach(conn func() (*hosts.Conn, error), worker string, mode fleetapi.TermMode, force bool, stdin io.Reader, stdout, stderr io.Writer) error {
	c, err := conn()
	if err != nil {
		return err
	}
	return ttylink.Attach(c, linkOf(termRun{worker: worker, mode: mode, force: force}),
		fmt.Sprintf("fleetctl ssh %s · %s to go back", worker, leaveKeys(mode)), stdin, stdout, stderr)
}

// leaveKeys is what leaves a session of mode, for the hint.
func leaveKeys(mode fleetapi.TermMode) string {
	if mode == fleetapi.TermWatch {
		return "q, Esc or Ctrl-]"
	}
	return "Ctrl-]"
}

// termRun is one ssh session's ends.
type termRun struct {
	worker string
	mode   fleetapi.TermMode
	force  bool
	in     io.Reader
	out    io.Writer
	size   func() (cols, rows int, ok bool)
	winch  <-chan struct{} // the terminal changed size
}

// runTerm runs a session on fleetd's /v1/term until Ctrl-], or fleetd ends it.
// how is the line that says how it left; err is why it could not go on.
func runTerm(ctx context.Context, c *hosts.Conn, t termRun) (how string, err error) {
	return ttylink.Run(ctx, c, linkOf(t))
}

// linkOf is t for the link that every program shares.
func linkOf(t termRun) ttylink.Session {
	return ttylink.Session{Worker: t.worker, Mode: t.mode, Force: t.force, In: t.in, Out: t.out, Size: t.size, Winch: t.winch,
		Name: t.worker, Held: "watch with fleetctl ssh " + t.worker + ", or (an admin) take it with --force"}
}
