package workroute

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/tracker"
	"github.com/MelloB1989/karmax/internal/work"
)

// Event is one arrival with everything routing needs. The embedded part is
// what is stored; the rest is read here and forgotten.
type Event struct {
	work.Event
	// BusID is the event log's id, by which the words are read back.
	BusID string
	// Object: the event is a system's own object (a PR, an alarm, a report from
	// nobody), so it opens its own item and is only ever linked to others.
	Object bool
	// MessageID is the provider's id within the chat; ReplyTo are the ids a
	// quoted or threaded-under message may be stored as.
	MessageID string
	ReplyTo   []string
	// InThread: ReplyTo is the thread the message is in, which is one matter
	// however old it is. Otherwise it quotes a message.
	InThread bool
	// Unverified: nobody vouches for who sent it. Nothing it names, quotes or
	// answers puts it on an item; it is linked at most. named is what it names.
	Unverified bool
	named      []work.Mention
	// comment: what a person wrote on a system's object.
	comment bool
	// alt is what Policy.ChatText reads instead, when the text field of a chat
	// event is empty. quote is what a reply quotes, when the channel says it.
	alt   altWords
	quote quoteOf
	// noWords: read with Policy.ChatText, the message has no words at all.
	noWords bool

	Text, From, Where string
}

// Chat is the arrival's room, "" when it came from none.
func (e Event) Chat() string {
	if len(e.Arrival.Chats) == 0 {
		return ""
	}
	return e.Arrival.Chats[0]
}

// FromBus reads a bus event as something to route, or says why it is not.
//
// Refs are facts: they join without a model being asked. So only a system's
// own identifier for one piece of work becomes one. Not a chat, which holds
// many; not a series of meetings; not a sender repeating a text; and not
// "name#12" in a sentence, which may be a seat.
func FromBus(evt bus.Event) (Event, Skip) {
	var ev Event
	skip := Own
	switch _, custom := evt.Payload["_webhook"].(string); {
	case evt.Kind == bus.EventCommsMessage && !custom:
		ev, skip = fromChat(evt)
	case evt.Kind == tracker.EventKind && !custom:
		ev, skip = fromTracker(evt)
	case custom:
		if _, copied := evt.Payload["event_kind"].(string); !copied || evt.Kind != bus.EventUserDefined {
			slug, _ := evt.Payload["_webhook"].(string)
			ev, skip = fromHook(evt, slug, evt.Payload)
		}
	default:
		if src, is := sources.FromBusEvent(evt); is && evt.Kind == bus.EventWebhookFired {
			ev, skip = fromAccount(evt, src)
			break
		}
		// A configured route may publish under any kind, so its shape tells.
		route, isRoute := evt.Payload["route"].(string)
		if raw, isBody := evt.Payload["body"].(string); isRoute && isBody && evt.Payload["webhook_id"] != nil || evt.Kind == bus.EventWebhookFired {
			var body map[string]any
			if json.Unmarshal([]byte(raw), &body) != nil {
				return Event{}, SkipNotJSON
			}
			ev, skip = fromHook(evt, route, body)
		}
	}
	if skip != "" {
		return Event{}, skip
	}
	ev.BusID = evt.ID
	if ev.ID == "" {
		ev.ID = evt.ID
	}
	ev.ID = fitID(ev.ID)
	if ev.At.IsZero() {
		ev.At = evt.Timestamp
	}
	ev.Arrival.ObjectIsEvent = ev.Object
	if !ev.Object {
		ev.Mentions = mentioned(ev.Text)
	}
	if ev.Unverified {
		ev.named = ev.Mentions
		for _, ref := range ev.Refs {
			if ev.Object {
				ev.named = append(ev.named, work.Mention{Ref: ref})
			}
		}
		// Whose repository it names is only its word, too.
		ev.Mentions, ev.Refs, ev.Arrival.Owners = nil, nil, nil
	}
	ev.Quiet = ev.personal()
	return ev, ""
}

func fromChat(evt bus.Event) (Event, Skip) {
	in, ok := comms.InboundFromEvent(evt)
	if !ok || !in.Conversation.Valid() {
		return Event{}, SkipNoChat
	}
	str := func(k string) string { s, _ := evt.Payload[k].(string); return strings.TrimSpace(s) }
	from := first(in.From.Handle, in.From.ID)
	name := first(str("chat_name"), from)
	ev := Event{Unverified: !in.From.Verified, MessageID: in.ID, Text: in.Text, From: from, Where: in.Channel + " " + string(in.Audience) + " chat " + name}
	ev.Event = work.Event{
		ID: evt.ID, At: in.At, What: in.Channel + " message", Title: chatTitle(in.Channel, name, from),
		Audience: in.Conversation.Key(),
		Arrival: work.Arrival{Chats: []string{work.ChatKey(in.Conversation.Key())},
			Accounts: keys(work.AccountKey(in.Channel, in.Account))},
	}
	if mine, _ := evt.Payload["sender_is_operator"].(bool); mine && in.Audience == comms.AudienceDM {
		ev.Audience = work.AudienceOperator
	}
	if to := first(str("reply_to_id"), in.Thread); to != "" {
		ev.ReplyTo = []string{to}
		// A bridge's bare id, when messages are stored under a longer one.
		if bare := str("wacli_message_id"); bare != "" && strings.HasSuffix(in.ID, bare) {
			ev.ReplyTo = append(ev.ReplyTo, strings.TrimSuffix(in.ID, bare)+to)
		}
	}
	// In a direct chat a thread is only how the channel files its messages.
	if in.InThread && in.Thread != "" && in.Audience != comms.AudienceDM {
		ev.InThread = true
		if len(ev.ReplyTo) == 0 {
			ev.ReplyTo = []string{in.Thread}
		}
		ev.Refs = []work.Ref{{Kind: work.RefThread, Key: in.Conversation.Key() + "/" + in.Thread}}
	}
	return ev, ""
}

func fromAccount(evt bus.Event, src sources.Event) (Event, Skip) {
	if src.Backlog {
		return Event{}, SkipBacklog
	}
	str := func(names ...string) string {
		for _, n := range names {
			switch v := src.Data[n].(type) {
			case string:
				if v = strings.TrimSpace(v); v != "" {
					return v
				}
			case float64:
				return strconv.FormatFloat(v, 'f', -1, 64)
			}
		}
		return ""
	}
	conv, hasConv := bus.ConversationOf(evt)
	ev := Event{MessageID: str("ts", "message"), From: first(str("user_name", "sender_name", "from", "comment_author", "author", "organizer"), conv.Person),
		Where: src.Source + " (" + src.Account + ")"}
	ev.Event = work.Event{At: src.At, What: strings.TrimSpace(src.Source + " " + src.Type), Title: src.Title,
		Audience: work.AudienceOperator, Arrival: work.Arrival{Accounts: keys(work.AccountKey(src.Source, src.Account))}}
	if src.Key != "" {
		ev.ID = "src:" + src.Source + ":" + src.Account + ":" + src.Key
	}
	switch {
	case src.Critical:
		ev.Severity = "critical"
	case src.Urgent:
		ev.Severity = "urgent"
	}
	ev.Text = strings.TrimSpace(src.Title + "\n" + src.Summary)

	ev.comment = str("comment_author") != ""

	number, _ := strconv.Atoi(str("number"))
	repo := str("repo")
	switch {
	case repo != "":
		ev.Object = true
		ev.Arrival.Owners = keys(repoOwner(src.URL, repo))
		if number > 0 {
			ev.Refs = []work.Ref{prRef(src.URL, repo, number)}
		} else if hasConv {
			ev.Refs = []work.Ref{{Kind: work.RefThread, Key: conv.Key()}}
		}
		if s := str("subject_title"); s != "" {
			ev.Title = s + " (" + repo + ")"
			if number > 0 {
				ev.Title = fmt.Sprintf("%s (%s#%d)", s, repo, number)
			}
		}
		if s := str("state"); s == "merged" || s == "closed" {
			ev.Outcome = s
		}
	case src.Condition != "":
		ev.Object, ev.Kind = true, work.KindAlarm
		ev.Refs = []work.Ref{{Kind: work.RefAlarm, Key: src.Condition}}
		ev.Arrival.Owners = keys(work.OwnerKey(src.Source, str("account_id")))
		if src.Clears {
			ev.Outcome = "cleared"
		}
	case str("event_id") != "":
		// The occurrence. A series would make every week's meeting one item.
		id := str("event_id")
		if str("recurring_id") == id {
			id += "@" + str("start")
		}
		ev.Refs = []work.Ref{{Kind: work.RefEvent, Key: src.Source + "/" + id}}
	case !hasConv:
		ev.Object = true
	default:
		ev.Audience = conv.Key()
		room := conv
		thread := str("thread_ts", "thread", "thread_id")
		if in := str("channel", "space"); in != "" {
			room.ID = strings.ToLower(src.Account) + "/" + in
		}
		if thread != "" && strings.Contains(strings.ToLower(conv.ID), strings.ToLower(thread)) {
			ev.Refs = []work.Ref{{Kind: work.RefThread, Key: conv.Key()}}
		} else if thread != "" && thread != ev.MessageID {
			ev.ReplyTo = []string{thread}
		}
		ev.Arrival.Chats = []string{work.ChatKey(room.Key())}
		name := first(str("channel_name", "space_name"), ev.From)
		ev.quote = quoteOf{id: str("quoted_message"), text: str("quoted_text"), author: str("quoted_author")}
		if _, said := src.Data["text"]; said && str("text") == "" {
			ev.alt = chatWords(src.Summary, src.Data, str)
			ev.alt.title, ev.alt.where = chatTitle(src.Source, name, ev.From), src.Source+" chat "+name
		}
		if text := str("text"); text != "" {
			// A chat source's title quotes the message, so it is not used.
			ev.Text, ev.Title = text, chatTitle(src.Source, name, ev.From)
			ev.Where = src.Source + " chat " + name
		} else if s := str("email_subject"); s != "" {
			ev.Title = "Mail: " + s
		}
	}
	return ev, ""
}

func fromTracker(evt bus.Event) (Event, Skip) {
	str := func(k string) string { s, _ := evt.Payload[k].(string); return strings.TrimSpace(s) }
	source, ref, project := str("source"), str("ref"), str("project")
	if source == "" || ref == "" {
		return Event{}, SkipNoRef
	}
	ev := Event{Object: true, comment: str("kind") == "comment", From: str("actor"), Where: source + " " + project,
		Text: strings.TrimSpace(str("title") + "\n" + first(str("body"), str("summary")))}
	ev.Event = work.Event{At: evt.Timestamp, What: strings.TrimSpace(source + " " + str("kind") + " " + str("action")),
		Title: strings.TrimSpace(str("title") + " (" + project + ref + ")"), Audience: work.AudienceOperator}
	if at, told := evt.Payload[tracker.PayloadStateAt]; told { // only with KARMAX_MEMORY_LIVE
		ev.Said = &work.Said{State: str(tracker.PayloadState), Checked: evt.Payload[bus.PayloadSenderVerified] == true}
		switch at := at.(type) { // a number read back from the log is a float
		case int64:
			ev.Said.At = at
		case float64:
			ev.Said.At = int64(at)
		}
	}
	if n, err := strconv.Atoi(strings.TrimPrefix(ref, "#")); err == nil && strings.Contains(project, "/") {
		ev.Refs = []work.Ref{prRef(str("url"), project, n)}
		ev.Arrival.Owners = keys(repoOwner(str("url"), project))
	} else {
		ev.Title = strings.TrimSpace(str("title") + " (" + ref + ")")
		ev.Refs = []work.Ref{{Kind: work.RefTask, Key: strings.ToLower(source) + "/" + ref}}
		ev.Arrival.Owners = keys(work.OwnerKey(source, first(project, source)))
	}
	return ev, ""
}

// subjects are what systems call one piece of work. A body that has an id
// under one of these names is news of that piece; "id" alone is not enough,
// because it may be the delivery's, a person's or an account's.
var subjects = []string{"task", "ticket", "issue", "incident", "pull_request", "merge_request"}

// subjectOf finds the piece of work a webhook's body is about: by its name
// ("task": "t1", "ticket_id": 7, "incident": {"id": "x"}), at the top or under
// "data". A project the body names is part of the id, since two projects both
// have a number 7. A sentence is not an id.
func subjectOf(body map[string]any) (noun, id, address string) {
	inner, _ := body["data"].(map[string]any)
	for _, m := range []map[string]any{body, inner} {
		for _, noun := range subjects {
			for _, v := range []any{m[noun], m[noun+"_id"], m[noun+"Id"], m[noun+"_key"]} {
				address := ""
				if o, ok := v.(map[string]any); ok {
					address = first(scalar(o["html_url"]), scalar(o["url"]))
					v = first(scalar(o["key"]), scalar(o["number"]), scalar(o["id"]))
				}
				id := scalar(v)
				if id == "" || len(id) > 200 || strings.ContainsAny(id, " \t\r\n") {
					continue
				}
				for _, p := range []any{m["repository"], m["repo"], m["project"]} {
					if o, ok := p.(map[string]any); ok {
						p = first(scalar(o["full_name"]), scalar(o["key"]), scalar(o["name"]), scalar(o["id"]))
					}
					if in := scalar(p); in != "" {
						return noun, in + "#" + id, address
					}
				}
				return noun, id, address
			}
		}
	}
	return "", "", ""
}

func scalar(v any) string {
	switch v := v.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

// fromHook is a webhook of no known source: news of the pull request whose
// address it gives, or of the piece of work it names. One that names none is
// not routed; a guess would put strangers' deliveries on one item.
func fromHook(evt bus.Event, route string, body map[string]any) (Event, Skip) {
	str := func(names ...string) string {
		for _, n := range names {
			if s, _ := body[n].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	if route == "" {
		return Event{}, SkipNoSubject
	}
	noun, id, address := subjectOf(body)
	ev := Event{Object: true, Text: str("text", "message", "summary", "description", "title"), Where: "webhook " + route}
	ev.Event = work.Event{At: evt.Timestamp, Audience: work.AudienceOperator, Arrival: work.Arrival{Accounts: keys(work.AccountKey("webhook", route))}}
	if m := reObjectURL.FindStringSubmatch(first(address, str("html_url", "url", "link"))); m != nil {
		n, _ := strconv.Atoi(m[4])
		repo := m[2] + "/" + m[3]
		ev.Refs = []work.Ref{prRef(m[0], repo, n)}
		ev.Arrival.Owners = keys(repoOwner(m[0], repo))
		noun, id = "pull request", fmt.Sprintf("%s#%d", repo, n)
	} else if noun == "" {
		return Event{}, SkipNoSubject
	} else {
		ev.Refs = []work.Ref{{Kind: work.RefTask, Key: route + "/" + noun + "/" + id}}
	}
	ev.Unverified = evt.Payload[bus.PayloadSenderVerified] != true
	noun = strings.ReplaceAll(noun, "_", " ")
	ev.What = strings.TrimSpace(noun + " " + str("event", "action", "type", "status"))
	ev.Title = strings.ToUpper(noun[:1]) + noun[1:] + " " + id
	return ev, ""
}

// reObjectURL is the address of a pull request or issue: a system's own
// identifier, wherever it is written.
var reObjectURL = regexp.MustCompile(`https?://([\w.-]+)/([\w.-]+)/([\w.-]+)/(?:pull|pulls|issues)/(\d+)`)

func mentioned(text string) []work.Mention {
	var out []work.Mention
	seen := map[work.Ref]bool{}
	for _, m := range reObjectURL.FindAllStringSubmatch(text, 20) {
		n, err := strconv.Atoi(m[4])
		ref := prRef(m[0], m[2]+"/"+m[3], n)
		if err != nil || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, work.Mention{Ref: ref, Owners: keys(repoOwner(m[0], m[2]+"/"))})
	}
	return out
}

const github = "github.com"

// repoHost is where a repository is, by an address on it.
func repoHost(address string) string {
	if u, err := url.Parse(address); err == nil && u.Hostname() != "" {
		return strings.TrimPrefix(strings.TrimPrefix(strings.ToLower(u.Hostname()), "api."), "www.")
	}
	return github
}

func repoOwner(address, repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return work.OwnerKey(repoHost(address), owner)
}

// prRef names a pull request or issue. acme/web#7 on another host is another
// one, so the host is part of its name; without a host it is GitHub's.
func prRef(address, repo string, number int) work.Ref {
	if h := repoHost(address); h != github {
		repo = h + "/" + repo
	}
	return work.PRRef(repo, number)
}

func chatTitle(channel, name, from string) string {
	if from == "" || from == name {
		return channel + ": " + name
	}
	return channel + ": " + from + " in " + name
}

func keys(k string) []string {
	if k == "" {
		return nil
	}
	return []string{k}
}

func first(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// fitID keeps an id under the record's limit without two ids meeting.
func fitID(id string) string {
	if len(id) <= 190 {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return strings.ToValidUTF8(id[:120], "") + "~" + hex.EncodeToString(sum[:16])
}
