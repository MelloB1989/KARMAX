package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/withheld"
)

// proposalDecideTool approves or rejects a pending approval on the operator's say-so.
// It is lent only to operator turns (see operatorTurnTools), never registered globally.
type proposalDecideTool struct {
	store  *store.Store
	decide func(p store.StoredProposal, decision, note, by string) error
	msg    operatorAnswer // the one this turn answers
	// refused tells the operator why their yes or no (word) was not taken, and
	// what to write. Nil when they have no chat for it.
	refused func(p store.StoredProposal, word, why string) error
	counted bool              // the wrong codes in msg are counted, also by an earlier run of the turn
	settled map[string]bool   // what this turn decided, or told the operator of
	decided map[string]string // what this turn decided, and how
	// which asks the operator which of several approvals they answered.
	which func(ids []string) error
	// unproven is why this turn may decide nothing, "" when it may.
	unproven string
	// work decides a change to the record of work, which only this turn's
	// message can approve (workproposal.go). Nil while the record is off.
	work func(ctx context.Context, id, decision, note string) (string, error)
	// proven refuses a message that is not proven to be the operator's own, for
	// what stays in use long after the yes.
	proven func() error
	// told tells the operator something of p in their chat. Nil when they have
	// no chat for it.
	told func(p store.StoredProposal, text string) error
	// sentTo lists what the account sent to the operator's chat lately, from
	// the channel's own history, including what did not go through KARMAX. Nil
	// when the channel keeps none.
	sentTo func(ctx context.Context, since time.Time) ([]comms.SentText, error)
}

// first decides, before any model or tool of the turn runs, the approval
// whose code the operator's own message names, from the message itself. The
// code is then spent, so what the turn does with it afterwards changes
// nothing; a tool given it later is refused, as in any turn.
func (t *proposalDecideTool) first(ctx context.Context) {
	if t.decide == nil {
		return
	}
	// Wrong codes count here, whatever the turn's model makes of the message.
	t.countWrong()
	id := t.answered()
	if id == "" {
		return
	}
	own, _, _ := comms.OwnWords(t.msg.text)
	decision := "approve"
	if names("no", approvalCodes.given(id), own) {
		decision = "reject"
	}
	_, _ = t.Execute(ctx, map[string]any{"id": id, "decision": decision})
}

// byCode is the message's own words when a code in them can answer, "" for a
// forwarded message or a quote with no sure end: those are somebody else's
// words, so a code in them decides nothing and a wrong one does not count.
func (t *proposalDecideTool) byCode() string {
	own, _, sure := comms.OwnWords(t.msg.text)
	if !sure || t.msg.forwarded != nil && *t.msg.forwarded {
		return ""
	}
	return own
}

// answered is the approval that the message answers with its code, "" for none.
func (t *proposalDecideTool) answered() string { return approvalCodes.whose(t.byCode()) }

// countWrong counts the wrong codes in the turn's message, once for a message
// (see operatorTurnTools). A message nobody vouches for uses up no code that
// takes a proven sender.
func (t *proposalDecideTool) countWrong() {
	if t.counted || t.unproven != "" {
		return
	}
	t.counted = true
	own := t.byCode()
	approvalCodes.attempt(own, func(id string) bool {
		p, err := t.store.GetProposal(id)
		if err != nil || p == nil || p.Kind != api.WorkProposal && p.Kind != api.HowtoProposal {
			return true
		}
		return t.proven != nil && t.proven() == nil
	})
}

// chatSyncWait is how long the chat's own history is waited for at a yes. A
// slower one is not waited for: what the store has is compared instead.
const chatSyncWait = 3 * time.Second

// syncChat reads, as cheaply as it can, what the account sent to the
// operator's chat before their answer, also what did not go through KARMAX,
// so that a code a message named before the sync brought it is void. A session
// with a free shell can still send in ways no history here shows.
//
// A message in the history that holds the code voids it unless the operator
// wrote it or it is the request itself: see decision.
func (t *proposalDecideTool) syncChat(ctx context.Context, since time.Time, code string, shown approvalShown) {
	sent := t.history(ctx, since)
	written := cmp.Or(t.msg.written, time.Now())
	request := map[string]bool{}
	for _, s := range shown.Sent {
		request[s.Text] = true
		for _, k := range s.Parts {
			request[k] = true
		}
	}
	for _, m := range sent {
		if !m.At.Before(written) {
			continue
		}
		_, _, named := codeSpan(m.Text, map[string]bool{strings.ToLower(code): true})
		theRequest := request[textKey(m.Text)] || request[textKey(approvalCodes.Mask(m.Text))]
		if decision(t.writerOf(m, since), sayingOf(m.Text, code), named, theRequest, 1) == voidCode {
			withheld.Out(m.Text)
		}
	}
}

// history is what the account sent to the operator's chat since a moment, from
// the channel's own history, as far as it can be read in chatSyncWait.
func (t *proposalDecideTool) history(ctx context.Context, since time.Time) []comms.SentText {
	if t.sentTo == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, chatSyncWait)
	defer cancel()
	sent, err := t.sentTo(ctx, since)
	if err != nil {
		return nil
	}
	return sent
}

// nothingElseSince is nil when the chat's own history has nothing after the
// last showing of p, before the operator wrote, that KARMAX did not send: a
// session's shell may have asked something else ("Lunch on Friday?"), which a
// plain yes could answer.
func (t *proposalDecideTool) nothingElseSince(shown approvalShown, written time.Time) error {
	if len(shown.Sent) == 0 {
		return nil
	}
	last := shown.Sent[len(shown.Sent)-1].At
	sent := t.history(context.Background(), last)
	if len(sent) == 0 {
		return nil
	}
	ours := map[string]bool{}
	for _, s := range shown.Sent {
		ours[s.Text] = true
		for _, k := range s.Parts {
			ours[k] = true
		}
	}
	if all, err := t.store.SentBetween(last.Add(-time.Minute), written.Add(time.Minute)); err == nil {
		for _, m := range all {
			if t.writerOfStored(m) == byKarmax { // not a shell's send, seen by its echo
				ours[textKey(m.Content)] = true
			}
		}
	}
	for _, m := range sent {
		if m.At.After(last) && m.At.Before(written) && !ours[textKey(m.Text)] && !ours[textKey(approvalCodes.Mask(m.Text))] && t.writerOf(m, shown.Sent[0].At) == byOther {
			return errNeedsCode{"something else was sent to their chat after it, so a plain yes could be to that"}
		}
	}
	return nil
}

// conditional reports a yes with its code and words of more: a condition, a
// limit or a change ("yes CODE but only the old ones"). A sign or a question
// is no condition; it is refused as before. The code is in one word right after
// the yes: in "ok, see you at 5 pm" or "yes, book BA 245" nothing is a code.
func conditional(own, code string) bool {
	if strings.ContainsAny(own, "?¿؟") || answerOf(own) == saysNo {
		return false
	}
	from, to, ok := codeSpan(own, map[string]bool{strings.ToLower(code): true})
	if !ok {
		return false
	}
	isReply := func(w string) bool { return w == "reply" }
	if !plainYes(own[:from], slices.DeleteFunc(spoken(own[:from]), isReply)) ||
		slices.ContainsFunc(lettersOf(own[from:to])[1:], func(l codeLetter) bool { return l.starts }) {
		return false
	}
	words := slices.DeleteFunc(spoken(own[:from]+" "+own[to:]), isReply)
	for len(words) > 0 {
		n := phrase(words, courtesies)
		if n == 0 {
			break
		}
		words = words[n:]
	}
	// A clear yes first: "wait with CODE", "what is CODE" or "not yet CODE"
	// say no yes, and leave the request open.
	n := phrase(words, yesWords)
	if n == 0 || strings.HasPrefix(words[0], "approve") && len(words) == n {
		return false
	}
	letters := 0
	for i, w := range words[n:] {
		rest := words[n+i:]
		if phrase(rest, refusals) > 0 || phrase(rest, waiting) > 0 && w != "but" && w != "unless" {
			return false // a no or a wait beside the yes: no clear yes
		}
		if strings.IndexFunc(w, unicode.IsLetter) >= 0 && !yesWords[w] && !courtesies[w] {
			letters++
		}
	}
	return letters > 0
}

// errCondition is a yes with its code and more: a condition. Nothing is run.
type errCondition struct{ words string }

func (e errCondition) Error() string {
	return "the operator's yes came with a condition, so nothing was run"
}

func (t *proposalDecideTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "proposal.decide",
		Description: "Approve or reject a pending approval by its proposal id, exactly as the operator would in the app. Approving runs the proposed action. Use only when the operator, in this very message, answers that proposal: their own words decide, and are read again here. When their answer is not accepted they are told why and what to write, so do not write to them about it yourself. To take back an approval you asked for, use propose with withdraw.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"id": {"type": "string", "description": "The proposal id."},
				"decision": {"type": "string", "enum": ["approve", "reject"]}
			},
			"required": ["id", "decision"]
		}`),
	}
}

func (t *proposalDecideTool) Execute(ctx context.Context, in map[string]any) (tools.ToolResult, error) {
	id, _ := in["id"].(string)
	decision, _ := in["decision"].(string)
	id = strings.TrimSpace(id)
	if id == "" || (decision != "approve" && decision != "reject") {
		return tools.ErrorResult(fmt.Errorf("id and a decision of approve or reject are required")), nil
	}
	p, err := t.store.GetProposal(id)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	if p == nil {
		return tools.ErrorResult(fmt.Errorf("no such proposal")), nil
	}
	// The approval is the one whose code the operator wrote, whichever the
	// model guessed.
	if named := t.answered(); named != "" && named != p.ID {
		if q, err := t.store.GetProposal(named); err == nil && q != nil {
			p, id = q, q.ID
		}
	}
	if t.decided[id] == decision {
		return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title, "note": "decided already in this turn"}), nil
	}
	word := "yes"
	if decision == "reject" {
		word = "no"
	}
	if t.unproven != "" {
		return t.refuse(*p, word, t.unproven), nil
	}
	if p.Status != "pending" {
		return t.refuse(*p, word, "it is "+p.Status+" already, and nothing more was done"), nil
	}
	// What takes a proven sender is proven before its code is read, so that a
	// message nobody vouches for cannot use the code up.
	if p.Kind == api.WorkProposal || p.Kind == api.HowtoProposal && decision == "approve" {
		if t.proven == nil {
			return t.refuse(*p, word, "nobody can say who wrote this"), nil
		}
		if err := t.proven(); err != nil {
			return t.refuse(*p, word, err.Error()), nil
		}
	}
	t.countWrong()
	own, why := t.answers(*p, word)
	if errors.Is(why, errLate) && t.namesCode(*p) && t.msg.arrived.After(t.msg.written) {
		// The phone's clock may be minutes behind. The right code, from the
		// operator's own account (proven above), is read by when KARMAX
		// received the message instead.
		t.msg.written = t.msg.arrived
		own, why = t.answers(*p, word)
	}
	if errors.Is(why, errLate) {
		// Never silence: they are asked once again, with the code.
		return t.refuse(*p, word, why.Error()), nil
	}
	if which := (errWhich{}); errors.As(why, &which) && t.which != nil && !t.settled[p.ID] {
		if err := t.which(which.ids); err != nil {
			return tools.ErrorResult(fmt.Errorf("nothing was decided: %s. %w; they can answer it in the app", why, err)), nil
		}
		for _, id := range which.ids {
			t.settle(id)
		}
		return tools.ErrorResult(errors.New("nothing was decided: " + why.Error() + ". Their chat has a message that asks which, with the code of each; wait for that answer")), nil
	}
	if cond := (errCondition{}); errors.As(why, &cond) {
		return t.conditional(ctx, *p, cond), nil
	}
	if why != nil {
		return t.refuse(*p, word, why.Error()), nil
	}
	if p.Kind == api.WorkProposal && t.work != nil {
		done, err := t.work(ctx, id, decision, own)
		if err != nil {
			return t.refuse(*p, word, err.Error()), nil
		}
		t.settle(id)
		t.decidedAs(id, decision)
		return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title, "done": done}), nil
	}
	if err := t.decide(*p, decision, own, byOperatorsChat); err != nil {
		return t.refuse(*p, word, err.Error()), nil
	}
	t.settle(id)
	t.decidedAs(id, decision)
	return tools.SuccessResult(map[string]any{"id": id, "decision": decision, "title": p.Title}), nil
}

// conditional answers a yes with a condition: nothing is run, the code the
// turn read is replaced, the operator's words go to the session that asked as
// why it was not approved, and the operator reads that it will come back
// changed.
func (t *proposalDecideTool) conditional(ctx context.Context, p store.StoredProposal, cond errCondition) tools.ToolResult {
	approvalCodes.void(p.ID)
	approvalCodes.codeFor(p, time.Now())
	note := "The operator's yes came with a condition, so nothing was run. Their words: " + cond.words
	var err error
	if p.Kind == api.WorkProposal && t.work != nil {
		_, err = t.work(ctx, p.ID, "reject", note)
	} else {
		err = t.decide(p, "reject", note, byOperatorsChat)
	}
	if err != nil {
		return t.refuse(p, "yes", "it came with a condition, so nothing was run, and their words could not be passed on: "+err.Error())
	}
	t.settle(p.ID)
	t.decidedAs(p.ID, "reject")
	if t.told != nil {
		_ = t.told(p, "Not approved: your yes came with a condition, so nothing was run. Your words went to the session that asked; the request will come back changed, with a new code.\n\n"+clipRunes(p.Title, approvalTitleMost))
	}
	return tools.ErrorResult(errors.New("nothing was run: the operator's yes came with a condition. Their words went to the session that asked, as why it was not approved; it comes back as a changed request"))
}

func (t *proposalDecideTool) decidedAs(id, decision string) {
	if t.decided == nil {
		t.decided = map[string]string{}
	}
	t.decided[id] = decision
}

func (t *proposalDecideTool) settle(id string) {
	if t.settled == nil {
		t.settled = map[string]bool{}
	}
	t.settled[id] = true
}

// refuse says why nothing was decided, here and, once a turn, to the operator.
// Who asks here is not told the code.
func (t *proposalDecideTool) refuse(p store.StoredProposal, word, why string) tools.ToolResult {
	switch {
	case t.settled[p.ID]:
		return tools.ErrorResult(errors.New("nothing was decided: " + why + ". The operator knows"))
	case t.refused == nil:
		return tools.ErrorResult(errors.New("nothing was decided: " + why + ". They can answer it in the app"))
	}
	if err := t.refused(p, word, why); err != nil {
		return tools.ErrorResult(fmt.Errorf("nothing was decided: %s. %w; they can answer it in the app", why, err))
	}
	t.settle(p.ID)
	return tools.ErrorResult(errors.New("nothing was decided: " + why + ". Their chat has a message that says why and what to write; wait for that answer"))
}

// operatorAnswer is what the platform and the clock say of one message of the
// operator's.
type operatorAnswer struct {
	text    string
	kind    string // of the channel
	chat    string
	account string // the KARMAX channel it came in on
	sender  string // who wrote it, as the channel names them
	replyTo string // the platform's id of the message it replies to
	// forwarded is nil when the channel does not say.
	forwarded *bool
	written   time.Time // now if zero
	arrived   time.Time // by the clock that dates what KARMAX sends
}

func messageOf(evt bus.Event) operatorAnswer {
	str := func(key string) string { s, _ := evt.Payload[key].(string); return s }
	m := operatorAnswer{text: saidIn(evt), written: writtenAt(evt), arrived: evt.Timestamp}
	if evt.Kind != bus.EventCommsMessage {
		return m // the app: no approval is shown in its chat
	}
	m.kind, m.chat, m.replyTo, m.account = str("channel_type"), str("channel_id"), str("reply_to_id"), str("karmax_channel_id")
	m.sender = str("sender_id")
	if f, ok := evt.Payload[comms.PayloadForwarded].(bool); ok {
		m.forwarded = &f
	}
	return m
}

// namesCode reports the operator's message to be an answer with the code this
// process gave p.
func (t *proposalDecideTool) namesCode(p store.StoredProposal) bool {
	return answersWith(t.byCode(), approvalCodes.given(p.ID))
}

var errLate = errors.New("this was asked after the operator's message was written, so that does not answer it; wait for their next message")

// answers is nil when the operator's message says word (yes or no) to exactly
// what they were shown of p: with the code this process gave it, or plainly,
// in a reply to it or as the one approval shown since they last wrote. own is
// what they wrote beyond that word.
func (t *proposalDecideTool) answers(p store.StoredProposal, word string) (own string, why error) {
	own, quoted, sure := comms.OwnWords(t.msg.text)
	written := cmp.Or(t.msg.written, time.Now())
	switch {
	case t.msg.forwarded != nil && *t.msg.forwarded:
		return "", errors.New("a forwarded message is not an answer in the sender's own words")
	case own == "":
		return "", errors.New("the message has no words of its own")
	case !sure:
		return "", errors.New("nobody can tell where its quote ends; write the answer as a new message, not as a reply")
	case p.CreatedAt.Truncate(time.Second).After(written):
		return "", errLate
	}
	if word == "yes" && onlyInApp(t.store, p) {
		return "", errInApp
	}
	if code := approvalCodes.given(p.ID); code != "" {
		if answersWith(own, code) {
			if approvalCodes.spent(p.ID) {
				return "", codeAnswer(approvalCodes.take(p, own)) // before anything tells that it is the right one
			}
			switch out := decision(byOperator, sayingOf(own, code), true, false, 1); {
			case out == approve && word == "yes", out == reject && word == "no":
			case out == leaveOpen && word == "yes" && conditional(own, code) && approvalCodes.anotherIn(own, p.ID):
				return "", errTwoCodes // a yes to two is no condition on the first
			case out == leaveOpen && word == "yes" && conditional(own, code):
				return "", errCondition{clipRunes(own, 1000)}
			default:
				return "", errors.New("the message says more than " + word + " and the code: a condition, a question, a change or a name")
			}
			if shown, err := shownOf(t.store, p); err == nil && len(shown.Sent) > 0 {
				t.syncChat(context.Background(), shown.Sent[0].At, code, shown)
			}
			if err := t.stillAsShown(p); err != nil {
				return "", err
			}
			return "", codeAnswer(approvalCodes.take(p, own))
		}
	}
	if len(codesTried(own)) > 0 && (word == "yes" || looksLikeCode(own)) {
		if v := approvalCodes.take(p, own); v != codeNone {
			return "", codeAnswer(v)
		}
	}
	switch said := answerOf(own); {
	case word == "yes" && said == saysNo, word == "yes" && said == saysWait:
		return "", errors.New("the message says no, or to wait, or asks something")
	case said == notOwn:
		return "", errors.New("the message quotes somebody")
	case word == "no" && said != saysNo:
		return "", errors.New("the message is no plain no")
	case word == "yes" && said != saysYes:
		return "", errors.New("the message is no plain yes; it says something more")
	}
	shown, err := shownOf(t.store, p)
	if err != nil {
		return "", err
	}
	reply := t.msg.replyTo != ""
	switch {
	case word == "yes" && !askedRecently(p):
		return "", errNeedsCode{"it was asked more than two days ago"}
	case word == "yes" && !shown.Whole:
		return "", errNeedsCode{"not all of it was shown word for word"}
	case reply && !shown.repliedTo(t.msg.replyTo):
		return "", errors.New("the message replies to something else")
	case !reply && quoted != "":
		return "", errors.New("the message quotes something, and the chat does not say which message that is")
	case !reply:
		if err := t.toTheLast(p, shown, written); err != nil {
			return "", err
		}
	}
	if word == "yes" && !reply {
		if err := t.nothingElseSince(shown, written); err != nil {
			return "", err
		}
	}
	if word == "no" {
		return noteIn(own), nil
	}
	// A yes to the hard floor names the code, but in a reply to that very
	// message, which the chat says was no forward.
	if p.Floor != store.FloorOff && !(reply && t.msg.forwarded != nil) {
		if p.Floor == "" {
			return "", errNeedsCode{"it has not been classified as off the hard floor"}
		}
		return "", errNeedsCode{"it is on the hard floor"}
	}
	return own, nil
}

// onlyInApp reports a request the chat was shown with no code: too long for it.
func onlyInApp(db *store.Store, p store.StoredProposal) bool {
	shown, err := shownOf(db, p)
	return err == nil && len(shown.Sent) > 0 && !slices.ContainsFunc(shown.Sent, func(s sentApproval) bool { return !s.App })
}

// errInApp is a yes to a request too long for the chat, which has no code there.
var errInApp = errors.New("it is too long to be shown whole in this chat, so it has no code here and is answered in the app, where the whole text stands above the button")

// errNeedsCode is a plain yes to what takes its code.
type errNeedsCode struct{ why string }

func (e errNeedsCode) Error() string { return "this one needs its code: " + e.why }

// errWhich is a plain answer that could be to any of several approvals.
type errWhich struct{ ids []string }

func (e errWhich) Error() string {
	return "more than one approval was shown since the operator last wrote, so a plain answer does not say which"
}

// codeAnswer is why a code was not taken, nil when it was.
func codeAnswer(v codeVerdict) error {
	switch v {
	case codeRight:
		return nil
	case codeNotHere:
		return errNeedsCode{"the code is not known here: KARMAX restarted, or another KARMAX gave it"}
	case codeOther:
		return errors.New("that is the code of another approval")
	case codeNamed:
		return errMisused
	case codeStale:
		return errNeedsCode{"its text changed since that code was given"}
	case codeVoid:
		return errNeedsCode{"too many wrong codes"}
	}
	return errors.New("that is not its code")
}

const (
	// readingTakes is how long it takes to read an approval and answer it.
	readingTakes = 5 * time.Second
	// inMindFor is how long an approval stays what a plain yes is to.
	inMindFor = 24 * time.Hour
)

// errTwoCodes is a yes to more than one approval. It decides none of them.
var errTwoCodes = errors.New("one code in one message: answer each approval in a message of its own")

// errMisused is a code void because a message misused it.
var errMisused = errNeedsCode{"a message other than the request misused its code, or the request's message was changed, so that code is void"}

// stillAsShown is nil while a message of ours that asked for p still reads as
// it was shown. When none does, a message was changed under its code: the
// code is void.
func (t *proposalDecideTool) stillAsShown(p store.StoredProposal) error {
	shown, err := shownOf(t.store, p)
	if err != nil || len(shown.Sent) == 0 {
		return err
	}
	var from time.Time
	for _, s := range shown.Sent {
		if s.Text != "" && (from.IsZero() || s.At.Before(from)) {
			from = s.At
		}
	}
	if from.IsZero() {
		return nil
	}
	all, err := t.store.SentBetween(from.Add(-time.Hour), time.Now().Add(time.Minute))
	if err != nil {
		return err
	}
	went := map[string]bool{}
	for _, m := range all {
		went[textKey(m.Content)] = true
	}
	// A request in parts stands only while every part is as it went.
	for _, s := range shown.Sent {
		if went[s.Text] && !slices.ContainsFunc(s.Parts, func(k string) bool { return !went[k] }) {
			return nil
		}
	}
	approvalCodes.void(p.ID)
	return errMisused
}

// toTheLast is nil when p was the last thing sent to the chat of the message,
// whoever in KARMAX sent it, and the one approval shown there since the
// operator last wrote. What is dated in the same second as the approval counts
// as sent after it.
func (t *proposalDecideTool) toTheLast(p store.StoredProposal, shown approvalShown, written time.Time) error {
	notHere := errors.New("it was not shown in this chat")
	if len(shown.Sent) == 0 || t.msg.chat == "" {
		return notHere
	}
	arrived := t.msg.arrived
	if arrived.Before(written) {
		arrived = written
	}
	from := shown.Sent[0].At.Add(-time.Hour)
	all, err := t.store.SentBetween(from, arrived)
	if err != nil {
		return err
	}
	chat, before, last := comms.ChatKey(t.msg.kind, t.msg.chat), time.Time{}, time.Time{}
	// Every approval shown since the operator last wrote, but p: with one, a
	// plain answer could be to either, and they are asked which.
	if which, err := t.shownSince(p, chat, written, arrived); err != nil || len(which) > 1 {
		return cmp.Or(err, error(errWhich{which}))
	}
	between := false
	for _, m := range all {
		if comms.ChatKey(m.ChannelType, m.ChannelID) != chat {
			continue
		}
		if key := textKey(m.Content); slices.ContainsFunc(shown.Sent, func(s sentApproval) bool { return s.Text == key }) {
			between = !before.IsZero() && !before.Before(m.CreatedAt)
			last = m.CreatedAt
			continue
		}
		before, between = m.CreatedAt, true
	}
	switch {
	case last.IsZero():
		return notHere
	case last.After(written):
		return errLate
	case between:
		return errors.New("something else was sent after it, so a plain answer could be to that")
	case written.Sub(last) > inMindFor:
		return errors.New("it was shown more than a day before the answer")
	case written.Sub(last) < readingTakes && last.Sub(before) < time.Hour:
		return errors.New("the answer came within seconds of it, so it could be to what was sent before")
	}
	return nil
}

// shownSince is p and every other approval that waits and was shown in chat
// since the operator last wrote there, up to arrived.
func (t *proposalDecideTool) shownSince(p store.StoredProposal, chat string, written, arrived time.Time) ([]string, error) {
	since := written.Add(-inMindFor)
	got, err := t.store.ReceivedBetween(since, written)
	if err != nil {
		return nil, err
	}
	for _, m := range got {
		if comms.ChatKey(m.ChannelType, m.ChannelID) == chat && m.CreatedAt.Truncate(time.Second).Before(written.Truncate(time.Second)) {
			since = m.CreatedAt
		}
	}
	waiting, err := t.store.ListProposals("pending", 1000)
	if err != nil {
		return nil, err
	}
	which := []string{p.ID}
	for _, o := range waiting {
		if o.ID == p.ID || !askedRecently(o) { // an old one takes its own code
			continue
		}
		s, err := shownOf(t.store, o)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(s.Sent, func(m sentApproval) bool { return !m.At.Before(since) && !m.At.After(arrived) }) {
			which = append(which, o.ID)
		}
	}
	return which, nil
}

// byOperatorsChat is who decides through proposal.decide.
const byOperatorsChat = "operator (whatsapp)"

// ownWords is the one message an answer is read from. A turn over several of
// the operator's messages has them all in its text, where what one of them
// quotes would pass for their own words, and an earlier yes for a later one.
func ownWords(evt bus.Event) bus.Event {
	own, several := evt.Meta[bus.MetaOwnWords]
	if !several {
		return evt
	}
	evt.Payload = maps.Clone(evt.Payload)
	evt.Payload["content"] = own
	return evt
}

// saidIn is the text of the message a turn answers.
func saidIn(evt bus.Event) string {
	s, _ := evt.Payload["content"].(string)
	return s
}

// writtenAt is when the message a turn answers was written, the turn's start if
// nothing says.
func writtenAt(evt bus.Event) time.Time {
	at := evt.Timestamp
	if in, ok := comms.InboundFromEvent(evt); ok && !in.At.IsZero() && (at.IsZero() || in.At.Before(at)) {
		at = in.At
	}
	if at.IsZero() {
		return time.Now()
	}
	return at
}

// proposalListTool reads the approvals KARMAX has asked for. Their titles and
// summaries are the operator's business, so it is lent like proposal.decide, and
// also to turns no person's message started (see operatorTurnTools).
type proposalListTool struct {
	store *store.Store
	// show is proposalDecideTool's, in the operator's own turns only.
	show func(store.StoredProposal) error
	// showNumber shows the one of that number on the list sent after a start;
	// in the operator's own turns only.
	showNumber func(int) error
}

// showAtOnce is how many approvals one listing sends to the operator again.
const showAtOnce = 3

func (t *proposalListTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name:        "proposal.list",
		ReadOnly:    true,
		Description: "List approvals KARMAX has asked the operator for, oldest first, with their ids and how long they have waited. Read only. Check here before proposing something again.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"status": {"type": "string", "enum": ["pending", "approved", "rejected", "withdrawn", "expired", "executed", "failed", "all"], "description": "Default pending."},
				"older_than": {"type": "string", "description": "Only those raised at least this long ago, e.g. '36h' or '7d'."},
				"newer_than": {"type": "string", "description": "Only those raised within this long, e.g. '24h' or '30d'."},
				"limit": {"type": "integer", "description": "Most to return. Default 50, at most 200."},
				"number": {"type": "integer", "description": "Only when the operator asks to see one by its number on the list KARMAX sent after a restart: that one is sent to them whole, with its code."}
			}
		}`),
	}
}

func (t *proposalListTool) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	if n, ok := in["number"].(float64); ok {
		if t.showNumber == nil {
			return tools.ErrorResult(errors.New("only the operator's own message can ask for one by its number")), nil
		}
		if err := t.showNumber(int(n)); err != nil {
			return tools.ErrorResult(fmt.Errorf("nothing was sent: %w", err)), nil
		}
		return tools.SuccessResult(map[string]any{"number": int(n), "sent": "it is in their chat, whole, with its code"}), nil
	}
	status, _ := in["status"].(string)
	switch status = strings.ToLower(strings.TrimSpace(status)); status {
	case "":
		status = "pending"
	case "all":
		status = ""
	case "pending", "approved", "rejected", "withdrawn", "expired", "executed", "failed":
	default:
		return tools.ErrorResult(fmt.Errorf("unknown status %q (use pending, approved, rejected, withdrawn, executed, failed or all)", status)), nil
	}
	now := time.Now()
	before, err := timeAgo(in["older_than"], now)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("older_than: %w", err)), nil
	}
	after, err := timeAgo(in["newer_than"], now)
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("newer_than: %w", err)), nil
	}
	limit := 50
	if n, _ := in["limit"].(float64); n >= 1 {
		limit = int(math.Min(n, 200))
	}
	found, total, err := t.store.ProposalsByAge(status, before, after, limit)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	rows, sent := make([]map[string]any, 0, len(found)), 0
	for _, p := range found {
		row := map[string]any{
			"id": p.ID, "status": p.Status, "title": safety.MaskCommands(p.Title), "summary": clipRunes(safety.MaskCommands(p.Summary), 300),
			"created_at": p.CreatedAt.Format(time.RFC3339), "age": roughAge(now.Sub(p.CreatedAt)),
		}
		if p.Kind != "" {
			row["kind"] = p.Kind
		}
		if p.DecidedAt != nil {
			row["decided_at"] = p.DecidedAt.Format(time.RFC3339)
		}
		if p.Status == "pending" && p.Kind != api.WorkProposal {
			shown, err := shownOf(t.store, p)
			if err != nil {
				return tools.ErrorResult(err), nil
			}
			if !shown.Whole || p.Floor != store.FloorOff {
				row["needs_code"] = "a plain yes may not approve it; the operator answers with the code in the message about it"
			}
			// One from before KARMAX kept what it showed. What was never sent
			// stays unsent.
			if shown.unrecorded && p.Floor != store.FloorOff && t.show != nil && sent < showAtOnce && t.show(p) == nil {
				sent++
			}
		}
		if p.RunState != "" {
			row["run"] = p.RunState
		}
		rows = append(rows, row)
	}
	return tools.SuccessResult(map[string]any{"total": total, "shown": len(rows), "proposals": rows}), nil
}

// timeAgo reads a duration such as "36h" or "7d" as that long before now. No
// value is the zero time: no bound.
func timeAgo(v any, now time.Time) (time.Time, error) {
	s, _ := v.(string)
	if s = strings.TrimSpace(s); s == "" {
		return time.Time{}, nil
	}
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n float64
		n, err = strconv.ParseFloat(days, 64)
		d = time.Duration(n * float64(24*time.Hour))
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return time.Time{}, fmt.Errorf("could not read %q as a duration: use forms like '36h' or '7d'", s)
	}
	return now.Add(-d), nil
}

func roughAge(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
}

// isOperatorTurn is the deterministic gate: only a message the operator sent,
// or the app. A message that names no chat holds no rights either.
func isOperatorTurn(evt bus.Event, fromOperator func(bus.Event) bool) bool {
	if evt.Kind == bus.EventCommsMessage {
		if chatID, _ := evt.Payload["channel_id"].(string); chatID == "" {
			return false
		}
	}
	return fromOperator(evt)
}

// startedByNobody reports a turn that no message from a person began: a timer, a
// job, an alarm. A workflow's turn may be answering someone, so it is not one.
func startedByNobody(evt bus.Event) bool {
	if evt.Kind == bus.EventCommsMessage {
		return false
	}
	if loop, _ := evt.Payload["loopkit"].(string); loop != "" {
		return false
	}
	_, talking := bus.ConversationOf(evt)
	return !talking
}

// operatorTurnTools are the tools held only by the operator's own turns and,
// for reading approvals, by turns nobody's message started.
func (rt *KarmaxRuntime) operatorTurnTools(evt bus.Event) []tools.Tool {
	if rt.api == nil || rt.store == nil {
		return nil
	}
	list := &proposalListTool{store: rt.store}
	if isOperatorTurn(evt, rt.fromOperator) {
		evt = ownWords(evt)
		proven := func() error { return rt.provenOperator(evt) }
		decide := &proposalDecideTool{store: rt.store, msg: messageOf(evt), proven: proven}
		decide.decide = rt.decideShown
		if decide.decide == nil {
			decide.decide = rt.api.DecideShown
		}
		if rt.mirror != nil {
			decide.refused, decide.which, list.show, list.showNumber = rt.mirror.refused, rt.mirror.askWhich, rt.mirror.askByCode, rt.mirror.showNumber
			decide.told = rt.mirror.tell
		}
		if rt.comms != nil && decide.msg.account != "" && decide.msg.chat != "" {
			account, chat := decide.msg.account, decide.msg.chat
			decide.sentTo = func(ctx context.Context, since time.Time) ([]comms.SentText, error) {
				return rt.comms.SentTo(ctx, account, chat, since)
			}
		}
		decide.unproven = rt.senderUnproven(evt)
		if asks := rt.workAsks(); asks != nil {
			decide.work = func(ctx context.Context, id, decision, note string) (string, error) {
				return asks.decide(ctx, evt, id, decision, note)
			}
		}
		// No people.confirm: integration took it out (1899d35a); only the
		// operator's own words confirm a handle (peoplecommand.go).
		// A turn that runs again answers the same message: its wrong codes are
		// counted, and the right one is used up and would count as a wrong one.
		decide.counted = !decidedFirst(evt.ID)
		if !decide.counted {
			if rt.mirror != nil && decide.unproven == "" && proven() == nil {
				rt.mirror.dropOld(decide.msg)
			}
			decide.first(context.Background())
		}
		return []tools.Tool{decide, list}
	}
	if startedByNobody(evt) {
		return []tools.Tool{list}
	}
	return nil
}

// firstDecided holds the turns whose message has decided its code already, so
// that a turn whose tools are lent again does not decide it twice.
var firstDecided = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// decidedFirst reports whether the turn of event id is the first to decide
// from its message, and notes that it is.
func decidedFirst(id string) bool {
	if id == "" {
		return true
	}
	firstDecided.Lock()
	defer firstDecided.Unlock()
	if _, ok := firstDecided.at[id]; ok {
		return false
	}
	now := time.Now()
	for k, at := range firstDecided.at {
		if now.Sub(at) > time.Hour {
			delete(firstDecided.at, k)
		}
	}
	firstDecided.at[id] = now
	return true
}
