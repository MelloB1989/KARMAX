// Package releases is an example of an extension: it serves a list of
// releases that stands in customize.yaml, and shows it in fleetctl.
package releases

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// Config is the extensions: releases: part of customize.yaml.
type Config struct {
	Names []string `yaml:"names"`
}

// Board is the answer of GET /v1/x/releases/board.
type Board struct {
	For   string   `json:"for"`
	Names []string `json:"names"`
}

func init() {
	ext.Register(ext.Extension{
		Name: "releases", About: "what is shipped", Screen: "Releases",
		APIs:   []ext.API{{Name: "releases.view", About: "see the releases", Routes: []string{"GET board"}}},
		Config: func() any { return new(Config) },
		Start:  start,
	})
	screen.Register(screen.Spec{Name: "Releases", Extension: "releases", New: func() screen.Screen { return &tab{} }})
}

func start(_ context.Context, h ext.Host) (map[string]http.Handler, error) {
	var c Config
	if err := h.Config(&c); err != nil {
		return nil, err
	}
	return map[string]http.Handler{"GET board": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Board{For: h.Who(r).Login, Names: c.Names})
	})}, nil
}

// tab is the screen.
type tab struct {
	board Board
	err   error
}

func (t *tab) Title() string               { return "Releases" }
func (t *tab) Help() []key.Binding         { return nil }
func (t *tab) Capturing() bool             { return false }
func (t *tab) Start(c *screen.Ctx) tea.Cmd { return c.Get("board", "board") }
func (t *tab) View(*screen.Ctx, int, int) string {
	if t.err != nil {
		return t.err.Error()
	}
	return strings.Join(t.board.Names, "\n")
}

func (t *tab) Update(msg tea.Msg, _ *screen.Ctx) tea.Cmd {
	if r, ok := msg.(screen.ReplyMsg); ok {
		if t.err = r.Err; r.Err == nil {
			t.err = json.Unmarshal(r.Body, &t.board)
		}
	}
	return nil
}
