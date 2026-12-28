package daemon

import (
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A lead has one name everywhere, on the ledger, for its token, for its inbox and in tmux: its desk session's
// (leadOf). That is lead-<project>, except for a lead started by a fleetd that cut names to 40 letters, or whose
// project's id has letters no session name has. What still says another name of it means the same lead (leadCalled).

// oldLeadName is the session name a fleetd before MaxSessionName gave a project's lead.
func oldLeadName(project string) string {
	n := strings.ReplaceAll(leadName(project), ".", "_")
	for strings.Contains(n, "--") {
		n = strings.ReplaceAll(n, "--", "-")
	}
	n = strings.Trim(n, "-_")
	if len(n) > 40 {
		n = strings.Trim(n[:40], "-_")
	}
	return n
}

// leadCalled is the project of all whose lead goes by a name, nil for none. The session's own name counts before
// lead-<project>, and that before an old one, which two projects may share: then it is neither's.
func leadCalled(all []ledger.Project, name string) *ledger.Project {
	var closed, old *ledger.Project
	shared := false
	for i := range all {
		switch p := &all[i]; {
		case p.Lead == name && p.State != ledger.ProjectClosed:
			return p
		case p.Lead == name && closed == nil:
			closed = p
		}
	}
	for i := range all {
		switch p := &all[i]; {
		case leadName(p.ID) == name && (closed == nil || closed.ID == p.ID || p.State != ledger.ProjectClosed):
			return p
		case oldLeadName(p.ID) == name:
			shared, old = old != nil, p
		}
	}
	if closed != nil {
		return closed
	}
	if shared {
		return nil
	}
	return old
}

// LeadName is the name a project's lead goes by.
func (f *Fleet) LeadName(project string) string {
	if p, err := f.db.Project(project); err == nil {
		return leadOf(*p)
	}
	return leadName(project)
}

// addressee is who a name means: a lead's one name for any it went by, any other name as it is.
func (f *Fleet) addressee(name string) string {
	if !strings.HasPrefix(name, fleetapi.LeadPrefix) {
		return name
	}
	all, err := f.db.Projects(true)
	if err != nil {
		return name
	}
	if p := leadCalled(all, name); p != nil {
		return leadOf(*p)
	}
	return name
}

// oneLeadName files what the ledger has under a lead's other names under the one it goes by. was is one it had.
func (f *Fleet) oneLeadName(p ledger.Project, was string) error {
	all, err := f.db.Projects(true)
	if err != nil {
		return err
	}
	for _, n := range []string{was, leadName(p.ID), oldLeadName(p.ID)} {
		if n == "" || n == leadOf(p) {
			continue
		}
		if q := leadCalled(all, n); q != nil && q.ID != p.ID || q == nil && n != was {
			continue // another lead's, or nobody can say whose
		}
		if err := f.db.RenameSession(n, leadOf(p)); err != nil {
			return err
		}
	}
	return nil
}

// oneLeadNames is oneLeadName of every open project, as fleetd starts.
func (f *Fleet) oneLeadNames() error {
	all, err := f.db.Projects(false)
	if err != nil {
		return err
	}
	for _, p := range all {
		if err := f.oneLeadName(p, ""); err != nil {
			return err
		}
	}
	return nil
}
