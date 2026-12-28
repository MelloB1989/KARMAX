package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// A failed turn, told truthfully.
//
// The operator used to get "something failed, please send it again" whatever
// the turn had done — including turns that had already started the work or
// written to someone as them, where sending it again does it twice. The
// notice now says what was already done, what failed, and whether to send it
// again.

// turnFailure is a turn whose brain failed, with the tool calls it had made
// before it did: they travel with the error so they can be told.
type turnFailure struct {
	calls []karmahelper.ToolCallRecord
	err   error
}

func (f *turnFailure) Error() string { return f.err.Error() }
func (f *turnFailure) Unwrap() error { return f.err }

// afterFailedTurn is what a failed turn still owes the operator: an answer in
// their own chat saying what happened, and, for any turn, the policy's report
// of what it sent as them before it failed.
func (a *Agent) afterFailedTurn(in turnInput, evt bus.Event, started time.Time, cause error) {
	a.tellOperatorTurnFailed(in, evt, started, cause)
	if in.told {
		return
	}
	a.deliverReport(in, evt, started.Truncate(time.Second), "")
}

// tellOperatorTurnFailed answers an operator message whose turn failed. A
// failed turn used to end in a log line and nothing else, so from the chat it
// looked exactly like being ignored. Monitored chats get nothing: a stranger
// should never see KARMAX's internals, and their loops decide replies anyway.
// It reports whether the operator was told.
func (a *Agent) tellOperatorTurnFailed(in turnInput, evt bus.Event, started time.Time, cause error) (told bool) {
	if evt.Kind != bus.EventCommsMessage || a.commsSend == nil {
		return false
	}
	if !a.actsOnce() {
		if !in.work.cut() && a.runCtx() != nil && a.runCtx().Err() != nil {
			return false // shutting down; the journal replays the turn on restart
		}
	} else if !in.outlived && in.set.ctx != nil && in.set.ctx.Err() != nil {
		return false // its run ended: failTurn tells of it in the next, and lanes keep theirs for the next start
	}
	if in.acted && len(in.events) > 1 {
		return false // the lanes tell of it, naming each message (tellActed)
	}
	channelID, _ := evt.Payload["karmax_channel_id"].(string)
	target, _ := evt.Payload["channel_id"].(string)
	if channelID == "" || !a.FromOperator(evt) {
		return false
	}
	// Others read a group that is not listed as the operator's.
	if group, _ := evt.Payload["is_group"].(bool); target == "" || (group && !a.InOperatorChat(evt)) {
		return false
	}
	if a.answeredSince(in.batch, target, started.Truncate(time.Second), in.older) {
		return false
	}
	// Named also when an earlier word told of it: only a turn that is known to
	// have sent nothing may be called safe to send again.
	done, known := a.doneBy(in, started, cause)
	done = a.withSent(done, in.did)
	in.unsure = in.unsure || !known || (in.did != nil && in.did.Unread)
	// What was done as the operator is told whatever the message was; only a
	// turn that did nothing asks whether the failure is worth a word.
	maybe := a.maybeDone(in, started)
	if len(done) == 0 && len(maybe) == 0 && !in.unsure && !in.work.cut() && !a.shouldTellOperatorTurnFailed(evt, cause) {
		return false
	}
	text := turnFailedNotice(rootCause(cause), done, in.unsure || len(done) == 0 && len(maybe) > 0, len(in.events)) + maybeNotice(maybe)
	if err := a.sendStatus(channelID, target, text); err != nil {
		if in.work.cut() {
			a.log.Warn("could not tell the operator a turn failed", zap.Error(err))
			return false // tellCut puts it in the app
		}
		// What it names is marked as told, so it must reach them another way.
		a.log.Warn("could not tell the operator a turn failed; sending it as a report", zap.Error(err))
		a.sendReport(text)
	}
	return true
}

// turnFailedNotice says what failed, what had already been done, and whether
// to send the message again, or the messages, when the turn was about several.
func turnFailedNotice(why string, done []string, unsure bool, messages int) string {
	if why == "" {
		why = "something failed on my side"
	}
	that := "that"
	if messages > 1 {
		that = fmt.Sprintf("those %d messages", messages)
	}
	if len(done) == 0 && unsure {
		return fmt.Sprintf("I couldn't finish %s: %s. I can't tell whether any of it was done, so look before you send it again.", that, why)
	}
	if len(done) == 0 {
		return fmt.Sprintf("I couldn't handle %s: %s. Nothing was done yet, so it's safe to send it again.", that, why)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "I couldn't finish %s: %s.\nAlready done before it stopped:\n", that, why)
	for _, d := range done {
		b.WriteString("• " + d + "\n")
	}
	if unsure {
		b.WriteString(notAllKnown)
	}
	b.WriteString("So don't send it again as it was — that would do these twice. Tell me what's still missing, if anything.")
	return b.String()
}

// notAllKnown is said beside what is known to be done when part of the record
// could not be read.
const notAllKnown = "There may be more: I couldn't read everything that was recorded.\n"

// maxDoneLines bounds the actions a failure notice lists by name.
const maxDoneLines = 5

// doneDuring is what a failed turn had already done: what reached other
// people as the operator since it began (the outbound ledger, which every
// sending tool writes, whichever brain or tool sent it), then the actions it
// took — commands run by name, anything else counted. Calls that themselves
// failed did nothing and are left out.
func (a *Agent) doneDuring(started time.Time, cause error, older map[string]bool) (done []string, known bool) {
	return a.doneBy(turnInput{older: older}, started, cause)
}

// doneBy is doneDuring for a turn, which may be one of several at work.
func (a *Agent) doneBy(in turnInput, started time.Time, cause error) (done []string, known bool) {
	sent, err := a.sentBy(in, started)
	done = append([]string(nil), in.done...)
	for _, s := range sent {
		if !slices.Contains(done, s) {
			done = append(done, s)
		}
	}
	if errors.Is(err, errToldBefore) && len(sent)+len(in.done) > 0 {
		err = nil // that something was sent is said anyway
	}

	var f *turnFailure
	if !errors.As(cause, &f) {
		return done, err == nil
	}
	if len(in.done) > 0 {
		return done, err == nil // its calls are in the caller's list
	}
	return append(done, describeCalls(f.calls, maxDoneLines-len(done))...), err == nil
}

// describeCalls says what a turn's calls did: at most room of them by name, and
// the rest counted.
func describeCalls(calls []karmahelper.ToolCallRecord, room int) []string {
	var done []string
	others := map[string]int{}
	seen := map[string]bool{}
	for _, tc := range calls {
		if tc.Error != nil || tc.Result.IsError {
			continue
		}
		line := describeAction(tc.Name, tc.Input)
		if line == "" {
			if cmd, _ := tc.Input["command"].(string); strings.TrimSpace(cmd) != "" {
				line = "ran `" + truncateStr(firstLineOf(cmd), 80) + "`"
			}
		}
		if line == "" || len(done) >= room {
			others[tc.Name]++
			continue
		}
		if !seen[line] {
			seen[line] = true
			done = append(done, line)
		}
	}
	if n := countOf(others); n > 0 {
		done = append(done, fmt.Sprintf("and %d other tool call(s) (%s)", n, namesOf(others)))
	}
	return done
}

// rootCause is a failure in its own words: the innermost error, without the
// layers that wrapped it on the way out.
func rootCause(err error) string {
	if err == nil {
		return ""
	}
	for {
		next := errors.Unwrap(err)
		if next == nil || strings.TrimSpace(next.Error()) == "" {
			break
		}
		err = next
	}
	return truncateStr(strings.TrimRight(strings.TrimSpace(err.Error()), "."), 200)
}

// shouldTellOperatorTurnFailed asks Jev; with no answer the operator is told.
func (a *Agent) shouldTellOperatorTurnFailed(evt bus.Event, cause error) bool {
	a.mu.RLock()
	d := a.decider
	a.mu.RUnlock()
	if d == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	msg, _ := evt.Payload["content"].(string)
	state := map[string]any{"operator_message": msg, "failure": rootCause(cause), "already_done": "nothing"}
	res, err := d(ctx, state, loopkit.Questions{
		"tell": loopkit.Noul("The operator sent this message and the turn handling it failed before replying, having done nothing. Should the operator be told it failed, so they can send it again?").
			When("the message expected a reply or an action", "the message needed no response, such as an acknowledgement or a reaction"),
	})
	if err != nil || res == nil {
		return true
	}
	return res.Yes("tell", 0.5)
}

func firstLineOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i]) + " …"
	}
	return s
}

func countOf(m map[string]int) int {
	n := 0
	for _, c := range m {
		n += c
	}
	return n
}

func namesOf(m map[string]int) string {
	names := make([]string, 0, len(m))
	for name, c := range m {
		if c > 1 {
			name = fmt.Sprintf("%s ×%d", name, c)
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
