package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestCleanupPolicy(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name   string
		p      CleanupPolicy
		onDone bool
		keep   time.Duration
		bad    bool
	}{
		{name: "defaults", onDone: true, keep: 24 * time.Hour},
		{name: "off", p: CleanupPolicy{OnDone: &off}, keep: 24 * time.Hour},
		{name: "remote and keep", p: CleanupPolicy{RescueRemote: "backup", KeepFailedRescue: 48 * time.Hour}, onDone: true, keep: 48 * time.Hour},
		{name: "url", p: CleanupPolicy{RescueRemote: "git@example.com:op/repo.git"}, onDone: true, keep: 24 * time.Hour},
		{name: "an option", p: CleanupPolicy{RescueRemote: "--upload-pack=x"}, onDone: true, keep: 24 * time.Hour, bad: true},
		{name: "spaces", p: CleanupPolicy{RescueRemote: "a b"}, onDone: true, keep: 24 * time.Hour, bad: true},
		{name: "negative cap", p: CleanupPolicy{RescueMaxFile: -1}, onDone: true, keep: 24 * time.Hour, bad: true},
		{name: "keep too short", p: CleanupPolicy{KeepFailedRescue: time.Minute}, onDone: true, keep: time.Minute, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.RemoveOnDone(); got != tc.onDone {
				t.Errorf("RemoveOnDone %v, want %v", got, tc.onDone)
			}
			if got := tc.p.FailedRescueFor(); got != tc.keep {
				t.Errorf("FailedRescueFor %v, want %v", got, tc.keep)
			}
			if c := tc.p.MaxRescueFile(); c != 5<<20 && tc.p.RescueMaxFile <= 0 {
				t.Errorf("MaxRescueFile %d", c)
			}
			if err := tc.p.Validate(); (err != nil) != tc.bad {
				t.Errorf("Validate: %v", err)
			}
		})
	}
}

// Embedded inline, the policy reads from cleanup: beside its other keys.
func TestCleanupPolicyReadsInline(t *testing.T) {
	var c struct {
		Every         time.Duration `yaml:"every"`
		CleanupPolicy `yaml:",inline"`
	}
	if err := yaml.Unmarshal([]byte("every: 2h\non_done: false\nrescue_remote: backup\nkeep_failed_rescue: 36h\nrescue_max_file: 1024\n"), &c); err != nil {
		t.Fatal(err)
	}
	if c.Every != 2*time.Hour || c.RemoveOnDone() || c.RescueRemote != "backup" || c.FailedRescueFor() != 36*time.Hour || c.MaxRescueFile() != 1024 {
		t.Fatalf("read %+v", c)
	}
}

// fleet.yaml's cleanup block sets the policy beside the pass's own keys, and
// a bad one is refused.
func TestFleetYAMLsCleanupBlockSetsThePolicy(t *testing.T) {
	c, err := Parse([]byte(example))
	if err != nil || !c.Cleanup.RemoveOnDone() || c.Cleanup.RescueRemote != "" || c.Cleanup.FailedRescueFor() != 24*time.Hour {
		t.Fatalf("default = %+v, %v", c.Cleanup, err)
	}
	c, err = Parse([]byte(example + "cleanup: {every: 12h, on_done: false, rescue_remote: backup, keep_failed_rescue: 36h}\n"))
	if err != nil || c.Cleanup.Every != 12*time.Hour || c.Cleanup.RemoveOnDone() || c.Cleanup.RescueRemote != "backup" || c.Cleanup.FailedRescueFor() != 36*time.Hour {
		t.Fatalf("set = %+v, %v", c.Cleanup, err)
	}
	for _, bad := range []string{"cleanup: {keep_failed_rescue: 5m}\n", "cleanup: {rescue_remote: --mirror}\n"} {
		if _, err := Parse([]byte(example + bad)); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
