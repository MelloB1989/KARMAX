package agent

import (
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

const pkgFleet = "../../../packaging/fleet"

func readPkg(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(pkgFleet, rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestShippedSettingsInvariants(t *testing.T) {
	t.Parallel()
	var s struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
		Env            map[string]string `json:"env"`
		EnabledPlugins map[string]bool   `json:"enabledPlugins"`
	}
	if err := json.Unmarshal(readPkg(t, "home/settings.json"), &s); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"AskUserQuestion", "EnterPlanMode", "ExitPlanMode"} {
		found := false
		for _, d := range s.Permissions.Deny {
			found = found || d == tool
		}
		if !found {
			t.Errorf("permissions.deny lacks %s: agents have no one to answer a prompt", tool)
		}
	}
	for k, want := range map[string]string{"CAVEMAN_DEFAULT_MODE": "megacave", "CAVEMAN_REINFORCE": "1", "DO_NOT_TRACK": "1",
		"ANTHROPIC_DEFAULT_OPUS_MODEL": "claude-opus-5-6", "ANTHROPIC_DEFAULT_SONNET_MODEL": "claude-sonnet-5-6"} {
		if got := s.Env[k]; got != want {
			t.Errorf("env %s = %q, want %q", k, got, want)
		}
	}
	if !s.EnabledPlugins["caveman@fleet-tools"] {
		t.Error("enabledPlugins lacks caveman@fleet-tools")
	}
	for k := range s.Env {
		if strings.Contains(k, "ANTHROPIC_BASE_URL") {
			t.Errorf("settings env sets %s: only agent-run may, and only while the engine is healthy", k)
		}
	}
}

// The default claude_version; agent-run recopies settings.json, so existing homes get the model pins too.
func TestShippedClaudeVersionPin(t *testing.T) {
	t.Parallel()
	if !strings.Contains(string(readPkg(t, "Dockerfile")), "\nARG CLAUDE_VERSION=2.1.356\n") {
		t.Error("Dockerfile does not default CLAUDE_VERSION to 2.1.356")
	}
	if !strings.Contains(string(readPkg(t, "agent-run")), `cp /opt/fleet/settings.json "$C/settings.json"`) {
		t.Error("agent-run no longer copies settings.json into the agent home")
	}
}

// cavemanReviewed is the reviewed subset the image copies from the caveman
// submodule; a new path in the Dockerfile needs a review and an edit here.
var cavemanReviewed = []string{
	"fleet/third_party/caveman/LICENSE",
	"fleet/third_party/caveman/NOTICE",
	"fleet/third_party/caveman/agents/cavecrew-builder.md",
	"fleet/third_party/caveman/agents/cavecrew-investigator.md",
	"fleet/third_party/caveman/agents/cavecrew-reviewer.md",
	"fleet/third_party/caveman/skills/cavecrew",
	"fleet/third_party/caveman/skills/caveman",
	"fleet/third_party/caveman/skills/megacave",
	"fleet/third_party/caveman/src/hooks/caveman-activate.js",
	"fleet/third_party/caveman/src/hooks/caveman-config.js",
	"fleet/third_party/caveman/src/hooks/caveman-mode-tracker.js",
	"fleet/third_party/caveman/src/hooks/caveman-parse.js",
	"fleet/third_party/caveman/src/hooks/caveman-stats.js",
	"fleet/third_party/caveman/src/hooks/package.json",
}

// dockerCopies maps each COPY'd source under third_party/caveman to the dir or
// file it lands on in the image (a trailing / on dst means "into").
func dockerCopies(t *testing.T) (srcs []string, placed map[string]bool) {
	t.Helper()
	placed = map[string]bool{}
	text := strings.ReplaceAll(string(readPkg(t, "Dockerfile")), "\\\n", " ")
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] != "COPY" {
			continue
		}
		args := f[1:]
		if strings.HasPrefix(args[0], "--") {
			continue
		}
		dst := args[len(args)-1]
		for _, src := range args[:len(args)-1] {
			if !strings.Contains(src, "third_party/caveman") || src == "fleet/third_party/" {
				continue
			}
			srcs = append(srcs, src)
			if strings.HasSuffix(dst, "/") {
				placed[path.Join(dst, path.Base(src))] = true
			} else {
				placed[dst] = true
			}
		}
	}
	return srcs, placed
}

func TestDockerfileCopiesReviewedCavemanSubset(t *testing.T) {
	t.Parallel()
	srcs, _ := dockerCopies(t)
	sort.Strings(srcs)
	if got, want := strings.Join(srcs, "\n"), strings.Join(cavemanReviewed, "\n"); got != want {
		t.Errorf("Dockerfile caveman COPY sources differ from the reviewed subset (review any new path, then update cavemanReviewed)\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestCavemanPluginFilesShipped(t *testing.T) {
	t.Parallel()
	_, placed := dockerCopies(t)
	const plugin = "/opt/fleet/plugins/fleet-tools/caveman"
	onImage := func(rel string) bool {
		p := path.Join(plugin, rel)
		if placed[p] {
			return true
		}
		for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
			if placed[d] {
				return true
			}
		}
		return false
	}
	// Our own plugin files come with the plugins dir copy.
	ours := func(rel string) bool {
		_, err := os.Stat(filepath.Join(pkgFleet, "home/plugins/fleet-tools/caveman", rel))
		return err == nil
	}

	var pj struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(readPkg(t, "home/plugins/fleet-tools/caveman/.claude-plugin/plugin.json"), &pj); err != nil {
		t.Fatal(err)
	}
	ref := regexp.MustCompile(`\$HOOK_ROOT/([^"\s]+)`)
	n := 0
	for ev, groups := range pj.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				m := ref.FindStringSubmatch(h.Command)
				if m == nil {
					t.Errorf("%s hook names no file under $HOOK_ROOT: %s", ev, h.Command)
					continue
				}
				n++
				if !onImage(m[1]) && !ours(m[1]) {
					t.Errorf("%s hook runs %s, which the Dockerfile does not put in the plugin dir", ev, m[1])
				}
			}
		}
	}
	if n == 0 {
		t.Error("plugin.json has no hook commands")
	}

	var mk struct {
		Plugins []struct{ Name, Source string } `json:"plugins"`
	}
	if err := json.Unmarshal(readPkg(t, "home/plugins/fleet-tools/.claude-plugin/marketplace.json"), &mk); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range mk.Plugins {
		if p.Name != "caveman" {
			continue
		}
		found = true
		src := strings.TrimPrefix(p.Source, "./")
		if src != "caveman" {
			t.Errorf("marketplace caveman source = %q, want ./caveman", p.Source)
		}
		if _, err := os.Stat(filepath.Join(pkgFleet, "home/plugins/fleet-tools", src, ".claude-plugin/plugin.json")); err != nil {
			t.Errorf("marketplace caveman source has no plugin.json: %v", err)
		}
	}
	if !found {
		t.Error("marketplace.json has no caveman entry")
	}
}

// The engine refuses a group-writable store dir, so agent-run tightens it
// before `engine serve` runs.
func TestAgentRunEngineStoreIs0700(t *testing.T) {
	// Not parallel: newLocal sets env with t.Setenv.
	l := newLocal(t)
	store := filepath.Join(l.work, ".caveman")
	if err := os.Mkdir(store, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(store, 0o775); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(l.home, "store.mode")
	for name, body := range map[string]string{
		"claude": "#!/bin/bash\nif [ \"$1\" = agents ]; then echo '[]'; exit 0; fi\nexec sleep 300\n",
		"fleetctl": `#!/bin/sh
case "$1 $2" in
  "engine serve") stat -c %a "$FLEET_WORK/.caveman" > "$HOME/store.mode"; exec sleep 300 ;;
  "engine status") exit 1 ;;
esac
`,
	} {
		if err := os.WriteFile(filepath.Join(l.bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed (it is in the image)")
	}
	code := t.TempDir()
	if err := os.Mkdir(filepath.Join(code, "repo"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := agentRun(t)
	cmd.Env = append(os.Environ(), "FLEET_AGENT=agent-03", "FLEET_SLOTS=1", "FLEET_CODE="+code)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if b, err := os.ReadFile(seen); err == nil && len(b) > 0 {
			if got := strings.TrimSpace(string(b)); got != "700" {
				t.Errorf("engine store dir mode at serve time = %s, want 700", got)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("engine serve never ran")
}

// /usr/local comes before /usr/bin on PATH and has claude: it is root's alone.
// tar as root keeps an archive's owner, which may be the agent's uid.
func TestUsrLocalIsRootsAlone(t *testing.T) {
	t.Parallel()
	text := strings.ReplaceAll(string(readPkg(t, "Dockerfile")), "\\\n", " ")
	n := 0
	for _, m := range regexp.MustCompile(`tar -x[^;|]*`).FindAllString(text, -1) {
		if strings.Contains(m, "-C /usr/local") {
			n++
			if !strings.Contains(m, "--no-same-owner") {
				t.Errorf("%q keeps the archive's owner", m)
			}
		}
	}
	if n < 6 {
		t.Errorf("found %d archives unpacked in /usr/local", n)
	}
	for _, want := range []string{
		"sha256sum /usr/local/lib/node_modules/@anthropic-ai/claude-code/bin/claude.exe > /opt/fleet/claude.sha256",
		"NPM_CONFIG_PREFIX=${HOME_DIR}/.local ", // the agents' own npm install -g
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the Dockerfile has no %s", want)
		}
	}
}
