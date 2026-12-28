package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// modelsHost is an agent that says its models and runs nothing.
type modelsHost struct{ goneHost }

func (modelsHost) Models(context.Context) ([]claudemodels.Model, error) {
	return []claudemodels.Model{{ID: "default", Resolved: "claude-big-2"},
		{ID: "big", Resolved: "claude-big-2", Label: "Big", Efforts: []string{"low", "high", "max"}},
		{ID: "small", Resolved: "claude-small-1", Label: "Small", Efforts: []string{"low"}}}, nil
}

const settingGroups = `groups:
  operators:
    logins: [ada@example.com]
    allow: [{api: agents.chat, profiles: [helpdesk], models: [big], efforts: [low, high]}]
  readers:
    domain: example.org
    allow: [{api: agents.chat, profiles: [helpdesk]}]
profiles:
  helpdesk: {agents: ["agent-0*"], trusted: true}
`

func TestWhoMaySwitchAChatsModel(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write(settingGroups)
	man.Host, man.MaySet = func(string) agentchat.Host { return modelsHost{} }, m.g.ChatMaySet
	hers, his := m.chat(adaIP, `{"profile":"helpdesk"}`), m.chat(bobIP, `{"profile":"helpdesk"}`)
	set := func(ip, id, body string, code int, words string) (now fleetapi.ChatSettings) {
		t.Helper()
		rec := m.do(ip, "POST", chats+"/"+id+fleetapi.PathChatSettings, body)
		if rec.Code != code || !strings.Contains(rec.Body.String(), words) {
			t.Errorf("%s: %d %s, want %d %q", body, rec.Code, rec.Body, code, words)
		}
		json.Unmarshal(rec.Body.Bytes(), &now)
		return now
	}
	set(adaIP, hers.ID, `{"model":"big"}`, 400, "not known now")
	x, _ := man.Get(hers.ID)
	for end := time.Now().Add(10 * time.Second); len(man.Known(x)) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	now := set(adaIP, hers.ID, `{"model":"big","effort":"high"}`, 200, "")
	if now.Model == nil || now.Model.Label != "Big" || now.Effort != "high" || now.May == nil || len(now.May.Models) != 1 || strings.Join(now.May.Models[0].Efforts, " ") != "low high" {
		t.Errorf("answered %+v", now)
	}
	set(adaIP, hers.ID, `{}`, 400, "name a model")
	set(adaIP, hers.ID, `{"model":"small"}`, 400, "not among the models for you")
	set(adaIP, hers.ID, `{"effort":"xhigh"}`, 400, "does not know the effort")
	set(adaIP, hers.ID, `{"effort":"max"}`, 400, "not among those for you")
	set(bobIP, his.ID, `{"model":"big"}`, 403, "do not let you")
	set(bobIP, hers.ID, `{"model":"big"}`, 404, "")
	set(opIP, hers.ID, `{"model":"big"}`, 403, "only its owner")
	man.Allows = func(string, string) bool { return false }
	set(adaIP, hers.ID, `{"effort":"low"}`, 409, "no agent of its profile may run Big")

	// The entry that let her goes: the profile's own runs again.
	m.write(strings.Replace(settingGroups, ", models: [big], efforts: [low, high]", "", 1))
	if now, _ := man.Settings(hers.ID); now.Effort != "" {
		t.Errorf("without the right it runs with %+v", now)
	}
	m.codes(adaIP, map[string]int{"DELETE " + chats + "/" + hers.ID: 200})
}

// A switch over the API is in the open streams of the chat's owner, and of nobody who may not switch.
func TestASwitchOfAChatInTheStream(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	m.write(settingGroups)
	man.Host, man.MaySet = func(string) agentchat.Host { return modelsHost{} }, m.g.ChatMaySet
	hers, his := chats+"/"+m.chat(adaIP, `{"profile":"helpdesk"}`).ID, chats+"/"+m.chat(bobIP, `{"profile":"helpdesk"}`).ID
	s, other := streamOf(t, m.h, adaIP, hers+"/stream", ""), streamOf(t, m.h, bobIP, his+"/stream", "")
	// With the model too: when the agent says its models between the stream's two looks, a first event has only what she may switch to.
	s.until("what it runs with and what she may switch to", named("settings", `{"model":{"id":"big","label":"Big"},"may":{"models":[{"id":"big","label":"Big","efforts":["low","high"]}]}}`))
	for _, x := range []struct{ body, want string }{
		{`{"model":"big","effort":"high"}`, `{"model":{"id":"big","label":"Big"},"effort":"high","may":`},
		{`{"effort":"low"}`, `{"model":{"id":"big","label":"Big"},"effort":"low","may":`},
	} {
		if rec := m.do(adaIP, "POST", hers+fleetapi.PathChatSettings, x.body); rec.Code != 200 {
			t.Fatalf("%s: %d %s", x.body, rec.Code, rec.Body)
		}
		all := s.until("the switch", named("settings", ""))
		if got := all[len(all)-1].data; !strings.HasPrefix(got, x.want) {
			t.Errorf("%s: %s", x.body, got)
		}
	}
	if rec := m.do(bobIP, "POST", his+fleetapi.PathChatSettings, `{"model":"big"}`); rec.Code != 403 {
		t.Errorf("one who may not: %d", rec.Code)
	}
	if rec := m.do(bobIP, "DELETE", his, ""); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	for _, e := range other.until("its end", named("status", "ended")) {
		if e.name == "settings" {
			t.Errorf("told to one who may not switch: %+v", e)
		}
	}
	// The right to switch goes, the one to chat stays: the stream lives on without a word of settings.
	m.write(strings.Replace(settingGroups, ", models: [big], efforts: [low, high]", "", 1))
	time.Sleep(2 * streamLook)
	if rec := m.do(adaIP, "DELETE", hers, ""); rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	for _, e := range s.until("its end", named("status", "ended")) {
		if e.name == "settings" {
			t.Errorf("without the right: %+v", e)
		}
	}
}
