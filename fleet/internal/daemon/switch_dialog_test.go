package daemon

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
)

// dialogOn has a box answer /model with screen, and its "1" or Escape close it; yes says "1" switches.
type dialogOn struct {
	*box
	screen string
	yes    bool
}

func (d *dialogOn) Prompt(ctx context.Context, t string) error {
	err := d.box.Prompt(ctx, t)
	if strings.HasPrefix(t, "/model ") {
		d.mu.Lock()
		d.box.screen, d.model = d.screen, "Sonnet 5.6"
		d.mu.Unlock()
	}
	return err
}

func (d *dialogOn) Keys(_ context.Context, keys ...string) error {
	d.log("keys " + strings.Join(keys, " "))
	d.mu.Lock()
	defer d.mu.Unlock()
	if keys[0] == "Escape" || d.yes {
		d.box.screen = ""
	}
	if keys[0] == "1" && d.yes {
		d.model = "Opus 5.6"
	}
	return nil
}

func calls(b *box, prefixes ...string) (out []string) {
	for _, c := range b.snapshotCalls() {
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(c, p) }) {
			out = append(out, c)
		}
	}
	return out
}

func switchScreens(t *testing.T) map[string]string {
	t.Helper()
	second, err := os.ReadFile("testdata/switch_model_dialog_2.txt")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"first": live2356, "second": string(second)}
}

func dialogFleet(t *testing.T, screen string, yes bool) (*Fleet, map[string]*box) {
	f, boxes, _ := twoOnSonnet(t)
	f.modelPoll, f.modelWait = time.Millisecond, 100*time.Millisecond
	was, d := f.box, &dialogOn{box: boxes["agent-03"], screen: screen, yes: yes}
	f.box = func(name string) Box {
		if name == "agent-03" {
			return d
		}
		return was(name)
	}
	return f, boxes
}

// The dialog of a live fleet is confirmed, and the brief goes in once the screen shows the model.
func TestARunGetsPastTheLiveSwitchDialog(t *testing.T) {
	t.Parallel()
	for name, screen := range switchScreens(t) {
		if d := reconcile.Blocking(screen); d != reconcile.SwitchDialog {
			t.Errorf("%s: the pane would refuse the key: it shows %q", name, d)
		}
		f, boxes := dialogFleet(t, screen, true)
		rep, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Model: "opus", Task: "T-1"}, t0)
		if err != nil || rep.Agent != "agent-03" {
			t.Fatalf("%s: %+v, %v", name, rep, err)
		}
		got := calls(boxes["agent-03"], "keys", "prompt")
		if len(got) < 2 || got[0] != "prompt /model opus" || got[1] != "keys 1" {
			t.Fatalf("%s: %q", name, got)
		}
	}
}

// One that is not got past is left with Escape, no brief goes in, and the run goes to one other agent, which it says.
func TestARunLeavesADialogItCannotPassAndGoesOnOnce(t *testing.T) {
	t.Parallel()
	for name, screen := range switchScreens(t) {
		for why, c := range map[string]string{
			"another model":     strings.ReplaceAll(screen, "Opus 5.6", "Sonnet 5.5"),
			"the answer failed": screen,
		} {
			f, boxes := dialogFleet(t, c, false)
			rep, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Model: "opus", Task: "T-1"}, t0)
			if err != nil || rep.Agent != "agent-05" || !strings.Contains(rep.Why, "agent-03 was passed over") {
				t.Fatalf("%s, %s: %+v, %v", name, why, rep, err)
			}
			got := calls(boxes["agent-03"], "keys", "prompt")
			if got[len(got)-1] != "keys Escape" || slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "do a thing") }) {
				t.Errorf("%s, %s: agent-03 got %q", name, why, got)
			}
			if why == "another model" && slices.Contains(got, "keys 1") {
				t.Errorf("%s: a switch to another model was confirmed", name)
			}
			if tk, err := f.db.Task("T-1"); err != nil || tk.Agent != "agent-05" || !tk.Closed.IsZero() || f.State("agent-03").Task != "" {
				t.Errorf("%s, %s: task %+v, %v", name, why, tk, err)
			}
		}
	}
}

// A run that names its agent is told why instead.
func TestARunThatNamesItsAgentIsNotMovedByADialog(t *testing.T) {
	t.Parallel()
	f, boxes := dialogFleet(t, live2356, false)
	_, err := f.Run(context.Background(), RunRequest{Brief: "do a thing", Agent: "agent-03", Model: "opus", Task: "T-1"}, t0)
	if err == nil || !strings.Contains(err.Error(), errDialogStays.Error()) || len(modelPrompts(boxes["agent-05"])) != 0 {
		t.Fatalf("err = %v", err)
	}
	if tk, _ := f.db.Task("T-1"); tk.Outcome != "undelivered" {
		t.Errorf("task = %+v", tk)
	}
}
