// Package claudemodels reads which models a Claude Code has, with the names
// people read and the efforts each knows, from what it says of itself.
package claudemodels

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
)

// Efforts are the levels there are, the least first.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// Args, after claude itself, make it answer Ask on stdin. It calls no model.
var Args = []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
	"--tools", "", "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands"}

// Ask is what it is asked, one line.
const Ask = `{"type":"control_request","request_id":"models","request":{"subtype":"initialize"}}` + "\n"

// Model is one that Claude Code offers.
type Model struct {
	ID       string   `json:"value"`         // what --model takes
	Resolved string   `json:"resolvedModel"` // the model's full name
	Label    string   `json:"displayName"`
	Efforts  []string `json:"supportedEffortLevels"` // none for a model without
}

// Is says that a name is this model's, short or full.
func (m Model) Is(name string) bool {
	return name != "" && (strings.EqualFold(name, m.ID) || strings.EqualFold(name, m.Resolved))
}

// Find is the model by a name.
func Find(known []Model, name string) (Model, bool) {
	if i := slices.IndexFunc(known, func(m Model) bool { return m.Is(name) }); i >= 0 {
		return known[i], true
	}
	return Model{}, false
}

// defaultID is what Claude Code calls the model it takes when none is named.
const defaultID = "default"

// Default is the model of a session that names none, as the list has it under
// its own name; false when Claude Code does not say.
func Default(all []Model) (Model, bool) {
	d, ok := Find(all, defaultID)
	if !ok || d.Resolved == "" {
		return Model{}, false
	}
	return Find(Named(all), d.Resolved)
}

// Named are the models that can be asked for by name: all but the default,
// which is another one tomorrow.
func Named(all []Model) []Model {
	return slices.DeleteFunc(slices.Clone(all), func(m Model) bool { return m.ID == defaultID })
}

// Parse reads the answer to Ask out of what Claude Code prints, the default among them (Named, Default).
func Parse(r io.Reader) ([]Model, error) {
	s := bufio.NewScanner(r)
	s.Buffer(nil, 4<<20)
	for s.Scan() {
		var l struct {
			Type     string `json:"type"`
			Response struct {
				Error    string `json:"error"`
				Response struct {
					Models []Model `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal(s.Bytes(), &l) != nil || l.Type != "control_response" {
			continue
		}
		if l.Response.Error != "" {
			return nil, errors.New("claude does not say its models: " + l.Response.Error)
		}
		var out []Model
		for _, m := range l.Response.Response.Models {
			if m.ID == "" {
				continue
			}
			if m.Label == "" {
				m.Label = m.ID
			}
			m.Efforts = slices.DeleteFunc(m.Efforts, func(e string) bool { return !slices.Contains(Efforts, e) })
			out = append(out, m)
		}
		if len(out) == 0 {
			return nil, errors.New("claude says no models")
		}
		return out, nil
	}
	return nil, errors.Join(errors.New("claude does not say its models"), s.Err())
}
