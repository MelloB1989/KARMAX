package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/resources"
)

func TestReadDigest(t *testing.T) {
	at := time.Date(2026, 11, 30, 9, 0, 5, 0, time.UTC)
	b, _ := json.Marshal(latestOutput{Text: "Tech news digest: a model shipped", At: at})
	kv := map[string]string{latestGroup + "/tech-news": string(b), latestGroup + "/broken": "{"}
	get := func(g, k string) (string, bool, error) { v, ok := kv[g+"/"+k]; return v, ok, nil }

	d, ok := readDigest(get, "tech-news")
	if !ok || d.Source != "tech-news" || d.Text != "Tech news digest: a model shipped" || !d.At.Equal(at) {
		t.Fatalf("digest: %+v %v", d, ok)
	}
	if _, ok := readDigest(get, "missing"); ok {
		t.Fatal("no digest kept")
	}
	if _, ok := readDigest(get, "broken"); ok {
		t.Fatal("an unreadable record is no digest")
	}
	failing := func(string, string) (string, bool, error) { return "", false, errors.New("db") }
	if _, ok := readDigest(failing, "tech-news"); ok {
		t.Fatal("a store error is no digest")
	}
}

func probedMonitor(t *testing.T) *resources.Monitor {
	t.Helper()
	run := resources.RunnerFunc(func(_ context.Context, h resources.Host, _ string) (string, error) {
		if h.Name == "old-laptop" {
			return "", errors.New("ssh: connect to host spare-laptop port 22: Connection timed out")
		}
		return "cores 32\nload 1.25\nmemkb 50331648\ndiskkb 1048576000 524288000\n", nil
	})
	m := resources.NewMonitor([]resources.Host{
		{Name: "home-box", Role: resources.RoleSelf},
		{Name: "builder", SSH: "ops@builder.example.com", Role: resources.RoleBuild, Notes: "for builds"},
		{Name: "old-laptop", SSH: "spare-laptop", Role: resources.RoleSpare},
	}, run, time.Second)
	m.Tick(context.Background())
	return m
}

// Item 8: a task's brief is written once into its workdir, which may be a
// checkout a session commits from. It carries the rule and where to look,
// never a host, an address or a state that would go stale.
func TestTaskBriefCarriesTheRuleOnly(t *testing.T) {
	rt := &KarmaxRuntime{resources: probedMonitor(t), cfg: &config.KarmaxConfig{}}
	got := withMachines("Do the task.\n", rt.taskMachinesNote())
	for _, want := range []string{"Do the task.\n\n## Machines", resources.HeavyWorkRule, "resources.status"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lacks %q:\n%s", want, got)
		}
	}
	for _, never := range []string{"builder", "old-laptop", "ops@", "spare-laptop", "for builds", " up", "down"} {
		if strings.Contains(strings.TrimPrefix(got, "Do the task."), never) && !strings.Contains(resources.HeavyWorkRule+resources.StatusHint, never) {
			t.Fatalf("the task brief carries %q:\n%s", never, got)
		}
	}
	if withMachines("Do the task.", "") != "Do the task." {
		t.Fatal("no note, brief unchanged")
	}
	rt.cfg.Resources.SessionGuard = "off"
	if rt.taskMachinesNote() != "" || rt.sessionGuard() != "" {
		t.Fatal("session_guard off leaves the rule out")
	}
}

func TestRootBriefCarriesTheMachines(t *testing.T) {
	root := t.TempDir()
	rt := &KarmaxRuntime{resources: probedMonitor(t)}
	if err := writeRootBriefWith(root, "", rt.machinesBrief()); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "CLAUDE.md"))
	if !strings.HasPrefix(string(raw), rootBrief) || !strings.Contains(string(raw), "## Machines") || !strings.Contains(string(raw), resources.HeavyWorkRule) {
		t.Fatalf("root brief:\n%s", raw)
	}
}

func TestResourcesStatusTool(t *testing.T) {
	tool := &resourcesStatusTool{mon: probedMonitor(t)}
	res, err := tool.Execute(context.Background(), nil)
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
	out := res.Output.(map[string]any)
	hosts := out["hosts"].([]map[string]any)
	if len(hosts) != 3 || out["rule"] != resources.HeavyWorkRule {
		t.Fatalf("out: %+v", out)
	}
	b, laptop := hosts[1], hosts[2]
	if b["up"] != true || b["cores"] != 32 || b["ssh"] != "ops@builder.example.com" {
		t.Fatalf("builder: %+v", b)
	}
	if laptop["up"] != false || laptop["last_error"] != "no answer in time" {
		t.Fatalf("laptop: %+v", laptop)
	}
	if r, _ := (&resourcesStatusTool{}).Execute(context.Background(), nil); r.IsError {
		t.Fatal("no monitor is not an error")
	}
}
