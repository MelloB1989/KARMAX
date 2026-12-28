package switches

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func env(name, v string) Env {
	return func(n string) string {
		if n == name {
			return v
		}
		return ""
	}
}

// Every switch reads the same words the same way, and a value it does not
// know is its default, named in one warning that never holds the value.
func TestEverySwitchReadsTheSameWordsTheSameWay(t *testing.T) {
	const secret = "sk-ant-not-a-real-key-0000"
	for _, n := range Names() {
		s := specs[n]
		unset, _ := env(n, "").read(n)
		for _, v := range []string{"", "  "} {
			if got, ok := env(n, v).read(n); got != unset || !ok {
				t.Errorf("%s=%q: %q %v, want its default %q", n, v, got, ok, unset)
			}
		}
		if s.kind == flag || s.kind == level {
			for _, v := range []string{"1", "true", "ON", " Yes "} {
				if got, ok := env(n, v).read(n); got != s.on && !(s.kind == flag && got == "on") || !ok {
					t.Errorf("%s=%q: %q, want on", n, v, got)
				}
			}
			for _, v := range []string{"0", "false", "Off", " no "} {
				if got, ok := env(n, v).read(n); got != "" || !ok {
					t.Errorf("%s=%q: %q, want off", n, v, got)
				}
			}
			for _, l := range s.levels {
				if got, ok := env(n, strings.ToUpper(l)).read(n); got != l || !ok {
					t.Errorf("%s=%q: %q, want the level", n, l, got)
				}
			}
		}
		for _, v := range []string{"maybe", secret, "-5"} {
			e := env(n, v)
			if got, ok := e.read(n); got != unset || ok {
				t.Errorf("%s=%q: %q %v, want its default %q, unknown", n, v, got, ok, unset)
			}
			w := e.Check()
			if len(w) != 1 || !strings.Contains(w[0], n) || strings.Contains(w[0], v) {
				t.Errorf("%s=%q: warnings %q", n, v, w)
			}
		}
		if w := env(n, "").Check(); len(w) != 0 {
			t.Errorf("%s unset: warnings %q", n, w)
		}
	}
}

// What each switch of the page gives its reader, set and unset.
func TestWhatEachSwitchGives(t *testing.T) {
	type row struct {
		name, value string
		want        any
	}
	for _, r := range []row{
		{"KARMAX_COALESCE", "2s", 2 * time.Second},
		{"KARMAX_COALESCE", "0", time.Duration(0)},
		{"KARMAX_COALESCE", "0s", time.Duration(0)},
		{"KARMAX_COALESCE", "on", 2 * time.Second},
		{"KARMAX_COALESCE", "soon", time.Duration(0)},
		{"KARMAX_COALESCE_SHADOW", "1", 2 * time.Second},
		{"KARMAX_COALESCE_LOOPS", "0", time.Duration(0)},
		{"KARMAX_COALESCE_LOOPS", "45s", 45 * time.Second},
		{"KARMAX_COALESCE_LOOPS", "yes", 30 * time.Second},
		{"KARMAX_WORK_STICKY", "on", 30 * time.Minute},
		{"KARMAX_WORK_STICKY", "0", time.Duration(0)},
		{"KARMAX_WORK_STICKY", "10m", 10 * time.Minute},
		{"KARMAX_WORK_TAKE_UP", "", 30 * time.Minute},
		{"KARMAX_WORK_TAKE_UP", "off", 30 * time.Minute},
		{"KARMAX_WORK_ANSWER_WAIT", "", 2 * time.Minute},
		{"KARMAX_WORK_URGENT_WAIT", "2x", 2 * time.Minute},
		{"KARMAX_WORK_BEGIN_WAIT", "", time.Minute},
		{"KARMAX_WORK_BEGIN_WAIT", "OFF", time.Duration(-1)},
		{"KARMAX_WORK_BEGIN_WAIT", "no", time.Duration(-1)},
		{"KARMAX_WORK_BEGIN_WAIT", "90s", 90 * time.Second},
		{"KARMAX_WORK_CANDIDATES", "", 12},
		{"KARMAX_WORK_CANDIDATES", "0", 12},
		{"KARMAX_WORK_CANDIDATES", "5", 5},
		{"KARMAX_WORK_SESSIONS", "", 4},
		{"KARMAX_WORK_SESSIONS", "0", 0},
		{"KARMAX_MEMORY_AUTOFILES_MAX", "", 50},
		{"KARMAX_MEMORY_AUTOFILES_MAX", "lots", 50},
		{"KARMAX_WORK", "1", "on"},
		{"KARMAX_WORK", "true", "on"},
		{"KARMAX_WORK", "Shadow", "shadow"},
		{"KARMAX_WORK", "half", ""},
		{"KARMAX_MEMORY_SCOPES", "1", "on"},
		{"KARMAX_MEMORY_SCOPES", "shadow", "shadow"},
		{"KARMAX_MEMORY_FACTS", "told", "told"},
		{"KARMAX_MEMORY_FACTS", "mark", "mark"},
		{"KARMAX_MEMORY_FACTS", "yes", "on"},
		{"KARMAX_MEMORY_RECONCILE", "merge", "merge"},
		{"KARMAX_MEMORY_RECONCILE", "true", "on"},
		{"KARMAX_PEOPLE", "on", "on"},
		{"KARMAX_PEOPLE", "1", "on"},
		{"KARMAX_PEOPLE", "maybe", ""},
		{"KARMAX_WORK_CLAIMS", "true", true},
		{"KARMAX_WORK_NO_ASK_SYSTEM", "", true},
		{"KARMAX_WORK_NO_ASK_SYSTEM", "off", false},
		{"KARMAX_WORK_NO_ASK_SYSTEM", "typo", true},
		{"KARMAX_MEMORY_FIND", "yes", true},
		{"KARMAX_COMMS_REQUIRE_TOKEN", "TRUE", true},
		{"KARMAX_SELFSHIP", "2", false},
		{"KARMAX_JEV_DAILY", "", [2]int64{-1, -1}},
		{"KARMAX_JEV_DAILY", "5_000,20000000", [2]int64{5000, 20000000}},
		{"KARMAX_JEV_DAILY", ",7", [2]int64{-1, 7}},
		{"KARMAX_JEV_DAILY", "0", [2]int64{0, -1}},
		{"KARMAX_JEV_DAILY", "off", [2]int64{-1, -1}},
		{"KARMAX_JEV_DAILY", "5k", [2]int64{-1, -1}},
		{"KARMAX_JEV_DAILY", ",", [2]int64{-1, -1}},
	} {
		e := env(r.name, r.value)
		var got any
		switch r.want.(type) {
		case time.Duration:
			got = e.Duration(r.name)
		case int:
			got = e.Number(r.name)
		case string:
			got = e.Level(r.name)
		case bool:
			got = e.On(r.name)
		case [2]int64:
			c, tk := e.Limit(r.name)
			got = [2]int64{c, tk}
		}
		if got != r.want {
			t.Errorf("%s=%q: %v, want %v", r.name, r.value, got, r.want)
		}
	}
}

// Every switch the page lists is read here, but for those that hold an
// address, a token, a name or a marker rather than on or off.
func TestEverySwitchOfThePageIsReadHere(t *testing.T) {
	page, err := os.ReadFile("../../docs/switches.md")
	if err != nil {
		t.Fatal(err)
	}
	notSwitches := []string{"KARMAX_SESSION", "KARMAX_WORK_ACTOR", "KARMAX_WORK_MODEL", "KARMAX_CONTEXTBENCH_GITLOOM", "KARMAX_CONTEXTBENCH_GITLOOM_TOKEN",
		"KARMAX_FLEET_APPROVALS_TOKEN"}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^### (KARMAX_[A-Z0-9_]+)$`).FindAllStringSubmatch(string(page), -1) {
		listed[m[1]] = true
		if _, ok := specs[m[1]]; !ok && !slices.Contains(notSwitches, m[1]) {
			t.Errorf("%s is on the page but not read by this package", m[1])
		}
	}
	for _, n := range Names() {
		if !listed[n] {
			t.Errorf("%s is read here but not on the page", n)
		}
	}
}
