package fleetapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

// A view's command: fleetd runs it on its own machine, in the project's repo
// dir, once the operator approved it (an approval of kind "view").
const (
	PathViewRun        = "/v1/views/run" // POST ViewRun: ViewRunResult
	ViewRunDefault     = 10 * time.Second
	ViewRunMax         = 60 * time.Second
	ViewRunMaxOutput   = 256 << 10
	ViewRunMaxArgBytes = 16 << 10
)

// ViewRun states.
const (
	ViewRunOK      = "ok"
	ViewRunWaiting = "waiting" // for the operator's approval
	ViewRunDenied  = "denied"
)

// ViewRun asks fleetd to run a view's command: Argv as the TUI expanded it,
// within Timeout (ViewRunDefault when 0, at most ViewRunMax).
type ViewRun struct {
	Project string        `json:"project"`
	View    string        `json:"view"`
	Argv    []string      `json:"argv"`
	Timeout time.Duration `json:"timeout,omitempty"`
}

// ViewRunResult is the command's output, or why it did not run: waiting for
// Approval, or denied. Error is a run that failed; Truncated output was cut
// at ViewRunMaxOutput.
type ViewRunResult struct {
	State     string    `json:"state"`
	Hash      string    `json:"hash"`
	Command   string    `json:"command"`
	Approval  int64     `json:"approval,omitempty"`
	Note      string    `json:"note,omitempty"`
	Output    []byte    `json:"output,omitempty"`
	Truncated bool      `json:"truncated,omitempty"`
	Error     string    `json:"error,omitempty"`
	At        time.Time `json:"at,omitzero"`
}

// ViewRunClient runs a view's command through fleetd; a Client may implement it.
type ViewRunClient interface {
	ViewRun(ctx context.Context, r ViewRun) (*ViewRunResult, error)
}

// ViewCommandHash keys a view's command for its approval: the project, the
// view, the argv as it runs, and the contents of the repo files it runs
// ("path sha256" each), so any change to what runs asks again.
func ViewCommandHash(project, view string, argv []string, files ...string) string {
	b, _ := json.Marshal([]any{project, view, argv, files})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CommandLine is argv as one line for a person to read, each argument
// quoted when it needs to be.
func CommandLine(argv []string) string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = a
		if a == "" || strings.ContainsAny(a, " \t\n\"'\\$`;&|<>(){}*?[]#~") {
			out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(out, " ")
}

var _ ViewRunClient = (*Fake)(nil)

// ViewRun is a made-up run for the demo: the view's data when the Fake has
// it for this command, else the command's text.
func (f *Fake) ViewRun(ctx context.Context, r ViewRun) (*ViewRunResult, error) {
	res := &ViewRunResult{State: ViewRunOK, Hash: ViewCommandHash(r.Project, r.View, r.Argv), Command: CommandLine(r.Argv),
		Output: []byte("ran on fleetd: " + CommandLine(r.Argv) + "\n"), At: time.Now()}
	data, _ := f.ViewData(ctx, r.Project, r.View)
	for _, d := range data {
		if d.Source != "command:"+strings.Join(r.Argv, " ") {
			continue
		}
		if len(d.Data) > 0 {
			res.Output = d.Data
		} else if d.Text != "" {
			res.Output = []byte(d.Text)
		}
	}
	return res, nil
}
