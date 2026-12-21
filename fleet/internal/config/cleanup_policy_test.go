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
		{name: "keep too short", p: CleanupPolicy{KeepFailedRescue: time.Minute}, onDone: true, keep: time.Minute, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.RemoveOnDone(); got != tc.onDone {
				t.Errorf("RemoveOnDone %v, want %v", got, tc.onDone)
			}
			if got := tc.p.FailedRescueFor(); got != tc.keep {
				t.Errorf("FailedRescueFor %v, want %v", got, tc.keep)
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
	if err := yaml.Unmarshal([]byte("every: 2h\non_done: false\nrescue_remote: backup\nkeep_failed_rescue: 36h\n"), &c); err != nil {
		t.Fatal(err)
	}
	if c.Every != 2*time.Hour || c.RemoveOnDone() || c.RescueRemote != "backup" || c.FailedRescueFor() != 36*time.Hour {
		t.Fatalf("read %+v", c)
	}
	if c.Policy().RescueRemote != "backup" {
		t.Fatal("Policy is not promoted")
	}
}
