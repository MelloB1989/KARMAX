package agentchat

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What a chat's owner switched it to. It is kept with the chat, so it holds on
// every agent and after a sleep, and is held against the owner's right at
// each turn: what the right does not give any more, the profile's own replaces.

// Choice is a model as Claude Code named it when it was chosen, with an effort, "" for the model's own.
type Choice struct {
	Model  claudemodels.Model `json:"model"`
	Effort string             `json:"effort,omitempty"`
}

const (
	modelsFor   = time.Hour   // how long the models are taken as known
	modelsRetry = time.Minute // and when they are asked for again after a failure
)

// catalogue is the models that the agents' Claude Code has. Manager.mu.
type catalogue struct {
	all    []claudemodels.Model
	due    time.Time
	asking bool
}

// ModelsHost is a Host that can say which models its Claude Code has.
type ModelsHost interface {
	Models(ctx context.Context) ([]claudemodels.Model, error)
}

// ErrSwitch is a switch that cannot be, in words for the person.
type ErrSwitch struct{ error }

// ErrNoAgentFor is a switch to a model that no agent of the profile may run.
type ErrNoAgentFor struct{ error }

// known are the models, those of the last answer while they are asked for
// anew from an agent that a chat can run on. m.mu is held.
func (m *Manager) known(c Chat) []claudemodels.Model {
	now := time.Now()
	if m.models.asking || now.Before(m.models.due) || m.Host == nil || !switching(m.Config()) {
		return m.models.all
	}
	var from ModelsHost
	for _, a := range append(slices.Clone(c.Used), m.agents(m.Config().Profiles[c.Profile], false)...) {
		if why, _ := m.free(a, now); why == "" {
			if h, ok := m.Host(a).(ModelsHost); ok {
				from = h
				break
			}
		}
	}
	if from == nil {
		return m.models.all
	}
	m.models.asking = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		all, err := from.Models(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.models.asking, m.models.due = false, time.Now().Add(modelsFor)
		if err != nil {
			m.models.due = time.Now().Add(modelsRetry)
			m.Log("chats: which models there are is not known: %v", err)
			return
		}
		m.models.all = all
		close(m.changed) // whoever shows a chat's settings has more to show
		m.changed = make(chan struct{})
	}()
	return m.models.all
}

// switching says that some entry lets people switch: without one no agent is asked.
func switching(conf custom.Config) bool {
	for _, g := range conf.Groups {
		if slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == allow.AgentsChat && len(r.Models) > 0 }) {
			return true
		}
	}
	return false
}

// Known are the models that can be chosen for a chat, none until an agent has said them.
func (m *Manager) Known(c Chat) []claudemodels.Model {
	m.mu.Lock()
	defer m.mu.Unlock()
	return claudemodels.Named(m.known(c))
}

// choice is what the chat was switched to, as far as its owner may have it now; nil for nothing.
func (m *Manager) choice(c Chat) *Choice {
	if c.Set == nil || m.MaySet == nil {
		return nil
	}
	x, ok := mayHave(m.MaySet(c, []claudemodels.Model{c.Set.Model}), c.Set.Model)
	if !ok {
		return nil
	}
	set := *c.Set
	if !slices.Contains(x.Efforts, set.Effort) {
		set.Effort = ""
	}
	return &set
}

// chosen is a chat's profile with the model that its next turn runs with, and the choice that made it so.
func (m *Manager) chosen(c Chat, p custom.Profile) (custom.Profile, *Choice) {
	set := m.choice(c)
	if set != nil {
		p.Model = set.Model.ID
	}
	return p, set
}

// agentsWith are the profile's agents that may run what was chosen.
func (m *Manager) agentsWith(p custom.Profile, set *Choice, ranked bool) []string {
	all := m.agents(p, ranked)
	if set == nil || m.Allows == nil {
		return all
	}
	return slices.DeleteFunc(slices.Clone(all), func(a string) bool { return !m.Allows(a, set.Model.ID) })
}

// noAgent says why a chat has no agent at all.
func noAgent(set *Choice) string {
	if set != nil {
		return fmt.Sprintf("no agent of its profile may run %s: choose another model", set.Model.Label)
	}
	return "no agent of the fleet fits its profile"
}

func mayHave(may *fleetapi.ChatMay, model claudemodels.Model) (fleetapi.ChatMayModel, bool) {
	if may != nil {
		for _, x := range may.Models {
			if model.Is(x.ID) {
				return x, true
			}
		}
	}
	return fleetapi.ChatMayModel{}, false
}

// Settings is what a chat's next turn runs with, as far as it is known; May is the caller's to add.
func (m *Manager) Settings(chat string) (now fleetapi.ChatSettings, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[chat]
	if c == nil {
		return now, false
	}
	model, effort := m.runsWith(*c)
	if model.ID != "" {
		now.Model = &fleetapi.ChatModel{ID: model.ID, Label: model.Label}
	}
	now.Effort = effort
	return now, true
}

// runsWith is the model and the effort of a chat's next turn; a model without an ID is not known. m.mu is held.
func (m *Manager) runsWith(c Chat) (claudemodels.Model, string) {
	p, set := m.chosen(c, m.Config().Profiles[c.Profile])
	if set != nil {
		return set.Model, set.Effort
	}
	all := m.known(c)
	if p.Model == "" {
		d, _ := claudemodels.Default(all)
		return d, ""
	}
	if x, ok := claudemodels.Find(all, p.Model); ok {
		return x, ""
	}
	return claudemodels.Model{ID: p.Model, Label: p.Model}, ""
}

// Switch gives a chat another model or effort, from its next turn on. may is
// what the caller may switch it to. A model alone keeps the effort if it has it.
func (m *Manager) Switch(id string, in fleetapi.ChatSet, may *fleetapi.ChatMay) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.chats[id]
	switch {
	case c == nil || !c.Ended.IsZero():
		return ErrEnded
	case in.Model == "" && in.Effort == "":
		return ErrSwitch{errors.New("name a model, an effort or both")}
	case may == nil || len(may.Models) == 0:
		return ErrSwitch{errors.New("which models there are is not known now: try again in a moment")}
	}
	was, effort := m.runsWith(*c)
	model := was
	if in.Model != "" {
		var ok bool
		if model, ok = claudemodels.Find(claudemodels.Named(m.known(*c)), in.Model); !ok {
			return ErrSwitch{fmt.Errorf("there is no model %q here: choose %s", in.Model, labels(may))}
		}
	}
	x, ok := mayHave(may, model)
	if !ok {
		if in.Model == "" {
			return ErrSwitch{fmt.Errorf("the effort goes with a model: choose %s with it", labels(may))}
		}
		return ErrSwitch{fmt.Errorf("%s is not among the models for you: choose %s", model.Label, labels(may))}
	}
	switch {
	case in.Effort == "":
		if !slices.Contains(x.Efforts, effort) {
			effort = ""
		}
	case len(model.Efforts) == 0:
		return ErrSwitch{fmt.Errorf("%s has no efforts to choose from", model.Label)}
	case !slices.Contains(model.Efforts, in.Effort):
		return ErrSwitch{fmt.Errorf("%s does not know the effort %q: it has %s", model.Label, in.Effort, strings.Join(model.Efforts, ", "))}
	case !slices.Contains(x.Efforts, in.Effort):
		return ErrSwitch{fmt.Errorf("the effort %s of %s is not among those for you", in.Effort, model.Label)}
	default:
		effort = in.Effort
	}
	set := &Choice{Model: model, Effort: effort}
	p := m.Config().Profiles[c.Profile]
	p.Model = model.ID
	if len(m.agentsWith(p, set, false)) == 0 {
		return ErrNoAgentFor{errors.New(noAgent(set))}
	}
	y := *c
	y.Set = set
	if err := m.save(y); err != nil {
		return err
	}
	m.wake()
	return nil
}

func labels(may *fleetapi.ChatMay) string {
	var out []string
	for _, x := range may.Models {
		out = append(out, x.Label)
	}
	return strings.Join(out, ", ")
}

// modelsScript asks Claude Code as a user that nothing belongs to, without the agent's login.
const modelsScript = `set -eu; umask 077
claude="$1/bin/claude"; [ -x "$claude" ] || claude="$2"; shift 2
u=1000199999
w=$(mktemp -d /tmp/fleet-models.XXXXXXXX); trap 'rm -rf "$w"' EXIT
chown "$u:$u" "$w"; cd "$w"
timeout -k 1 25 setpriv --reuid "$u" --regid "$u" --clear-groups --no-new-privs --inh-caps=-all --bounding-set=-all \
  env -i PATH="$PATH" HOME="$w" LANG=C.UTF-8 DISABLE_AUTOUPDATER=1 CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1 "$claude" "$@" 2> /dev/null | head -c 4000000
`

func (h Container) Models(ctx context.Context) ([]claudemodels.Model, error) {
	b, err := h.sh(ctx, strings.NewReader(claudemodels.Ask), modelsScript, append([]string{cmp.Or(h.Claude, imageClaude)}, claudemodels.Args...)...)
	if err != nil {
		return nil, err
	}
	return claudemodels.Parse(strings.NewReader(string(b)))
}
