package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
)

// The operating policy, as the agent applies it.
//
// The operator decided: act freely, including writing to people as them, and
// tell them after — on WhatsApp only for hard-floor approvals, urgent items,
// and one line per turn saying what was sent as them. The model is told the
// policy every turn (buildPolicyContext), and the reporting half is done here,
// in code, after the turn: an alarm reaching the operator must not depend on a
// model remembering to send it, and one message per turn cannot be promised by
// a model that sends as it goes.

// policyState is what the agent acts for the operator under: the policy, what
// it has reported, and the accounts it acts through (accounts.go).
type policyState struct {
	mu     sync.Mutex
	policy *policy.Policy
	report func(text string) error
	// reported holds the outbound messages already listed for the operator, so
	// two turns ending close together do not both list the same send.
	reported map[string]time.Time
	// accounts reads what is connected; seen is the source accounts events
	// have arrived from, with when.
	accounts func() []AccountInfo
	seen     map[string]time.Time
	// attention decides whether an event's turn pages the operator now,
	// waits for quiet hours or a digest, or is only recorded. Nil keeps the
	// fixed rule: urgent when its source or the screener said so.
	attention *attention.Engine
	// unsent are pages routed for a report not yet sent, by the report's
	// text: confirmed when it goes, handed back when it cannot.
	unsent map[string][]unsentPage
}

// unsentPage is an event's page riding in a report not yet sent.
type unsentPage struct {
	item     attention.Item
	decision attention.Decision
	at       time.Time
}

// SetAttention installs the attention engine that routes an event's report.
func (a *Agent) SetAttention(e *attention.Engine) {
	a.ops.mu.Lock()
	a.ops.attention = e
	a.ops.mu.Unlock()
}

func (a *Agent) attentionEngine() *attention.Engine {
	a.ops.mu.Lock()
	defer a.ops.mu.Unlock()
	return a.ops.attention
}

// SetPolicy installs the operating policy. Without one the agent runs on the
// operator's decided default.
func (a *Agent) SetPolicy(p policy.Policy) {
	a.ops.mu.Lock()
	a.ops.policy = &p
	a.ops.mu.Unlock()
}

// SetOperatorReport installs the sender for the per-turn report to the
// operator's WhatsApp.
func (a *Agent) SetOperatorReport(fn func(text string) error) {
	a.ops.mu.Lock()
	a.ops.report = fn
	a.ops.mu.Unlock()
}

func (a *Agent) operatingPolicy() policy.Policy {
	a.ops.mu.Lock()
	defer a.ops.mu.Unlock()
	if a.ops.policy == nil {
		return policy.Default()
	}
	return *a.ops.policy
}

// buildPolicyContext is the policy as the model reads it on every turn.
func (a *Agent) buildPolicyContext() string { return a.operatingPolicy().Brief() }

// sentLinePrefix marks a send the model declares in its final reply, for what
// KARMAX cannot see itself: an email or a post made through a shell command or
// a service KARMAX has no tool for. What its own acting tools send is recorded
// by them (tools.SentAs) and needs no declaration.
const sentLinePrefix = "SENT:"

// deliverTurnReport sends the turn's report, if the policy calls for one, and
// keeps it on record in the app.
func (a *Agent) deliverTurnReport(evt bus.Event, since time.Time, response string, older map[string]bool) {
	a.sendReport(a.turnReport(evt, since, response, older))
}

// sendReport delivers a composed report: kept in the app, and sent to the
// operator's WhatsApp when a sender is installed. Empty sends nothing.
func (a *Agent) sendReport(text string) {
	if text == "" {
		return
	}
	a.ops.mu.Lock()
	send := a.ops.report
	a.ops.mu.Unlock()
	if a.store != nil {
		builtin.PushAppNotificationQuiet(a.store, a.def.ID, "report", "What KARMAX did", text)
	}
	if send == nil {
		a.settlePages(text, false)
		return
	}
	if err := send(text); err != nil && !errors.Is(err, comms.ErrDuplicateSend) {
		a.log.Warn("could not send the turn report to the operator", zap.Error(err))
		a.settlePages(text, false)
		return
	}
	a.settlePages(text, true)
}

// expectPage notes a page that rides in the report text, until it is sent.
func (a *Agent) expectPage(text string, p unsentPage) {
	a.ops.mu.Lock()
	defer a.ops.mu.Unlock()
	if a.ops.unsent == nil {
		a.ops.unsent = map[string][]unsentPage{}
	}
	for k, ps := range a.ops.unsent {
		if len(ps) > 0 && time.Since(ps[0].at) > time.Hour {
			delete(a.ops.unsent, k)
		}
	}
	a.ops.unsent[text] = append(a.ops.unsent[text], p)
}

// settlePages confirms the pages a report carried once it is sent, or hands
// them back to be held for the next digest when it could not be: a page that
// never reached the operator is not a page, and teaches nothing.
func (a *Agent) settlePages(text string, sent bool) {
	a.ops.mu.Lock()
	ps := a.ops.unsent[text]
	delete(a.ops.unsent, text)
	gate := a.ops.attention
	a.ops.mu.Unlock()
	if gate == nil {
		return
	}
	for _, p := range ps {
		if sent {
			gate.Paged(p.item, p.decision)
		} else {
			gate.Failed(p.item)
		}
	}
}

// ReportTurn reports a turn KARMAX ran on its own behalf rather than for an
// event — an approved proposal carried out — as an event's turn is reported:
// what it sent as the operator since the turn began, per the policy.
func (a *Agent) ReportTurn(since time.Time, response string) {
	a.deliverTurnReport(bus.Event{Kind: "api.chat", AgentID: a.def.ID}, since, response, nil)
}

// turnReport is what the operator is told after a turn: the event, if it was
// urgent, with what was done about it; and what was sent as them. Empty when
// there is nothing the policy sends.
func (a *Agent) turnReport(evt bus.Event, since time.Time, response string, older map[string]bool) string {
	return a.reportFor(evt, since, response, urgentHeader, older)
}

// urgentHeader opens the report of an urgent event's turn.
const urgentHeader = "⚠️ Urgent — "

// reportFor is turnReport with the words that open an urgent event's line:
// the page itself, or a follow-up to one already sent.
func (a *Agent) reportFor(evt bus.Event, since time.Time, response, header string, older map[string]bool) string {
	return a.reportOf(turnInput{older: older}, evt, since, response, header)
}

// reportOf is reportFor for a turn, which reports only what is its own.
func (a *Agent) reportOf(in turnInput, evt bus.Event, since time.Time, response, header string) string {
	// The operator's own conversation reports itself: they are in it.
	if evt.Kind == bus.EventCommsMessage && a.FromOperator(evt) {
		return ""
	}
	p := a.operatingPolicy()
	var sent []string
	var unread bool
	if p.ToWhatsApp(policy.Sent) {
		recorded, dests, err := a.listSentBy(in, since)
		unread = errors.Is(err, errSentUnread)
		sent = append(recorded, newDeclarations(declaredSends(response), dests)...)
	}
	var b strings.Builder
	var page *unsentPage
	if p.ToWhatsApp(policy.Urgent) {
		var now bool
		now, page = a.pagesNow(evt, response, header, len(sent) > 0)
		if now {
			b.WriteString(header + eventHeadline(evt) + "\n")
			if done := strings.TrimSpace(withoutSentLines(response)); done != "" {
				b.WriteString(truncateStr(done, 700) + "\n")
			}
		}
	}
	defer func() {
		if page != nil {
			a.expectPage(strings.TrimSpace(b.String()), *page)
		}
	}()
	// What was sent as the operator is reported at once, whatever the hour:
	// it is their voice, and they hear about it when it is used.
	if p.ToWhatsApp(policy.Sent) {
		if len(sent) > 0 {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("Sent as you:\n")
			for _, s := range sent {
				b.WriteString("• " + s + "\n")
			}
		}
	}
	if unread && !in.idle {
		b.WriteString("\n" + sentUnreadLine)
	}
	return strings.TrimSpace(b.String())
}

// pagesNow decides whether an event's turn is reported to the operator now.
//
// With an attention engine, the event is routed by its level: a page now, an
// item held for the end of quiet hours or the next digest, or a record. A
// follow-up to a turn whose event already paged (the turn finished late)
// reaches the operator too; one whose event is waiting does not, and the
// digest carries it. A new page is returned, to be confirmed when the report
// carrying it is sent. Without an engine, the fixed rule.
func (a *Agent) pagesNow(evt bus.Event, response, header string, sentAny bool) (bool, *unsentPage) {
	gate := a.attentionEngine()
	if gate == nil || evt.ID == "" {
		return turnIsUrgent(evt, a.operatingPolicy()), nil
	}
	it := attention.ItemFromEvent(evt)
	done := strings.TrimSpace(withoutSentLines(response))
	// Handled when the turn answered for the operator; otherwise it is
	// theirs to look at. Either way its digest line says what was done.
	it.NeedsYou = !sentAny
	it.Title = eventHeadline(evt)
	if done != "" {
		it.Title += " — " + strings.Join(strings.Fields(done), " ")
	}
	it.Body = header + eventHeadline(evt)
	if done != "" {
		it.Body += "\n" + truncateStr(done, 700)
	}
	r := gate.Route(it)
	if r.Duplicate && r.Unconfirmed {
		// Routed to page by a turn that never got to send it (the daemon
		// stopped): this report carries it, and confirms it when sent.
		return true, &unsentPage{item: it, decision: r.Decision, at: time.Now()}
	}
	if r.Duplicate {
		return r.WasPaged, nil
	}
	if !r.Page {
		return false, nil
	}
	return true, &unsentPage{item: it, decision: r.Decision, at: time.Now()}
}

// turnIsUrgent: the source flagged it, or the screener scored it at the
// policy's threshold — and it is news. A source's backlog (what its first look
// at an account found) and anything that happened hours before it arrived are
// context, however urgent they were then: a source's first poll at deploy
// used to page the operator once per urgent item in the last day.
func turnIsUrgent(evt bus.Event, p policy.Policy) bool {
	flagged := false
	if src, ok := sources.FromBusEvent(evt); ok {
		if src.Backlog || !p.Fresh(src.At, time.Now()) {
			return false
		}
		flagged = src.Urgent
	}
	s := screeningOf(evt)
	return p.IsUrgent(flagged, s.Urgency)
}

// Urgent reports what the screen (reflex) or the event's source says of its
// urgency, under the agent's policy.
func (a *Agent) Urgent(evt bus.Event) bool { return turnIsUrgent(evt, a.operatingPolicy()) }

// EventHeadline is eventHeadline for the runtime's notices.
func EventHeadline(evt bus.Event) string { return eventHeadline(evt) }

// eventHeadline names an event in one line.
func eventHeadline(evt bus.Event) string {
	if src, ok := sources.FromBusEvent(evt); ok {
		what := src.Title
		if what == "" {
			what = truncateStr(src.Summary, 120)
		}
		return fmt.Sprintf("%s (%s · %s)", what, src.Source, src.Account)
	}
	for _, k := range []string{"title", "summary", "content", "message"} {
		if s, _ := evt.Payload[k].(string); strings.TrimSpace(s) != "" {
			return truncateStr(strings.TrimSpace(s), 120)
		}
	}
	if route, _ := evt.Payload["route"].(string); route != "" {
		// Not the body's own words: the operator's rules match on this line, and
		// a sender must not page or mute with them (askedIn quotes them).
		return string(evt.Kind) + " " + route
	}
	return string(evt.Kind)
}

// webhookAbout is what a webhook's body says it is about, in a few words: its
// subject, title, task or the like when it is JSON, else its first line.
// Secrets in it are masked, and it has no quotation marks that could end the
// ones it is put in.
func webhookAbout(body any) string {
	raw, _ := body.(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	about := ""
	var obj map[string]any
	if json.Unmarshal([]byte(raw), &obj) == nil {
		about = aboutIn(obj, 2)
	} else if !strings.HasPrefix(raw, "{") && !strings.HasPrefix(raw, "[") {
		for _, line := range strings.Split(raw, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				about = line
				break
			}
		}
	}
	// Made plain first: a character nobody sees must not hide a secret.
	about = strings.Map(func(r rune) rune {
		if r == '"' || unicode.In(r, unicode.Quotation_Mark) {
			return '\''
		}
		return r
	}, safety.Mask(comms.Plain(about)))
	return firstWords(strings.Join(strings.Fields(about), " "), 10)
}

// webhookAboutKeys are the fields a body's subject is looked for in, in order.
var webhookAboutKeys = []string{"subject", "title", "task", "summary", "name", "message", "text", "description"}

// aboutIn finds the first of webhookAboutKeys that holds words, in obj or, up
// to depth levels down, in what it holds.
func aboutIn(obj map[string]any, depth int) string {
	for _, k := range webhookAboutKeys {
		if s, _ := obj[k].(string); strings.TrimSpace(s) != "" {
			return s
		}
	}
	if depth == 0 {
		return ""
	}
	for _, k := range webhookAboutKeys {
		if in, ok := obj[k].(map[string]any); ok {
			if s := aboutIn(in, depth-1); s != "" {
				return s
			}
		}
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if in, ok := obj[k].(map[string]any); ok {
			if s := aboutIn(in, depth-1); s != "" {
				return s
			}
		}
	}
	return ""
}

// sentSince lists what went to other people since the turn began, once each,
// with where each went. Loop and daemon posts are not the agent's, the
// slow-turn ack is not a message, and the operator's own chats are not "other
// people". older is what the record already held when the turn began: its times
// are kept to the second, so the turn's first second may hold others' sends.
func (a *Agent) sentSince(since time.Time, older map[string]bool) (out, dests []string) {
	out, dests, _ = a.listSent(since, older)
	return out, dests
}

// listSent is sentSince for a caller that must know when the record could not
// be read: nothing listed is then not the same as nothing sent.
func (a *Agent) listSent(since time.Time, older map[string]bool) (out, dests []string, err error) {
	return a.listSentBy(turnInput{older: older}, since)
}

// errSentUnread is a list of sends that could not be read at all.
var errSentUnread = errors.New("what was sent could not be read")

// sentUnreadLine stands in a turn's report for the sends nobody could list.
const sentUnreadLine = "I couldn't read what was sent as you just now, so something may have gone out that I haven't listed."

// listSentBy is listSent for a turn: what is shown to be another turn's is left
// to that one (whosesend.go), and an error may come with sends that are good.
func (a *Agent) listSentBy(in turnInput, since time.Time) (out, dests []string, err error) {
	if a.store == nil {
		return nil, nil, nil
	}
	rows, err := store.ReadTwice(func() ([]store.StoredChannelMessage, error) { return a.store.ListOutboundSince(since, 50) })
	if err != nil {
		a.log.Warn("could not list what this turn sent", zap.Error(err))
		return nil, nil, fmt.Errorf("%w: %w", errSentUnread, err)
	}
	rows = slices.DeleteFunc(rows, func(r store.StoredChannelMessage) bool { return in.older[r.ID] || !a.reportable(r) })
	rows, err = a.ownSends(in.batch, since, rows)
	out, dests = a.reportRows(rows)
	if err == nil && len(out) < len(rows) {
		err = errToldBefore
	}
	return out, dests, err
}

// reportable reports whether a send is one a turn tells the operator of.
func (a *Agent) reportable(r store.StoredChannelMessage) bool {
	// A send seen only by its echo cannot be told apart from a workflow's own
	// send in the same minutes, so it is not reported as this turn's: it is
	// recorded so nothing says it twice, not so a turn takes credit for it.
	return agentsSend(r) && !a.IsOperatorChat("", r.ChannelType, r.ChannelID)
}

// agentsSend reports whether a send may be a turn's own, whoever it went to.
func agentsSend(r store.StoredChannelMessage) bool {
	return comms.IsAnswerProducer(r.SenderID) && strings.TrimSpace(r.Content) != ackMessage && r.SenderID != comms.ProducerWacli
}

// reportRows words the rows nobody was told of yet, and marks them as told: the
// caller tells of them.
func (a *Agent) reportRows(rows []store.StoredChannelMessage) (out, dests []string) {
	a.ops.mu.Lock()
	defer a.ops.mu.Unlock()
	if a.ops.reported == nil {
		a.ops.reported = map[string]time.Time{}
	}
	for id, at := range a.ops.reported {
		if time.Since(at) > time.Hour {
			delete(a.ops.reported, id)
		}
	}
	for _, r := range rows {
		if a.ops.reported[r.ID] != (time.Time{}) {
			continue
		}
		a.ops.reported[r.ID] = time.Now()
		to := a.recipientName(r.ChannelID)
		out = append(out, a.sendLine(r))
		// The bare name too: a name a paired phone supplied carries a marker
		// for the model to read (store.DeviceNameMarker); the model writes
		// the name without it, and the dedupe must still see one send.
		dests = append(dests, r.ChannelID, to, strings.TrimSuffix(to, store.DeviceNameMarker))
	}
	return out, dests
}

// sendLine words one send.
func (a *Agent) sendLine(r store.StoredChannelMessage) string {
	label := channelLabel(r.ChannelType)
	// A send recorded with the login it was made as (every acting tool
	// records theirs, tools.SentAs) says which of the operator's accounts
	// spoke.
	if as := strings.TrimSpace(r.SenderName); as != "" {
		label += " as " + as
	}
	return fmt.Sprintf("%s → %s: “%s”", label, a.recipientName(r.ChannelID),
		truncateStr(strings.Join(strings.Fields(r.Content), " "), 90))
}

// olderUnread stands among the ids of sentInSecond, where no message has it, when
// the record could not be read: a send of that second may be older then.
const olderUnread = ""

// sentInSecond is the ids of what is on record as sent in the second at falls
// in, or since: at a turn's start, what is not that turn's. When that could not
// be read it holds olderUnread, and it is never nil: callers add to it.
func (a *Agent) sentInSecond(at time.Time) map[string]bool {
	ids := map[string]bool{}
	if a.store == nil {
		return ids
	}
	rows, err := store.ReadTwice(func() ([]store.StoredChannelMessage, error) { return a.store.ListOutboundSince(at, 200) })
	if err != nil {
		a.log.Warn("could not list what was sent as a turn began", zap.Error(err))
		ids[olderUnread] = true
		return ids
	}
	for _, r := range rows {
		ids[r.ID] = true
	}
	return ids
}

// newDeclarations drops the SENT: lines that name somewhere a recorded send
// already went: the model declaring a send KARMAX saw itself is the same send,
// in other words.
func newDeclarations(declared, dests []string) []string {
	var out []string
	for _, line := range declared {
		lower := strings.ToLower(line)
		seen := false
		for _, d := range dests {
			if d = strings.ToLower(strings.TrimSpace(d)); len(d) >= 4 && strings.Contains(lower, d) {
				seen = true
				break
			}
		}
		if !seen {
			out = append(out, line)
		}
	}
	return out
}

// recipientName is who a chat is, as the operator would say it: a saved
// contact, else the name the chat last arrived under, else its id.
func (a *Agent) recipientName(chatID string) string {
	if digits := normalizeChat(chatID); digits != "" && strings.Trim(digits, "0123456789") == "" {
		if name := a.store.LookupContactName(digits); name != "" {
			return name
		}
	}
	if rows, err := a.store.ListChannelMessages(chatID, 20); err == nil {
		for _, r := range rows {
			if strings.EqualFold(r.Direction, "inbound") && strings.TrimSpace(r.SenderName) != "" {
				return r.SenderName
			}
		}
	}
	return chatID
}

func channelLabel(t string) string {
	if strings.TrimSpace(t) == "" {
		return "message"
	}
	return tools.ServiceName(t)
}

// declaredSends are the SENT: lines the model wrote for sends KARMAX cannot
// see itself.
func declaredSends(response string) []string {
	var out []string
	for _, line := range strings.Split(response, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*• "))
		if len(line) > len(sentLinePrefix) && strings.EqualFold(line[:len(sentLinePrefix)], sentLinePrefix) {
			if s := strings.TrimSpace(line[len(sentLinePrefix):]); s != "" {
				out = append(out, truncateStr(s, 200))
			}
		}
	}
	return out
}

// withoutSentLines is the reply minus its SENT: declarations, which are listed
// separately.
func withoutSentLines(response string) string {
	var keep []string
	for _, line := range strings.Split(response, "\n") {
		l := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*• "))
		if len(l) >= len(sentLinePrefix) && strings.EqualFold(l[:len(sentLinePrefix)], sentLinePrefix) {
			continue
		}
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n")
}

// buildOperatingContext is what the agent needs to act for the operator, beyond
// who they are: the policy it acts under, and the accounts it acts through.
func (a *Agent) buildOperatingContext() string {
	return a.buildPolicyContext() + a.buildAccountsContext()
}

// operatingContextFor is buildOperatingContext for an event's turn, noting the
// account an event from one of the operator's accounts arrived from.
func (a *Agent) operatingContextFor(evt bus.Event) string {
	if src, ok := sources.FromBusEvent(evt); ok {
		a.noteSourceAccount(src, time.Now())
	}
	return a.buildOperatingContext()
}
