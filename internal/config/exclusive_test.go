package config

import (
	"strings"
	"testing"
	"time"
)

func TestValidateHarnessExclusive(t *testing.T) {
	base := func() *KarmaxConfig {
		return &KarmaxConfig{Harness: HarnessConfig{Enabled: true, Exclusive: true}}
	}
	cases := []struct {
		name string
		mod  func(*KarmaxConfig)
		want string // "" = valid
	}{
		{"plain exclusive", func(*KarmaxConfig) {}, ""},
		{"with fallback and alerts", func(c *KarmaxConfig) {
			c.Harness.APIFallbackAfter, c.Harness.AlertAfter, c.Harness.AlertSpace = "30m", "10m", "spaces/AAQA123"
		}, ""},
		{"zero fallback means never", func(c *KarmaxConfig) { c.Harness.APIFallbackAfter = "0" }, ""},
		{"needs the harness", func(c *KarmaxConfig) { c.Harness.Enabled = false }, "harness.enabled"},
		{"bad fallback duration", func(c *KarmaxConfig) { c.Harness.APIFallbackAfter = "soon" }, "api_fallback_after"},
		{"negative fallback", func(c *KarmaxConfig) { c.Harness.APIFallbackAfter = "-5m" }, "api_fallback_after"},
		{"bad alert duration", func(c *KarmaxConfig) { c.Harness.AlertAfter = "10" }, "alert_after"},
		{"alert space shape", func(c *KarmaxConfig) { c.Harness.AlertSpace = "Development" }, "alert_space"},
		{"global anthropic key refused", func(c *KarmaxConfig) {
			c.AI.Providers = map[string]ProviderConfig{"anthropic": {APIKey: "sk-ant-x"}}
		}, "api_key"},
		{"fallback without exclusive", func(c *KarmaxConfig) {
			c.Harness.Exclusive, c.Harness.APIFallbackAfter = false, "30m"
		}, "only applies"},
		{"not exclusive, global key fine", func(c *KarmaxConfig) {
			c.Harness.Exclusive = false
			c.AI.Providers = map[string]ProviderConfig{"anthropic": {APIKey: "sk-ant-x"}}
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := base()
			tc.mod(c)
			err := validateHarnessExclusive(c)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestHarnessDurations(t *testing.T) {
	h := HarnessConfig{}
	if h.FallbackAfter() != 0 || h.AlertAfterDuration() != 10*time.Minute {
		t.Fatalf("defaults: never / 10m, got %v / %v", h.FallbackAfter(), h.AlertAfterDuration())
	}
	h = HarnessConfig{APIFallbackAfter: "30m", AlertAfter: "5m"}
	if h.FallbackAfter() != 30*time.Minute || h.AlertAfterDuration() != 5*time.Minute {
		t.Fatalf("parsed: %v / %v", h.FallbackAfter(), h.AlertAfterDuration())
	}
}
