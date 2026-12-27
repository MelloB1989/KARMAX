package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var someModels = []claudemodels.Model{
	{ID: "default", Resolved: "claude-opus-5-6", Label: "Default", Efforts: claudemodels.Efforts},
	{ID: "opus", Resolved: "claude-opus-5-6", Label: "Opus 5.6", Efforts: claudemodels.Efforts},
	{ID: "sonnet", Resolved: "claude-sonnet-5-6", Label: "Sonnet 5.6", Efforts: []string{"low", "medium", "high"}},
	{ID: "haiku", Resolved: "claude-haiku-5-5", Label: "Haiku"},
}

func saysMay(m *fleetapi.ChatMay) string {
	if m == nil {
		return "nil"
	}
	var l []string
	for _, x := range m.Models {
		l = append(l, x.ID+":"+strings.Join(x.Efforts, ","))
	}
	return strings.Join(l, " ")
}

func TestMayOf(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]struct {
		rules []allow.Rule
		want  string
	}{
		"nothing named":      {[]allow.Rule{{}}, "nil"},
		"no rule":            {nil, "nil"},
		"all":                {[]allow.Rule{{Models: []string{"*"}, Efforts: []string{"*"}}}, "opus:low,medium,high,xhigh,max sonnet:low,medium,high haiku:"},
		"a model alone":      {[]allow.Rule{{Models: []string{"sonnet"}}}, "sonnet:"},
		"by its full name":   {[]allow.Rule{{Models: []string{"claude-sonnet-*"}, Efforts: []string{"high", "low", "max"}}}, "sonnet:low,high"},
		"one it has not":     {[]allow.Rule{{Models: []string{"other"}, Efforts: []string{"*"}}}, "nil"},
		"each by its own":    {[]allow.Rule{{Models: []string{"opus"}, Efforts: []string{"max"}}, {Models: []string{"sonnet"}, Efforts: []string{"low"}}}, "opus:max sonnet:low"},
		"two for one, added": {[]allow.Rule{{Models: []string{"opus"}, Efforts: []string{"max"}}, {Models: []string{"opus"}, Efforts: []string{"low"}}}, "opus:low,max"},
	} {
		if got := saysMay(mayOf(k.rules, someModels)); got != k.want {
			t.Errorf("%s: %q, want %q", name, got, k.want)
		}
	}
	if mayOf([]allow.Rule{{Models: []string{"*"}}}, nil) != nil {
		t.Error("before the models are known")
	}
}

// switchFake is a chatFake whose sessions can be switched.
type switchFake struct {
	*chatFake
	none bool // Claude Code has not said its models
	err  error
	now  fleetapi.ChatSettings
	set  []fleetapi.ChatSet
}

func (f *switchFake) Models() []claudemodels.Model {
	if f.none {
		return nil
	}
	return someModels
}

func (f *switchFake) Settings(context.Context, string, string) (fleetapi.ChatSettings, error) {
	return f.now, nil
}

func (f *switchFake) Switch(_ context.Context, _ string, want fleetapi.ChatSet, may func() error) error {
	if f.err != nil {
		return f.err
	}
	if err := may(); err != nil {
		return err
	}
	f.set = append(f.set, want)
	if want.Model != "" {
		f.now.Model = &fleetapi.ChatModel{ID: want.Model, Label: want.Model}
	}
	if want.Effort != "" {
		f.now.Effort = want.Effort
	}
	return nil
}

func switchRig(t *testing.T) (*chatRig, *switchFake) {
	c := deskRig(t)
	f := &switchFake{chatFake: c.f, now: fleetapi.ChatSettings{Model: &fleetapi.ChatModel{ID: "opus", Label: "Opus 5.6"}, Effort: "medium"}}
	c.useDesk(f)
	c.yaml(fmt.Sprintf(`groups:
  writers:
    logins: [friend@example.com]
    as_operator: true
    allow:
      - {api: desk.view, sessions: ["*"]}
      - {api: desk.send, sessions: ["lead-*"], models: [opus, sonnet], efforts: [low, high, max]}
      - {api: desk.send, sessions: [desk-1]}
      - {api: desk.create, sessions: ["op-*"], dirs: [%q], models: [opus], efforts: [high]}
  readers:
    logins: [stranger@other.org]
    allow: [{api: desk.view, sessions: ["*"]}]
`, c.root))
	return c, f
}

func TestSwitchingASession(t *testing.T) {
	t.Parallel()
	c, f := switchRig(t)
	for _, k := range []struct {
		name, ip, id, body string
		want               int
	}{
		{"both", friendIP, "lead-docs", `{"model":"sonnet","effort":"low"}`, 200},
		{"an effort for the one it has", friendIP, "lead-docs", `{"effort":"high"}`, 200},
		{"an effort that one has not", friendIP, "lead-docs", `{"effort":"max"}`, 403},
		{"an effort not given", friendIP, "lead-docs", `{"model":"opus","effort":"medium"}`, 403},
		{"a model not given", friendIP, "lead-docs", `{"model":"haiku"}`, 403},
		{"keys for a model", friendIP, "lead-docs", `{"model":"opus\n/exit"}`, 403},
		{"nothing", friendIP, "lead-docs", `{}`, 400},
		{"where the entry names no models", friendIP, "desk-1", `{"model":"opus"}`, 403},
		{"a reader", outIP, "lead-docs", `{"model":"opus"}`, 403},
		{"somebody else", ramIP, "lead-docs", `{"model":"opus"}`, 403},
		{"an admin", opIP, "desk-1", `{"model":"haiku"}`, 200},
	} {
		n := len(f.set)
		rec := c.do(k.ip, "POST", chats+"/"+k.id+"/settings", k.body)
		if rec.Code != k.want || (len(f.set) > n) != (k.want == 200) {
			t.Errorf("%s: %d %s, want %d; %v", k.name, rec.Code, rec.Body, k.want, f.set[n:])
		}
	}
	rec := c.do(friendIP, "POST", chats+"/lead-docs/settings", `{"model":"sonnet","effort":"high"}`)
	var got fleetapi.ChatSettings
	if json.Unmarshal(rec.Body.Bytes(), &got); got.Model == nil || got.Model.ID != "sonnet" || got.Effort != "high" || saysMay(got.May) != "opus:low,high,max sonnet:low,high" {
		t.Errorf("%s", rec.Body)
	}
	f.err = fmt.Errorf("%w: it is at work", desk.ErrNotTaking)
	if rec := c.do(friendIP, "POST", chats+"/lead-docs/settings", `{"model":"opus"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "at work") {
		t.Errorf("at work: %d %s", rec.Code, rec.Body)
	}
	f.err, f.none = nil, true
	if rec := c.do(friendIP, "POST", chats+"/lead-docs/settings", `{"model":"opus"}`); rec.Code != http.StatusConflict {
		t.Errorf("before the models are known: %d %s", rec.Code, rec.Body)
	}
}

func TestStartingWithAnEffort(t *testing.T) {
	t.Parallel()
	c, _ := switchRig(t)
	base := c.root[strings.LastIndex(c.root, "/")+1:]
	for effort, want := range map[string]int{"high": 200, "low": 403, "high --x": 400} {
		if rec := c.do(friendIP, "POST", chats, fmt.Sprintf(`{"folder":%q,"title":"x","model":"opus","effort":%q}`, base, effort)); rec.Code != want {
			t.Errorf("%s: %d %s", effort, rec.Code, rec.Body)
		}
	}
	if m := c.f.made[len(c.f.made)-1]; m.Command != deskCommand+" --model opus --effort high" {
		t.Errorf("%q", m.Command)
	}
	if rec := c.do(friendIP, "GET", fleetapi.PathChatFolders, ""); !strings.Contains(rec.Body.String(), `"may":{"models":[{"id":"opus","label":"Opus 5.6","efforts":["high"]}]}`) {
		t.Errorf("%s", rec.Body)
	}
}

func TestEffortsAreChecked(t *testing.T) {
	t.Parallel()
	for entry, want := range map[string]string{
		`{api: desk.send, sessions: [a], efforts: [low]}`:                  "efforts needs models",
		`{api: desk.send, sessions: [a], models: [opus], efforts: [huge]}`: "want some of low",
		`{api: desk.view, sessions: [a], models: [opus]}`:                  "models",
	} {
		c := newChatRig(t)
		c.yaml("groups:\n  g:\n    logins: [stranger@other.org]\n    allow: [" + entry + "]\n")
		c.do(outIP, "GET", chats, "")
		if w := c.g.Warning(); !strings.Contains(w, want) {
			t.Errorf("%s: %q, want %q", entry, w, want)
		}
	}
}
