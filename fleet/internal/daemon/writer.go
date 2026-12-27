package daemon

import (
	"context"
	"crypto/rand"
	"fmt"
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

// Writer is the line of who writes, as the receiver is told: who asked, by
// the device or the key they asked with, whatever name the request gives. A
// session is as it names itself, with whose it is where fleetd knows; an
// agent's name is its own key's alone. fleetd's own words have none.
func (f *Fleet) Writer(ctx context.Context, from string, now time.Time) string {
	if from == fleetdAgent {
		return ""
	}
	asker := who.AskerOf(ctx)
	owner, session, _ := strings.Cut(from, "/")
	_, agent := f.cfg.Worker(from)
	if agent && (asker == nil || asker.Agent == from) {
		return f.agentLine(from, now)
	}
	if !agent && !ledger.IsPerson(owner) { // a session of somebody's
		return who.SessionLine(from, who.From(ctx))
	}
	var by who.Person
	switch {
	case asker == nil:
		by = f.person(owner)
		if by.Way = who.CLI; owner == ledger.Operator {
			by.Role = who.Admin
		}
	case asker.Person != nil:
		by = *asker.Person
	case asker.Agent != "":
		return f.agentLine(asker.Agent, now)
	case asker.Full:
		by = f.person(ledger.Operator)
		by.Role, by.Way = who.Admin, who.CLI
	default:
		return who.SessionLine("of an agent that did not prove which", nil)
	}
	if session == "" || agent {
		return by.Line()
	}
	return who.SessionLine(session, &by)
}

// agentLine is an agent's line, for the person whose task it works on.
func (f *Fleet) agentLine(name string, now time.Time) string {
	if t, err := f.db.Task(f.reportTask(name, now)); err == nil && t != nil && ledger.IsPerson(ledger.OwnerOf(t.Assigner)) {
		p := f.person(ledger.OwnerOf(t.Assigner))
		return who.SessionLine(name, &p)
	}
	return who.SessionLine(name, nil)
}

// Signed is what from wrote as a session is given it: the line of who writes,
// then the text, whose own lines cannot pass for one.
func (f *Fleet) Signed(ctx context.Context, from, text string, now time.Time) string {
	return lined(f.Writer(ctx, from, now), string(f.seal(text)))
}

// lined is text after its writer's line.
func lined(line, text string) string {
	if line == "" {
		return text
	}
	return line + "\n" + text
}

// sealed is a message as a session may be given it. seal alone makes one:
// nothing else goes to a session (hand, tellLeadDesk), so a new way in cannot
// forget to quote.
type sealed string

// ownOpen and ownShut are around fleetd's own words in a message on its way to seal: no text can know them.
var ownOpen, ownShut = "\x01" + rand.Text(), "\x02" + rand.Text()

// own marks words of fleetd's own in a message, which seal leaves as they
// are. All else is quoted where it could pass for a line of fleetd's, so
// forgetting own costs a "> " and nothing more. They are one line, with the
// line ends before and after it: names, ids and notes in them bring none of
// their own. Words that read as a sender's line are not marked: seal quotes them.
func own(words string) string {
	line := strings.Trim(words, "\n")
	if line == "" {
		return words
	}
	before, after, _ := strings.Cut(words, line)
	line = who.Flat(line)
	if who.Passes(strings.TrimPrefix(line, syncNotePrefix)) {
		return before + line + after
	}
	return before + ownOpen + line + ownShut + after
}

// seal is a message without secrets, all but fleetd's own words in it quoted.
func (f *Fleet) seal(text string) sealed {
	var b strings.Builder
	for text = f.redactSecrets(text); text != ""; {
		theirs, rest, _ := strings.Cut(text, ownOpen)
		b.WriteString(who.Quote(theirs))
		ours, after, _ := strings.Cut(rest, ownShut)
		b.WriteString(ours)
		text = after
	}
	return sealed(b.String())
}

// hand gives a session a message: every one goes through here, but a lead's of its desk.
func hand(ctx context.Context, b Box, to, from, line string, text sealed) error {
	return b.Relay(ctx, to, from, lined(line, string(text)))
}

// tellLeadDesk is fleetd's word to a lead's desk session.
func (f *Fleet) tellLeadDesk(ctx context.Context, d LeadDesk, lead, text string) error {
	return d.Tell(ctx, lead, fleetdAgent, string(f.seal(text)))
}

// asks is an error when a request's sender is a name no request has.
func asks(from string) error {
	if from == fleetdAgent || !who.OneLine(from) {
		return fmt.Errorf("%w: nobody writes as %q", ErrBadInput, from)
	}
	return nil
}
