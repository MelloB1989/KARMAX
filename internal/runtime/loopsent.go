package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/withheld"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// What a run has put in front of other people.
//
// A run on a schedule has no message whose row could say that it acted, so one
// killed after its fifth message was started again from the first. Each send is
// written to the run's own row before it is made, and the outcome after it. A
// run that is cut off or fails with such a send is closed, and the operator is
// told once what went out and to whom.
//
// A send inside a step that finished does not close the run: the next attempt
// skips that step (loop_steps), so nothing is sent twice.

// sendState is how far one send got. Empty: begun, and nothing heard since.
type sendState string

const (
	sendWent   sendState = "sent"
	sendUnsure sendState = "unsure" // it failed, and the message may have gone
)

// runEntry is one send of a run, one call of the harness, or one question to
// the agent whose own sends are still to be looked up (withAsked).
type runEntry struct {
	Asked   string    `json:"asked,omitempty"` // the question's turn in the ledger of sends
	Open    bool      `json:"open,omitempty"`  // the agent may still be working on the question
	Harness bool      `json:"harness,omitempty"`
	Kind    string    `json:"kind,omitempty"` // "a message to", "a call to"
	To      []string  `json:"to,omitempty"`
	Text    string    `json:"text,omitempty"` // how it begins
	State   sendState `json:"state,omitempty"`
	Task    bool      `json:"task,omitempty"` // a task has taken a question's work over
	// Steps are the recipe steps that were open when it happened.
	Steps []string `json:"steps,omitempty"`
}

// runNotes is loop_runs.sent.
type runNotes struct {
	Execution string     `json:"execution,omitempty"`
	Entries   []runEntry `json:"entries"`
	Done      bool       `json:"done,omitempty"` // the run came to its end
}

// runSends notes one run's sends and harness calls. A nil one notes nothing: a
// kit outside a run.
type runSends struct {
	rt              *KarmaxRuntime
	loop, id, trial string // trial is the execution

	mu    sync.Mutex
	notes runNotes
	steps []string
}

func (rt *KarmaxRuntime) newRunSends(loop, runID, execution string) *runSends {
	return &runSends{rt: rt, loop: loop, id: runID, trial: execution, notes: runNotes{Execution: execution}}
}

// inStep names the step the run is in until the returned func is called.
func (s *runSends) inStep(name string) func() {
	if s == nil {
		return func() {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps = append(s.steps, name)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if i := slices.Index(s.steps, name); i >= 0 {
			s.steps = slices.Delete(s.steps, i, i+1)
		}
	}
}

// sending notes a send that is about to be made. The returned func takes what
// came of it, and is not called if the process dies first.
func (s *runSends) sending(kind string, to []string, text string) func(error) {
	return s.note(runEntry{Kind: kind, To: to, Text: beginning(withheld.Mask(text))}, comms.DidNotSend)
}

// calling notes a call of the harness, likewise.
func (s *runSends) calling() func(error) {
	return s.note(runEntry{Harness: true}, func(err error) bool {
		if err == nil {
			return false
		}
		_, never := s.rt.harnessWait(err)
		return never
	})
}

// asking puts a question to the agent under a turn of its own, so that the
// ledger of sends (comms.SendRecord) says what the agent sent for it. The
// returned func takes how it ended, and whether a task goes on with it.
func (s *runSends) asking(ctx context.Context) (context.Context, func(err error, goesOn bool)) {
	if s == nil {
		return ctx, func(error, bool) {}
	}
	turn := agent.WorkflowTurn + uuid.New().String()
	s.mu.Lock()
	defer s.mu.Unlock()
	at := len(s.notes.Entries)
	s.notes.Entries = append(s.notes.Entries, runEntry{Asked: turn, Open: true, Steps: slices.Clone(s.steps)})
	s.save()
	return comms.WithTurn(ctx, turn), func(err error, goesOn bool) {
		if err != nil && !goesOn {
			return // its session may still be at work: looked up when it matters
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		// Copied now, for the ledger forgets a send after a while.
		s.notes.Entries[at].Open = goesOn
		sent := s.rt.withAsked(s.notes.Entries[at : at+1])
		if goesOn {
			sent = append(sent, runEntry{Task: true, Steps: s.notes.Entries[at].Steps})
		}
		s.notes.Entries[at] = runEntry{}
		s.notes.Entries = append(s.notes.Entries, sent...)
		s.save()
	}
}

// withAsked puts what the agent sent for each question in the question's place.
func (rt *KarmaxRuntime) withAsked(entries []runEntry) []runEntry {
	var out []runEntry
	for _, e := range entries {
		if e.Asked == "" {
			out = append(out, e)
			continue
		}
		if rt.comms == nil {
			continue
		}
		for _, r := range rt.comms.SendsOfTurn(e.Asked) {
			one := runEntry{Kind: "a message to", To: []string{r.Target}, Text: beginning(withheld.Mask(r.Text)),
				Open: e.Open, Steps: e.Steps, State: sendUnsure}
			if strings.HasPrefix(r.Service, "voice:") {
				one.Kind = "a call to"
			}
			switch {
			case r.State == comms.SendSent:
				one.State = sendWent
			case r.State == comms.SendPending && !r.Wire:
				continue // it never reached the provider
			}
			out = append(out, one)
		}
	}
	return out
}

func (s *runSends) note(e runEntry, never func(error) bool) func(error) {
	if s == nil {
		return func(error) {}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Steps = slices.Clone(s.steps)
	at := len(s.notes.Entries)
	s.notes.Entries = append(s.notes.Entries, e)
	s.save()
	queueStep("marked")
	return func(err error) {
		queueStep("sent")
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case err == nil:
			s.notes.Entries[at].State = sendWent
		case never(err):
			// Emptied, not removed: the others keep their places.
			s.notes.Entries[at] = runEntry{}
		default:
			s.notes.Entries[at].State = sendUnsure
		}
		s.save()
		queueStep("noted")
	}
}

// save writes the notes. A send is made even if this fails: the run itself
// still knows of it, and only a crash as well would forget it.
func (s *runSends) save() {
	raw, err := json.Marshal(s.notes)
	if err == nil {
		err = s.rt.store.SetLoopRunSent(s.id, string(raw))
	}
	if err != nil {
		s.rt.log.Error("could not note what a loop run sends; a crash now would repeat it",
			zap.String("loop", s.loop), zap.Error(err))
	}
}

// finished notes that the run came to its end, so that a run whose end could
// not be recorded is not told as one that was cut off.
func (s *runSends) finished() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if slices.ContainsFunc(s.notes.Entries, runEntry.counts) {
		s.notes.Done = true
		s.save()
	}
}

func (s *runSends) entries() []runEntry {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rt.withAsked(s.notes.Entries)
}

// began reports whether an earlier attempt at this work had already begun the
// harness call the run is about to make: the one of the same step, or any
// outside a step when the run is in none.
func (s *runSends) began() bool {
	if s == nil || s.trial == "" {
		return false
	}
	s.mu.Lock()
	steps := slices.Clone(s.steps)
	s.mu.Unlock()
	for _, r := range s.rt.sentRuns(s.loop, s.trial) {
		// A run that waited for something ended where it meant to.
		if r.id == s.id || r.status == "waiting" {
			continue
		}
		for _, e := range r.notes.Entries {
			if e.Harness && slices.Equal(e.Steps, steps) {
				return true
			}
		}
	}
	return false
}

// begunBefore is put after the prompt of a harness call that an earlier attempt
// had already begun.
const begunBefore = "\n\n[An earlier attempt at this same task was begun and did not finish the run it was part of. " +
	"Some or all of it may already be done: files changed, commands run, messages sent. " +
	"Before you do anything, check what is already there, do only what is missing, and repeat nothing that reached a person. " +
	"What to answer, and in which form, stays as asked above.]"

type sentRun struct {
	id, status string
	notes      runNotes
}

// sentRuns are the runs of one execution that sent something or called the
// harness, oldest first.
func (rt *KarmaxRuntime) sentRuns(loop, execution string) []sentRun {
	rows, err := rt.store.LoopRunsThatSent(loop)
	if err != nil {
		rt.log.Warn("could not read what earlier attempts sent", zap.String("loop", loop), zap.Error(err))
		return nil
	}
	var out []sentRun
	for _, r := range rows {
		if n, ok := readNotes(r.Sent); ok && n.Execution == execution {
			out = append(out, sentRun{r.ID, r.Status, n})
		}
	}
	return out
}

func readNotes(raw string) (n runNotes, ok bool) {
	return n, raw != "" && json.Unmarshal([]byte(raw), &n) == nil
}

// counts reports whether e is a send, or work a task has taken over.
func (e runEntry) counts() bool { return e.Kind != "" || e.Asked != "" || e.Task }

// wouldRepeat reports whether running the work again would make one of these
// sends again, or ask again for what a task is doing: any that is not inside
// a step that finished. Steps side by side are all noted for a send made in
// one of them, so all of them must have finished.
func (rt *KarmaxRuntime) wouldRepeat(execution string, entries []runEntry) bool {
	return slices.ContainsFunc(entries, func(e runEntry) bool {
		if e.Kind == "" && !e.Task {
			return false
		}
		for _, step := range e.Steps {
			if _, done, err := rt.store.LoopStep(execution, step); err != nil || !done {
				return true
			}
		}
		return len(e.Steps) == 0
	})
}

// failedAgain is how long a loop that fails at every turn, each time after it
// sent something, is told of once.
const failedAgain = 4 * time.Hour

// phoneNumber is a telephone number as people or a chat address write it.
var phoneNumber = regexp.MustCompile(`\+?\d(?:[ ().-]{0,2}\d){6,}`)

// withoutNumbers leaves the last four digits of each telephone number, for a
// log that others read.
func withoutNumbers(s string) string {
	return phoneNumber.ReplaceAllStringFunc(s, func(n string) string {
		digits := strings.Map(func(r rune) rune {
			if r < '0' || r > '9' {
				return -1
			}
			return r
		}, n)
		return "…" + digits[len(digits)-4:]
	})
}

// closeSentRun tells the operator what a run sent before it was cut off or
// failed, and ends its work: nothing runs it again. Told once for a run, even
// if a stop comes between the telling and the record.
func (rt *KarmaxRuntime) closeSentRun(r store.LoopRun, n runNotes, how, status, msg string) {
	var all []runEntry
	if n.Execution != "" {
		for _, before := range rt.sentRuns(r.Loop, n.Execution) {
			if before.id != r.ID {
				all = append(all, rt.withAsked(before.notes.Entries)...)
			}
		}
	}
	all = append(all, n.Entries...)
	var to []string // all of them, where the notice names the first
	for _, e := range all {
		for _, one := range e.To {
			to = append(to, withoutNumbers(one))
		}
	}
	rt.log.Error("a loop run ended after it had sent something; NOT run again",
		zap.String("loop", r.Loop), zap.String("run", r.ID), zap.Strings("to", to), zap.String("error", withoutNumbers(msg)))
	title, body := fmt.Sprintf("Loop %q %s mid-way", r.Loop, how), rt.sentWords(all)+" Error: "+truncErr(msg, 220)
	told := false
	if how == "failed" {
		told, _ = rt.store.NotifiedRecently(rt.loopDefaultAgent, "abandoned", title, failedAgain)
	}
	if !told {
		rt.notifyOnce("loop-sent:"+r.ID, rt.loopDefaultAgent, "abandoned", title, body)
	}
	queueStep("told")
	if err := rt.store.FinishLoopRun(r.ID, r.Loop, status, msg, r.Attempt, nil); err != nil {
		rt.log.Warn("could not close a run that had sent something", zap.String("loop", r.Loop), zap.Error(err))
	}
	rt.finishExecution(r.Loop, n.Execution)
}

// closeFinishedRun closes a run that came to its end and whose end could not
// be recorded then.
func (rt *KarmaxRuntime) closeFinishedRun(r store.LoopRun, n runNotes) {
	rt.log.Warn("a loop run had finished, and its end could not be written down then; written now",
		zap.String("loop", r.Loop), zap.String("run", r.ID))
	if went, unsure := sureOrNot(n.Entries); len(went)+len(unsure) > 0 {
		names := sentNames
		body := "Everything had gone out; only the end could not be written down. Nothing is left to do, and it is not run again."
		if len(unsure) > 0 {
			body = "It came to its end; only that could not be written down. It is not run again."
		}
		if len(went) > 0 {
			body += " Sent: " + rt.sentGroups(went, &names) + "."
		}
		if len(unsure) > 0 {
			body += " Not certain, so check whether it arrived: " + rt.sentGroups(unsure, &names) + "."
		}
		rt.notifyOnce("loop-sent:"+r.ID, rt.loopDefaultAgent, "abandoned", fmt.Sprintf("Loop %q had finished", r.Loop), body)
	}
	if err := rt.store.FinishLoopRun(r.ID, r.Loop, "ok", "", r.Attempt, nil); err != nil {
		rt.log.Warn("could not record loop success", zap.String("loop", r.Loop), zap.Error(err))
	}
	rt.finishExecution(r.Loop, n.Execution)
}

// Limits of what one notice names, so that it stays readable on a phone.
const (
	sentNames  = 40
	sentGroups = 12
)

// sentWords says what went out and to whom, so that a person can do the rest.
func (rt *KarmaxRuntime) sentWords(entries []runEntry) string {
	const task = "A task has taken over what the agent was asked here and goes on with it"
	went, unsure := sureOrNot(entries)
	taken := slices.ContainsFunc(entries, func(e runEntry) bool { return e.Task })
	if len(went)+len(unsure) == 0 && taken {
		return task + ": look there first. Nothing had gone out before this run stopped. It is not run again from the start, " +
			"because that would ask for the same work twice. If it has a schedule, its next turn comes as usual."
	}
	names := sentNames
	var b strings.Builder
	fmt.Fprintf(&b, "%d had gone out before it stopped", reached(went))
	if len(went) > 0 {
		b.WriteString(": " + rt.sentGroups(went, &names))
	}
	b.WriteString(".")
	if len(unsure) > 0 {
		fmt.Fprintf(&b, " Not certain, so check whether it arrived: %s.", rt.sentGroups(unsure, &names))
	}
	b.WriteString(" It is not run again from the start, because that would repeat these. " +
		"What is left is yours to finish. If it has a schedule, its next turn comes as usual.")
	if taken {
		b.WriteString(" " + task + ": look there first.")
	} else if slices.ContainsFunc(entries, func(e runEntry) bool { return e.Open }) {
		b.WriteString(" The agent sent some of these for a request that it may still go on with as a task: look there first.")
	}
	return b.String()
}

// sureOrNot parts the sends that went from those nobody can be sure of.
func sureOrNot(entries []runEntry) (went, unsure []runEntry) {
	for _, e := range entries {
		switch {
		case e.Kind == "":
		case e.State == sendWent:
			went = append(went, e)
		default:
			unsure = append(unsure, e)
		}
	}
	return went, unsure
}

// reached counts the people or places sends went to.
func reached(entries []runEntry) (n int) {
	for _, e := range entries {
		n += max(len(e.To), 1)
	}
	return n
}

// sentGroups puts the same words to several people in one phrase. names is how
// many may still be named.
func (rt *KarmaxRuntime) sentGroups(entries []runEntry, names *int) string {
	type group struct {
		kind, text string
		to         []string
	}
	var groups []*group
	for _, e := range entries {
		i := slices.IndexFunc(groups, func(g *group) bool { return g.kind == e.Kind && g.text == e.Text })
		if i < 0 {
			i, groups = len(groups), append(groups, &group{kind: e.Kind, text: e.Text})
		}
		groups[i].to = append(groups[i].to, e.To...)
	}
	var said []string
	for i, g := range groups {
		if i == sentGroups {
			said = append(said, fmt.Sprintf("and %d more", len(groups)-i))
			break
		}
		show := min(len(g.to), max(*names, 0))
		*names -= show
		var to []string
		for _, t := range g.to[:show] {
			to = append(to, rt.personWords(t))
		}
		if rest := len(g.to) - show; rest > 0 {
			to = append(to, fmt.Sprintf("%d more", rest))
		}
		phrase := strings.TrimSpace(g.kind + " " + strings.Join(to, ", "))
		if g.text != "" {
			phrase += fmt.Sprintf(" (“%s”)", g.text)
		}
		said = append(said, phrase)
	}
	return strings.Join(said, "; ")
}

// personWords is a target with the name KARMAX has for it.
func (rt *KarmaxRuntime) personWords(target string) string {
	if c, err := rt.store.GetChatSummary(target); err == nil && c != nil && c.ChatName != "" {
		return c.ChatName + " (" + target + ")"
	}
	number, _, _ := strings.Cut(target, "@")
	if name := rt.store.LookupContactName(strings.TrimPrefix(number, "+")); name != "" {
		return name + " (" + number + ")"
	}
	return target
}

// beginning is the first words of a text, enough to know it by.
func beginning(text string) string {
	r := []rune(strings.Join(strings.Fields(text), " "))
	if len(r) > 80 {
		return string(r[:80]) + "…"
	}
	return string(r)
}

// toolSend describes the send a tool of outboundTools is about to make.
func toolSend(name string, input map[string]any) (kind string, to []string, text string) {
	name = tools.CanonicalName(name)
	switch {
	case strings.Contains(name, "call"):
		kind = "a call to"
	case strings.HasSuffix(name, "_post"):
		kind = "a public post by " + name
	case strings.HasPrefix(name, "gcal_"):
		kind = "a calendar change by " + name
	case strings.HasPrefix(name, "gmail_"):
		kind = "an email to"
	default:
		kind = "a message to"
	}
	add := func(v any) {
		switch v := v.(type) {
		case string:
			if v = strings.TrimSpace(v); v != "" {
				to = append(to, v)
			}
		case []string:
			to = append(to, v...)
		case []any:
			for _, one := range v {
				if s, ok := one.(string); ok && strings.TrimSpace(s) != "" {
					to = append(to, strings.TrimSpace(s))
				}
			}
		}
	}
	for _, key := range []string{"to", "target", "chat", "chat_id", "jid", "recipient", "phone", "space", "attendees", "cc", "bcc"} {
		add(input[key])
	}
	if text = sendText(input); text == "" {
		text, _ = input["title"].(string)
	}
	// One call to many people, each perhaps with words of their own.
	if items, ok := input["items"].([]any); ok {
		for _, item := range items {
			if m, ok := item.(map[string]any); ok {
				add(m["to"])
				if text == "" {
					text = sendText(m)
				}
			}
		}
	}
	if len(to) == 0 {
		for _, key := range []string{"channel_id", "primary_channel_id", "message_id", "thread_id", "event_id"} {
			if add(input[key]); len(to) > 0 {
				break
			}
		}
	}
	return kind, to, text
}
