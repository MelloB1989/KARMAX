package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// LeadDesk is the desk on fleetd's machine, where each project's lead runs; *desk.Manager is the real one.
type LeadDesk interface {
	Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error)
	List(ctx context.Context, lines int) (fleetapi.DeskList, error)
	Tell(ctx context.Context, name, from, text string) error
}

// SetLeadDesk gives fleetd the desk its project leads run on.
func (f *Fleet) SetLeadDesk(d LeadDesk) {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	f.proj.desk = d
}

func (f *Fleet) leadDesk() LeadDesk {
	f.proj.mu.Lock()
	defer f.proj.mu.Unlock()
	return f.proj.desk
}

// leadName is the desk session a project's lead runs in.
func leadName(project string) string { return "lead-" + project }

// startLead starts a project's lead as a desk session in its repo and returns the session's name.
func (f *Fleet) startLead(ctx context.Context, p ledger.Project) (string, error) {
	d := f.leadDesk()
	if d == nil {
		return "", errors.New("this fleetd has no desk to run the lead on (desk: is off)")
	}
	cmd := "claude"
	if m := f.cfg.Projects.LeadModel; m != "" {
		cmd += " --model " + m
	}
	s, err := d.Create(ctx, fleetapi.DeskCreate{Name: leadName(p.ID), Dir: filepath.Join(f.cfg.Code, p.Repo), Command: cmd,
		Label: "lead " + p.ID})
	if err != nil {
		return "", fmt.Errorf("starting the lead: %w", err)
	}
	return s.Name, nil
}

// leadState is the lead's desk session's status: busy, idle, stopped, or gone.
func (f *Fleet) leadState(ctx context.Context, lead string) string {
	d := f.leadDesk()
	if d == nil || lead == "" {
		return ""
	}
	l, err := d.List(ctx, 0)
	if err != nil {
		return ""
	}
	for _, s := range l.Sessions {
		if s.Name != lead {
			continue
		}
		switch {
		case !s.Running:
			return "stopped"
		case s.Busy:
			return "busy"
		}
		return "idle"
	}
	return "gone"
}

// tellLead tells a project's lead something; with no lead to reach, the operator is told.
func (f *Fleet) tellLead(ctx context.Context, p ledger.Project, text string, now time.Time) {
	if d := f.leadDesk(); d != nil && p.Lead != "" {
		err := d.Tell(ctx, p.Lead, "fleetd", text)
		if err == nil {
			f.event(p.Lead, "fleet.lead_told", "", map[string]string{"project": p.ID, "text": clip(text, 200)})
			return
		}
		f.Log("tell lead %s: %v", p.Lead, err)
	}
	if f.notify != nil && f.firstAlert("project "+p.ID+": "+text, now) {
		if err := f.notify.Notify(ctx, "project "+p.ID+": "+text); err != nil {
			f.Log("notify: %v", err)
		}
	}
}
