package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// whoseRuntime has one agent, whose operator writes from 15550100001.
func whoseRuntime(t *testing.T) (*KarmaxRuntime, *fakeWhatsApp) {
	t.Helper()
	rt, wa := criticalRuntime(t, policy.Default())
	rt.agents = agent.NewRegistry(rt.bus, rt.store, zap.NewNop())
	factory := memory.NewFactory(t.TempDir(), rt.store, zap.NewNop())
	a, err := rt.agents.Register(agent.AgentDef{ID: "nexus", Name: "Test agent", Provider: "none", Model: "none"},
		factory.For("nexus", ""), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.SetOperatorChats([]string{"15550100001"})
	rt.loopDefaultAgent = "nexus"
	return rt, wa
}

// A file a task names is checked too, and a refused one is not tried forever.
func TestATasksFileIsCheckedAndARefusalIsSaidOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	report, secret := filepath.Join(home, "report.pdf"), filepath.Join(home, ".env")
	for _, p := range []string{report, secret} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rt, wa := whoseRuntime(t)
	for i, c := range []struct {
		to, path string
		refused  bool
	}{
		{"15550100001", report, false}, {"15550100001", secret, true}, {"15550100002", report, true},
	} {
		d := store.Delivery{Key: "task:none:1:0" + string(rune('1'+i)), ChannelID: "wa", Target: c.to, Content: "[file]", FilePath: c.path}
		before := len(wa.all())
		for range 2 {
			if err := rt.deliverOwed(d); err != nil {
				t.Errorf("%s to %s stays owed: %v", c.path, c.to, err)
			}
		}
		said := wa.all()[before:]
		if c.refused != (len(said) == 1 && strings.Contains(said[0], "could not send")) || len(said) > 1 {
			t.Errorf("%s to %s: the chat was told %q", c.path, c.to, said)
		}
	}
}

func TestWhoStartedARunDecidesWhatItSends(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WHATSAPP_OPERATOR_CHATS", "15550100001")
	report := filepath.Join(home, "report.pdf")
	if err := os.WriteFile(report, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	event := func(kind string, more ...any) loopkit.Trigger {
		p := map[string]any{"event_kind": kind}
		for i := 0; i+1 < len(more); i += 2 {
			p[more[i].(string)] = more[i+1]
		}
		return loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: p}
	}
	rt, _ := whoseRuntime(t)
	for name, c := range map[string]struct {
		trigger loopkit.Trigger
		sends   bool
	}{
		"a scheduled report":       {loopkit.Trigger{Kind: loopkit.TriggerSchedule}, true},
		"run by hand":              {loopkit.Trigger{Kind: loopkit.TriggerManual}, true},
		"a timer":                  {loopkit.Trigger{Kind: loopkit.TriggerTimer}, true},
		"the operator's message":   {event("comms.message", "channel_id", "15550100001@s.whatsapp.net"), true},
		"finished background work": {event("delegation.completed"), true},
		"somebody's message":       {event("comms.message", "channel_id", "15550100002@s.whatsapp.net"), false},
		"a Chat message":           {event("gchat.message"), false},
		"an account's event":       {event("webhook.fired"), false},
		"a connector's event":      {event("x.opened", "connector", "x"), false},
		"a webhook saying timer":   {event("timer.fired", "_webhook", "form"), false},
		"a loop's webhook":         {loopkit.Trigger{Kind: loopkit.TriggerWebhook}, false},
	} {
		k := &loopKit{rt: rt, agentID: "nexus", trigger: c.trigger}
		f, _, err := fsscope.OpenToSend(k.startedBy(t.Context()), report)
		if err == nil {
			f.Close()
		}
		if (err == nil) != c.sends {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTheConfiguredPlacesAreNeverSent(t *testing.T) {
	t.Setenv("KARMAX_DB_URL", "")
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir, cfg.Karmax.NeverSend = "/srv/k", []string{"/srv/private"}
	cfg.Database.URL = "sqlite:///srv/db/k.db?_x=1"
	cfg.CallArchive.Logs.Karmax = []string{"/var/log/k.log"}
	r := sendRules(cfg)
	if r.DataDir != "/srv/k" || len(r.Never) != 1 || len(r.Own) != 5 || r.Own[0] != "/var/log/k.log" || r.Own[1] != "/srv/db/k.db" {
		t.Errorf("%+v", r)
	}
	cfg.Database.URL = "postgres://u:p@192.0.2.1/k"
	if r := sendRules(cfg); len(r.Own) != 1 {
		t.Errorf("a database that is no file: %v", r.Own)
	}
}
