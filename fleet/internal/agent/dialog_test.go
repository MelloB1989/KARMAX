package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

func shot(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../reconcile/testdata/screens/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A removal prompt is up and fleetd wants to send "continue": "1" is its selected "Yes", and Enter would run the rm.
func TestNothingIsTypedIntoADialog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, name := range []string{"removal_prompt", "permission_prompt", "plan_approval", "question", "auto_mode_check", "model_picker", "trust_dialog"} {
		r := &fakeRunner{answer: func(argv []string) (string, error) { return shot(t, name), nil }}
		a := newAgent(r)
		for what, err := range map[string]error{"continue": a.Prompt(ctx, "continue"), "interrupt": a.Interrupt(ctx), "keys": a.Keys(ctx, "1")} {
			if !errors.Is(err, ErrDialog) {
				t.Errorf("%s, %s: %v, want ErrDialog", name, what, err)
			}
		}
		if k := r.keys(); len(k) != 0 {
			t.Errorf("%s: pressed %q", name, k)
		}
	}
}

func TestAScreenThatCannotBeReadGetsNoKeys(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(argv []string) (string, error) { return "", errors.New("no server running") }}
	if err := newAgent(r).Prompt(context.Background(), "continue"); err == nil || len(r.keys()) != 0 {
		t.Errorf("err %v, keys %q", err, r.keys())
	}
}

// The prompt comes up between the text and its Enter: no Enter. The retry finds its text in the box and only sends it.
func TestADialogBetweenTheTextAndItsEnter(t *testing.T) {
	// Not parallel: sets promptSettle.
	defer func(d time.Duration) { promptSettle = d }(promptSettle)
	promptSettle = time.Millisecond
	box := func(s string) string {
		return "● ok\n──────────\n❯ " + s + "\n──────────\n  ⏵⏵ bypass permissions on\n"
	}
	now := box("")
	r := &fakeRunner{}
	r.answer = func(argv []string) (string, error) {
		switch {
		case slices.Contains(argv, "capture-pane"):
			return now, nil
		case slices.Contains(argv, "show-options"):
			return textMark("continue"), nil
		case slices.Contains(argv, "-l"):
			now = shot(t, "removal_prompt")
		case argv[len(argv)-1] == "Enter":
			now = box("")
		}
		return "", nil
	}
	a := newAgent(r)
	if err := a.Prompt(context.Background(), "continue"); !errors.Is(err, ErrDialog) {
		t.Fatalf("err = %v", err)
	}
	if k := r.keys(); len(k) != 1 || k[0][len(k[0])-1] != "continue" {
		t.Fatalf("pressed %q", k)
	}
	now = box("continue")
	if err := a.Prompt(context.Background(), "continue"); err != nil {
		t.Fatal(err)
	}
	if k := r.keys(); len(k) != 2 || k[1][len(k[1])-1] != "Enter" {
		t.Errorf("pressed %q, want one Enter more", k)
	}
}

func TestTheSwitchDialogStillGetsItsKey(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{answer: func(argv []string) (string, error) {
		return "Switch model?\n ❯ 1. Yes, switch to opus\n   2. No, keep the current model\n", nil
	}}
	if err := newAgent(r).Keys(context.Background(), "1"); err != nil || len(r.keys()) != 1 {
		t.Errorf("err %v, keys %q", err, r.keys())
	}
}

// Agents are denied at once where Claude Code would ask, and their hook leaves rate limits to the reconciler.
func TestShippedSettingsNeverWaitForAPerson(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../packaging/fleet/home/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		DialogExpiry any `json:"dialogExpiry"`
		Permissions  struct {
			Deny                   []string
			DenyInsteadOfPrompting bool
		}
		Hooks map[string][]struct {
			Hooks []struct {
				Command     string
				AsyncRewake bool
				Timeout     int
			}
		}
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if !s.Permissions.DenyInsteadOfPrompting || s.DialogExpiry != nil || !slices.Contains(s.Permissions.Deny, "AskUserQuestion") {
		t.Errorf("permissions %+v, dialogExpiry %v", s.Permissions, s.DialogExpiry)
	}
	hooks := s.Hooks["StopFailure"][0].Hooks
	if len(hooks) != 2 || hooks[0].Command != "/opt/fleet/event.sh" || !hooks[1].AsyncRewake || hooks[1].Timeout != 600 {
		t.Fatalf("StopFailure %+v", hooks)
	}
	docker, _ := os.ReadFile("../../../packaging/fleet/Dockerfile")
	if !strings.Contains(string(docker), "COPY fleet/internal/claudehooks/continue.sh /opt/fleet/\n") {
		t.Error("the image has no continue.sh")
	}

	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	opt, home := t.TempDir(), t.TempDir()
	for name, src := range map[string]string{"continue.sh": "../claudehooks/continue.sh", "event.sh": "../../../packaging/fleet/home/event.sh"} {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		testexec.WriteScript(t, filepath.Join(opt, name), string(b))
	}
	fleet := filepath.Join(home, ".claude", "fleet")
	if err := os.MkdirAll(filepath.Join(fleet, "continue"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(kind, prompt string) int {
		cmd := exec.Command("sh", "-c", strings.ReplaceAll(hooks[1].Command, "/opt/fleet", opt))
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "FLEET_CONTINUE_DELAYS=0"}
		cmd.Stdin = strings.NewReader(`{"session_id":"s1","prompt_id":"` + prompt + `","hook_event_name":"StopFailure","error":"` + kind + `"}`)
		cmd.Run()
		return cmd.ProcessState.ExitCode()
	}
	for kind, want := range map[string]int{"server_error": 2, "overloaded": 2, "unknown": 2, "rate_limit": 0, "billing_error": 0} {
		if got := run(kind, kind); got != want {
			t.Errorf("%s: exit %d, want %d", kind, got, want)
		}
	}
	os.WriteFile(filepath.Join(fleet, "continue", "s1"), []byte(strings.Repeat("\n", 100)), 0o600)
	run("server_error", "last")
	if b, _ := os.ReadFile(filepath.Join(fleet, "events.jsonl")); !strings.Contains(string(b), `"event":"ContinueGaveUp","session":"s1"`) {
		t.Errorf("events %s", b)
	}
}
