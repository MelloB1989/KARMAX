package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// errNoBox is an agent the ledger still names and fleet.yaml has no more.
var errNoBox = errors.New("fleet.yaml has no such agent")

// noBox is the Box of such an agent: there is no container to ask, and
// everything asked of it fails with errNoBox.
type noBox struct{ name string }

func (b noBox) err() error { return fmt.Errorf("%s: %w", b.name, errNoBox) }

func (b noBox) PullTranscript(context.Context, string) (*agent.Transcript, error) {
	return nil, b.err()
}
func (b noBox) TranscriptSize(context.Context, string) (int64, error)  { return 0, b.err() }
func (b noBox) HashTranscript(context.Context, string) (string, error) { return "", b.err() }
func (b noBox) Worktrees(context.Context) ([]agent.Worktree, error)    { return nil, b.err() }
func (b noBox) PushTranscript(context.Context, string, *agent.Transcript) error {
	return b.err()
}
func (b noBox) Observe(context.Context, time.Time) (reconcile.Obs, error) {
	return reconcile.Obs{}, b.err()
}
func (b noBox) AckEvents(context.Context) error                       { return b.err() }
func (b noBox) Start(context.Context) error                           { return b.err() }
func (b noBox) Restart(context.Context, string) error                 { return b.err() }
func (b noBox) Fresh(context.Context) error                           { return b.err() }
func (b noBox) Prompt(context.Context, string) error                  { return b.err() }
func (b noBox) Peek(context.Context, int) (string, error)             { return "", b.err() }
func (b noBox) StopPID(context.Context, int) error                    { return b.err() }
func (b noBox) DeleteTranscript(context.Context, string) error        { return b.err() }
func (b noBox) Relay(context.Context, string, string, string) error   { return b.err() }
func (b noBox) Interrupt(context.Context) error                       { return b.err() }
func (b noBox) Keys(context.Context, ...string) error                 { return b.err() }
func (b noBox) Taken(context.Context) (string, error)                 { return "", b.err() }
func (b noBox) AckOutbox(context.Context, []string) error             { return b.err() }
func (b noBox) KillSessionProcs(context.Context, string) (int, error) { return 0, b.err() }
func (b noBox) PutFiles(context.Context, string, io.Reader) error     { return b.err() }
func (b noBox) GetFiles(context.Context, string, io.Writer) error     { return b.err() }
func (b noBox) Rsh(context.Context, []string, io.Reader, io.Writer) (target.Result, error) {
	return target.Result{}, b.err()
}
