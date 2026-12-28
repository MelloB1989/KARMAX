package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Switching a session's model and effort: what an entry's models: and efforts:
// let its people do, for a session of the desk (desk.send) and a chat with an agent.

// chatSwitcher is a desk that switches a session.
type chatSwitcher interface {
	chatSetter
	// Models are the installed Claude Code's, nil while they are not known; it never waits.
	Models() []claudemodels.Model
	Switch(ctx context.Context, name string, want fleetapi.ChatSet, may func() error) error
}

// mayOf is what rules let their holder switch to, of the models Claude Code
// has: nil when none of them names a model. A model goes by its short or full
// name, and an effort is one its entry names and the model has.
func mayOf(rules []allow.Rule, known []claudemodels.Model) *fleetapi.ChatMay {
	var out fleetapi.ChatMay
	for _, k := range claudemodels.Named(known) {
		given := false
		var efforts []string
		for _, r := range rules {
			if r.Models == nil || !allow.Has(r.Models, k.ID) && !allow.Has(r.Models, k.Resolved) {
				continue
			}
			given = true
			for _, e := range k.Efforts {
				if r.Efforts != nil && allow.Has(r.Efforts, e) && !slices.Contains(efforts, e) {
					efforts = append(efforts, e)
				}
			}
		}
		if given {
			slices.SortFunc(efforts, func(a, b string) int {
				return slices.Index(claudemodels.Efforts, a) - slices.Index(claudemodels.Efforts, b)
			})
			out.Models = append(out.Models, fleetapi.ChatMayModel{ChatModel: fleetapi.ChatModel{ID: k.ID, Label: k.Label}, Efforts: efforts})
		}
	}
	if len(out.Models) == 0 {
		return nil
	}
	return &out
}

// checkSet says why a switch from now to in is not one that may allows, and
// is in with the model by its short name.
func checkSet(may *fleetapi.ChatMay, now fleetapi.ChatSettings, in fleetapi.ChatSet) (fleetapi.ChatSet, error) {
	in.Model, in.Effort = strings.TrimSpace(in.Model), strings.TrimSpace(in.Effort)
	if in.Model == "" && in.Effort == "" {
		return in, badRequest{errors.New("give a model, an effort or both")}
	}
	if may == nil {
		return in, forbidden{errors.New("you may not switch this session's model or effort")}
	}
	id := in.Model
	if id == "" {
		if now.Model == nil {
			return in, conflict{errors.New("it is not known yet which model this session runs with: name the model too")}
		}
		id = now.Model.ID
	}
	i := slices.IndexFunc(may.Models, func(m fleetapi.ChatMayModel) bool { return strings.EqualFold(m.ID, id) })
	if i < 0 {
		return in, forbidden{fmt.Errorf("model %q is not one you may switch to", id)}
	}
	if in.Model != "" {
		in.Model = may.Models[i].ID
	}
	if in.Effort != "" && !slices.Contains(may.Models[i].Efforts, in.Effort) {
		return in, forbidden{fmt.Errorf("effort %q is not one you may set for %s", in.Effort, may.Models[i].Label)}
	}
	return in, nil
}

// switches are the entries by which the caller may switch s.
func (c chatRights) switches(s fleetapi.DeskSession) (rules []allow.Rule) {
	if c.admin {
		return []allow.Rule{{API: allow.DeskSend, Models: []string{"*"}, Efforts: []string{"*"}}}
	}
	for _, g := range c.groups {
		for _, r := range g.Allow {
			if r.API == allow.DeskSend && r.Models != nil && r.Names(s.Name, ledProject(s)) {
				rules = append(rules, r)
			}
		}
	}
	return rules
}

// maySet is what c may switch a session of the desk to, nil for nothing, and
// while Claude Code's models are not known. It never waits.
func (c chatRights) maySet(d ChatDesk, s fleetapi.DeskSession) *fleetapi.ChatMay {
	w, ok := deskAs[chatSwitcher](d)
	if !ok || !s.Running {
		return nil
	}
	rules := c.switches(s)
	if len(rules) == 0 {
		return nil
	}
	return mayOf(rules, w.Models())
}

// chatSettingsRoute switches a session's model and effort. A chat with an
// agent never comes here: agentChats.serve takes it.
func chatSettingsRoute(handle func(string, func(http.ResponseWriter, *http.Request, chatRights) (any, error)), d ChatDesk, writes *held, switched func(claude string)) {
	handle("POST "+fleetapi.PathChat+"/{id}"+fleetapi.PathChatSettings, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		if _, err := chatFind(r, d, c, custom.ChatSend); err != nil { // before anything is read
			return nil, err
		}
		leave, err := writes.enter(c.login, "writes")
		if err != nil {
			return nil, err
		}
		defer leave()
		var in fleetapi.ChatSet
		if err := chatBody(w, r, &in); err != nil {
			return nil, err
		}
		if c, err = chatNow(r); err != nil {
			return nil, err
		}
		s, err := chatFind(r, d, c, custom.ChatSend)
		if err != nil {
			return nil, err
		}
		sw, ok := deskAs[chatSwitcher](d)
		if !ok {
			return nil, conflict{errors.New("this desk switches no models")}
		}
		if len(c.switches(s)) > 0 && len(sw.Models()) == 0 {
			return nil, conflict{errors.New("Claude Code has not said yet which models it has: try again in a moment")}
		}
		now, err := sw.Settings(r.Context(), s.User, s.Claude)
		if err != nil {
			return nil, err
		}
		may := c.maySet(d, s)
		if in, err = checkSet(may, now, in); err != nil {
			return nil, err
		}
		still := func() error {
			c, err := chatNow(r)
			if err != nil {
				return err
			}
			if err := c.may(custom.ChatSend, s); err != nil {
				return err
			}
			_, err = checkSet(c.maySet(d, s), now, in)
			return err
		}
		if err := sw.Switch(r.Context(), s.Name, in, still); err != nil {
			return nil, err
		}
		switched(s.Claude)
		chatLog("chat: %q switched session %s to model %q, effort %q", c.login, s.Name, in.Model, in.Effort)
		out, err := sw.Settings(r.Context(), s.User, s.Claude)
		out.May = may
		return out, err
	})
}
