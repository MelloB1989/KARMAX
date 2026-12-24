package safety

import (
	"slices"
	"strings"
	"testing"
)

func names(env []string) (out []string) {
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		out = append(out, name)
	}
	return out
}

func TestNoChildIsGivenWhatVouchesForAMessage(t *testing.T) {
	never := []string{"WHATSAPP_WEBHOOK_SECRET", "KARMAX_WEBHOOK_SECRET", "GITHUB_WEBHOOK_SECRET", "JIRA_WEBHOOK_TOKEN", "TYPESAFE_API_KEY", "MY_FORM_HMAC"}
	for _, n := range never {
		t.Setenv(n, "s3cret-of-"+n)
	}
	Withhold("", "s3cret-of-MY_FORM_HMAC") // one the configuration names
	t.Setenv("EMPTY", "")
	t.Setenv("KARMAX_API_TOKEN", "tok")
	t.Setenv("SOME_SERVICE_KEY", "k")
	t.Setenv("KARMAX_WEBHOOK_PORT", "9090")
	for _, mode := range []string{"", "strict", "Strict "} {
		t.Setenv(SessionEnvVar, mode)
		got := names(ChildEnv())
		for _, n := range never {
			if slices.Contains(got, n) {
				t.Errorf("mode %q: a child is given %s", mode, n)
			}
		}
		if !slices.Contains(got, "PATH") || !slices.Contains(got, "HOME") {
			t.Errorf("mode %q: a child has no PATH or HOME", mode)
		}
		// Today's sessions keep the rest until the strict list is chosen.
		for _, n := range []string{"KARMAX_API_TOKEN", "SOME_SERVICE_KEY", "KARMAX_WEBHOOK_PORT", "EMPTY"} {
			if slices.Contains(got, n) != (mode == "") {
				t.Errorf("mode %q: %s given: %v", mode, n, mode != "")
			}
		}
	}
}

func TestWhatStrictWouldTakeIsNamed(t *testing.T) {
	t.Setenv(SessionEnvVar, "")
	t.Setenv("SOME_SERVICE_KEY", "the-value")
	t.Setenv("WHATSAPP_WEBHOOK_SECRET", "x")
	t.Setenv("LC_TIME", "C")
	t.Setenv("ANOTHER_KEY", "y")
	t.Setenv("KARMAX_HARNESS_ENV_PASSTHROUGH", "ANOTHER_KEY, ")
	got := UnlistedEnv()
	if !slices.Contains(got, "SOME_SERVICE_KEY") || slices.Contains(got, "WHATSAPP_WEBHOOK_SECRET") || slices.Contains(got, "LC_TIME") ||
		slices.Contains(got, "ANOTHER_KEY") || slices.Contains(got, "PATH") || strings.Contains(strings.Join(got, " "), "the-value") {
		t.Errorf("%v", got)
	}
	t.Setenv(SessionEnvVar, "strict")
	if got := UnlistedEnv(); len(got) != 0 {
		t.Errorf("strict still hands on %v", got)
	}
	if !slices.Contains(ChildEnv(), "ANOTHER_KEY=y") {
		t.Error("what the operator lets through is taken away")
	}
}

// Naming one in the passthrough list does not hand it out: the list is for
// what a harness needs to run.
func TestTheHarnessIsNotPassedASigningSecret(t *testing.T) {
	t.Setenv("OUR_FORM_KEY", "s3cret-of-OUR_FORM_KEY")
	t.Setenv("HARMLESS", "1")
	t.Setenv("TYPESAFE_API_KEY", "k")
	t.Setenv("KARMAX_HARNESS_ENV_PASSTHROUGH", "OUR_FORM_KEY, HARMLESS,TYPESAFE_API_KEY")
	Withhold("s3cret-of-OUR_FORM_KEY")
	got := names(HarnessEnv())
	if slices.Contains(got, "OUR_FORM_KEY") || slices.Contains(got, "TYPESAFE_API_KEY") || !slices.Contains(got, "HARMLESS") {
		t.Errorf("the harness is given %v", got)
	}
}

// Losing this name would make a session's `karmax work` the operator's.
func TestAStrictChildStillSaysWhoItIs(t *testing.T) {
	t.Setenv("KARMAX_WORK_ACTOR", "orchestrator:daemon")
	t.Setenv(SessionEnvVar, "strict")
	if !slices.Contains(names(ChildEnv()), "KARMAX_WORK_ACTOR") {
		t.Error("a child does not know whose it is")
	}
}
