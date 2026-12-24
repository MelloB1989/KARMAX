package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// switchName is a KARMAX switch as the code and the page name it. One that
// ends in "_" is a family's prefix (KARMAX_WORK_*), not a switch.
var switchName = regexp.MustCompile(`KARMAX_[A-Z0-9_]+`)

// TestEverySwitchIsOnThePage scans the code for KARMAX_ switches: each one not
// of the first round must be on switches.md, and every switch the page names
// must still be in the code.
func TestEverySwitchIsOnThePage(t *testing.T) {
	page, err := os.ReadFile("switches.md")
	if err != nil {
		t.Fatal(err)
	}
	inCode := map[string]bool{}
	err = filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata", ".worktrees":
				return filepath.SkipDir
			}
			// Another module (fleet) is not KARMAX's.
			if p != ".." {
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, n := range switchName.FindAllString(string(b), -1) {
			if !strings.HasSuffix(n, "_") {
				inCode[n] = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	onPage := map[string]bool{}
	for _, n := range switchName.FindAllString(string(page), -1) {
		if !strings.HasSuffix(n, "_") {
			onPage[n] = true
		}
	}
	for n := range inCode {
		if !onPage[n] && !slices.Contains(firstRound, n) {
			t.Errorf("%s is in the code but not on docs/switches.md", n)
		}
	}
	for n := range onPage {
		if !inCode[n] {
			t.Errorf("docs/switches.md names %s, which the code no longer reads", n)
		}
	}
}

// firstRound are the switches of the first round, documented elsewhere.
var firstRound = []string{
	"KARMAX_ALLOW_PRIVATE_HTTP",
	"KARMAX_API_PORT",
	"KARMAX_API_TOKEN",
	"KARMAX_API_URL",
	"KARMAX_AWS_ALARM_LOOKBACK",
	"KARMAX_AWS_ALIASES",
	"KARMAX_AWS_COST_INCLUDE_CREDITS",
	"KARMAX_AWS_COST_RECHECK",
	"KARMAX_AWS_COST_SPIKE_FACTOR",
	"KARMAX_AWS_COST_SPIKE_FLOOR",
	"KARMAX_AWS_COST_TRAILING_DAYS",
	"KARMAX_AWS_PROFILES",
	"KARMAX_BIN",
	"KARMAX_BROWSER_PATH",
	"KARMAX_DATA_DIR",
	"KARMAX_DB_URL",
	"KARMAX_GCHAT_MEMORY",
	"KARMAX_GH_PATH",
	"KARMAX_GITHUB_ACCOUNTS",
	"KARMAX_GITHUB_OWN_ONLY",
	"KARMAX_GITHUB_SCOPE",
	"KARMAX_GOG_PATH",
	"KARMAX_GOOGLE_ACCOUNT",
	"KARMAX_GWS_CONFIG_DIRS",
	"KARMAX_GWS_PATH",
	"KARMAX_HARNESS_ENV_PASSTHROUGH",
	"KARMAX_LOOPS_DIR",
	"KARMAX_LOOPS_REGISTRY",
	"KARMAX_LOOP_",
	"KARMAX_LOOP_ALLOW_COMMUNITY",
	"KARMAX_LOOP_COLD_SCAN_",
	"KARMAX_LOOP_REGISTRIES",
	"KARMAX_LOOP_REVOKED",
	"KARMAX_LOOP_TRACE",
	"KARMAX_LOOP_WA_MONITOR_OPERATOR_NAME",
	"KARMAX_MDNS_HOST",
	"KARMAX_MEMORY_ANTHROPIC_API_KEY",
	"KARMAX_MEMORY_ANTHROPIC_WORKSPACE",
	"KARMAX_MEMORY_NAMESPACE",
	"KARMAX_OAUTH_CALLBACK_HOST",
	"KARMAX_OAUTH_CALLBACK_PORT",
	"KARMAX_OPERATOR_NAME",
	"KARMAX_POSTHOG_ACCOUNTS",
	"KARMAX_RECIPES_DIR",
	"KARMAX_REGISTRY",
	"KARMAX_REVIEW_EXPIRE_AFTER",
	"KARMAX_SLACK_BOT_TOKEN",
	"KARMAX_SOCIAL_ALLOW",
	"KARMAX_SOCIAL_DRY_RUN",
	"KARMAX_SOCIAL_FORBIDDEN",
	"KARMAX_SOCIAL_MIN_GAP",
	"KARMAX_SOCIAL_PER_DAY",
	"KARMAX_SOCIAL_POSTING",
	"KARMAX_SOURCE_",
	"KARMAX_SOURCE_AWS",
	"KARMAX_SOURCE_GCAL",
	"KARMAX_SOURCE_GCHAT",
	"KARMAX_SOURCE_GITHUB",
	"KARMAX_SOURCE_GMAIL",
	"KARMAX_SOURCE_GMAIL_",
	"KARMAX_SOURCE_GMAIL_AUTOMATED",
	"KARMAX_SOURCE_GMAIL_EVERY",
	"KARMAX_SOURCE_GMAIL_LOOKBACK",
	"KARMAX_SOURCE_GMAIL_SKIP_CATEGORIES",
	"KARMAX_SOURCE_GMAIL_URGENT",
	"KARMAX_SOURCE_POSTHOG",
	"KARMAX_SOURCE_POSTHOG_ANOMALY",
	"KARMAX_SOURCE_POSTHOG_ANOMALY_CHANGE",
	"KARMAX_SOURCE_POSTHOG_ANOMALY_MIN",
	"KARMAX_SOURCE_POSTHOG_ANOMALY_TOP",
	"KARMAX_SOURCE_POSTHOG_BASELINE",
	"KARMAX_SOURCE_POSTHOG_ERRORS_EVERY",
	"KARMAX_SOURCE_POSTHOG_EVERY",
	"KARMAX_SOURCE_POSTHOG_METRICS",
	"KARMAX_SOURCE_POSTHOG_SPIKE_COOLDOWN",
	"KARMAX_SOURCE_POSTHOG_SPIKE_FACTOR",
	"KARMAX_SOURCE_POSTHOG_SPIKE_MIN",
	"KARMAX_SOURCE_POSTHOG_WINDOW",
	"KARMAX_SOURCE_SLACK",
	"KARMAX_SOURCE_SLACK_ACTIVE",
	"KARMAX_SOURCE_SLACK_CALLS",
	"KARMAX_SOURCE_SLACK_DENY",
	"KARMAX_SOURCE_SLACK_DORMANT",
	"KARMAX_SOURCE_SLACK_EVERY",
	"KARMAX_SOURCE_SLACK_LOOKBACK",
	"KARMAX_SOURCE_SLACK_MENTION_QUERY",
	"KARMAX_SRC",
	"KARMAX_TIMEZONE",
	"KARMAX_VOICE",
	"KARMAX_VOICE_AMEND_THRESHOLD",
	"KARMAX_VOICE_ANTHROPIC_API_KEY",
	"KARMAX_VOICE_ANTHROPIC_WORKSPACE",
	"KARMAX_VOICE_BEDROCK_API_KEY",
	"KARMAX_VOICE_CALLED_THRESHOLD",
	"KARMAX_VOICE_DONE_THRESHOLD",
	"KARMAX_VOICE_END_THRESHOLD",
	"KARMAX_VOICE_LOOKUP_MS",
	"KARMAX_VOICE_PROMISE_THRESHOLD",
	"KARMAX_VOICE_RESPOND_THRESHOLD",
	"KARMAX_VOICE_STOP_THRESHOLD",
	"KARMAX_WACLI_API_URL",
	"KARMAX_WACLI_PATH",
	"KARMAX_WA_LISTEN",
	"KARMAX_WA_MEMORY",
	"KARMAX_WA_MEMORY_",
	"KARMAX_WA_MEMORY_SINCE",
	"KARMAX_WEBHOOK_PORT",
	"KARMAX_WORKDIR",
}
