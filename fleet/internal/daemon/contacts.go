package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

const (
	ownerRole    = "owner"
	mostContacts = 50
	maxLeadBrief = 32 << 10
)

var roleOK = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)

// contacts checks what a project's contacts are to be.
func (f *Fleet) contacts(in []fleetapi.Contact) ([]ledger.Contact, error) {
	if len(in) > mostContacts {
		return nil, fmt.Errorf("%w: %d contacts: at most %d", ErrBadInput, len(in), mostContacts)
	}
	out := make([]ledger.Contact, 0, len(in))
	seen := map[string]bool{}
	for i, x := range in {
		c := ledger.Contact(x)
		c.Role, c.Name = strings.ToLower(strings.TrimSpace(c.Role)), strings.TrimSpace(c.Name)
		c.Login, c.Email, c.GitHub = strings.ToLower(strings.TrimSpace(c.Login)), strings.ToLower(strings.TrimSpace(c.Email)), strings.TrimSpace(c.GitHub)
		if !roleOK.MatchString(c.Role) {
			return nil, fmt.Errorf("%w: contact %d: role %q: want a word like owner or uat_backup", ErrBadInput, i+1, x.Role)
		}
		if c.ID() == "" {
			return nil, fmt.Errorf("%w: contact %d (%s): a login or an email is needed, to reach them", ErrBadInput, i+1, c.Role)
		}
		if a, err := mail.ParseAddress(c.Email); c.Email != "" && (err != nil || a.Address != c.Email) {
			return nil, fmt.Errorf("%w: contact %d (%s): email %q is none", ErrBadInput, i+1, c.Role, x.Email)
		}
		for _, s := range append([]string{c.Name, c.Login, c.GitHub}, c.AskAbout...) {
			if s != "" && !who.OneLine(s) || len(s) > 200 {
				return nil, fmt.Errorf("%w: contact %d (%s): %q: want one short line", ErrBadInput, i+1, c.Role, s)
			}
		}
		if key := c.Role + "\n" + c.ID(); seen[key] {
			return nil, fmt.Errorf("%w: contact %d: %s is %s twice", ErrBadInput, i+1, c.ID(), c.Role)
		} else {
			seen[key] = true
		}
		out = append(out, c)
	}
	if f.cfg.Projects.RequireContacts && !slices.ContainsFunc(out, func(c ledger.Contact) bool { return c.Role == ownerRole }) {
		return nil, fmt.Errorf("%w: a project needs an owner among its contacts (projects.require_contacts): {\"role\":\"owner\",\"login\":...}", ErrBadInput)
	}
	return out, nil
}

// SetContacts replaces a project's contacts.
func (f *Fleet) SetContacts(id string, in []fleetapi.Contact, now time.Time) ([]fleetapi.Contact, error) {
	l, err := f.contacts(in)
	if err != nil {
		return nil, err
	}
	if err := f.db.SetContacts(id, l, now); err != nil {
		return nil, notFoundProject(err)
	}
	f.event("", "fleet.project_contacts", "", map[string]any{"project": id, "contacts": len(l)})
	return shownContacts(l), nil
}

// tellContacts tells a running lead once that its project's contacts are others, when it is idle.
func (f *Fleet) tellContacts(ctx context.Context, p ledger.Project) {
	people, err := f.db.ProjectPeople(p.ID)
	if err != nil || people.New == 0 || f.leadState(ctx, p.Lead) != "idle" {
		return
	}
	if err := f.briefLead(ctx, p); err != nil { // a brief that was still to come has them
		return
	}
	if people, err = f.db.ProjectPeople(p.ID); err != nil || people.New == 0 {
		return
	}
	names := make([]string, len(people.Contacts))
	for i, c := range people.Contacts {
		names[i] = c.Role + " " + firstNonEmpty(c.Name, c.ID())
	}
	text := fmt.Sprintf("The people of project %s whom you may ask are others now: %s. See: fleetctl project show %s", p.ID, clip(firstNonEmpty(strings.Join(names, ", "), "nobody"), 500), p.ID)
	if err := f.tellLeadDesk(ctx, f.leadDesk(), p.Lead, text); err != nil && !lost(err) {
		f.Log("contacts of %s: its lead was not told: %v", p.ID, err)
		return
	}
	if err := f.db.ContactsHeard(p.ID, people); err != nil {
		f.Log("contacts of %s: %v", p.ID, err)
	}
}

func shownContacts(l []ledger.Contact) []fleetapi.Contact {
	out := make([]fleetapi.Contact, len(l))
	for i, c := range l {
		out[i] = fleetapi.Contact(c)
	}
	return out
}

// contactLines tell a lead whom it may ask.
func contactLines(l []ledger.Contact) string {
	if len(l) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nThe people of this project. Ask them with: fleetctl request <role> --kind question|approval|uat|review|blocked|update \"<text>\". Their answer comes to you as a message.")
	for _, c := range l {
		b.WriteString("\n- " + c.Role + ": " + firstNonEmpty(c.Name, c.ID()))
		if c.GitHub != "" {
			b.WriteString(" (GitHub " + c.GitHub + ")")
		}
		if len(c.AskAbout) > 0 {
			b.WriteString(", about " + strings.Join(c.AskAbout, ", "))
		}
	}
	return b.String()
}

// TellAsker brings whoever asked people something how it ended: a project's lead, or another session, agent or person
// by name. An error means that they do not have it. With last, the operator is told of a lead's instead.
func (f *Fleet) TellAsker(ctx context.Context, asker, project, text string, last bool, now time.Time) error {
	p, err := f.db.Project(project)
	if project == "" || errors.Is(err, ledger.ErrNoProject) || err == nil && asker != leadOf(*p) {
		if asker == ledger.Operator || !f.CanAnswer(asker) { // it is in the list of requests
			return nil
		}
		var held *Held
		if err := f.send(ctx, fleetdAgent, asker, text, noTask, now); err != nil && !errors.As(err, &held) && !last {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if p.State == ledger.ProjectClosed {
		return nil
	}
	d := f.leadDesk()
	if last || d == nil || p.Lead == "" {
		f.tellLead(ctx, *p, text, now)
		return nil
	}
	return f.leadGets(ctx, d, *p, text)
}

// leadGets gives a project's lead session a message; an error means that it does not have it.
func (f *Fleet) leadGets(ctx context.Context, d LeadDesk, p ledger.Project, text string) error {
	if err := f.leadIsOurs(ctx, p); err != nil {
		return err
	}
	if err := f.briefLead(ctx, p); err != nil { // the brief comes first
		return err
	}
	if err := f.tellLeadDesk(ctx, d, p.Lead, text); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && !errors.Is(err, agent.ErrUnsent) && !lost(err) {
			return fmt.Errorf("%w: %w", errMayHave, err) // leadwake.go
		}
		return err
	}
	f.event(p.Lead, "fleet.lead_told", "", map[string]string{"project": p.ID, "text": clip(text, 200)})
	return nil
}
