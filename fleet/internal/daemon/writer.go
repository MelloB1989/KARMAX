package daemon

import (
	"context"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// SetPeople gives the fleet customize.yaml's people:, asked per message.
func (f *Fleet) SetPeople(people func() map[string]who.Entry) { f.people = people }

// person is who a login is, without a role and a way in: it did not ask itself.
func (f *Fleet) person(login string) who.Person {
	var people map[string]who.Entry
	if f.people != nil {
		people = f.people()
	}
	if login != ledger.Operator {
		return who.Of(people, login, "", "", "")
	}
	if _, ok := people[who.Host]; !ok {
		return who.Person{Name: "the operator"}
	}
	return who.Of(people, who.Host, "", "", "")
}

// AtHost is whoever works at fleetd's own machine.
func (f *Fleet) AtHost() who.Person {
	var people map[string]who.Entry
	if f.people != nil {
		people = f.people()
	}
	return who.Of(people, who.Host, "", who.Admin, who.Terminal)
}

// Writer is the line of who writes, as the receiver is told: the person whose
// request ctx is, whatever name it gave, or the session it names, with whose
// it is where fleetd knows. fleetd's own words have none.
func (f *Fleet) Writer(ctx context.Context, from string, now time.Time) string {
	if from == fleetdAgent {
		return ""
	}
	by := who.From(ctx)
	owner, session, _ := strings.Cut(from, "/")
	if ledger.IsPerson(owner) {
		if by == nil { // a token's request, not the tailnet's
			p := f.person(owner)
			if p.Way = who.CLI; owner == ledger.Operator {
				p.Role = who.Admin
			}
			by = &p
		}
		if session == "" {
			return by.Line()
		}
		return who.SessionLine(session, by)
	}
	if _, agent := f.cfg.Worker(from); agent { // whose task it works on
		by = nil
		if t, err := f.db.Task(f.reportTask(from, now)); err == nil && t != nil && ledger.IsPerson(ledger.OwnerOf(t.Assigner)) {
			p := f.person(ledger.OwnerOf(t.Assigner))
			by = &p
		}
	}
	return who.SessionLine(from, by)
}

// Signed is what from wrote as a session is given it: the line of who writes,
// then the text, whose own lines cannot pass for one.
func (f *Fleet) Signed(ctx context.Context, from, text string, now time.Time) string {
	return lined(f.Writer(ctx, from, now), words(from, text))
}

// words is what from wrote, with its lines that could pass for fleetd's quoted; fleetd's own stay.
func words(from, text string) string {
	if from == fleetdAgent {
		return text
	}
	return who.Quote(text)
}

// lined is text after its writer's line.
func lined(line, text string) string {
	if line == "" {
		return text
	}
	return line + "\n" + text
}
