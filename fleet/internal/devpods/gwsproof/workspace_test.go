package gwsproof

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
)

const auth = "https://www.googleapis.com/auth/"

// googleScopes is the contract's table, key to scopes, as the made-up tokens
// carry it. fleet/ext/devpods will hold the one the code uses; this copy is
// what the proof was run with.
var googleScopes = map[string][]string{
	"drive":    {auth + "drive.readonly"},
	"calendar": {auth + "calendar.events.readonly", auth + "calendar.calendarlist.readonly"},
	"chat":     {auth + "chat.messages.readonly", auth + "chat.spaces.readonly", auth + "chat.memberships.readonly"},
	"mail":     {auth + "gmail.messages.readonly"},
}

// The made-up tokens of the wider contract: drive always, and each other
// key alone, and all four. goodToken is drive alone.
const (
	calToken  = "ya29.made-up-token-drive-calendar-0123456789abcdef"
	chatToken = "ya29.made-up-token-drive-chat-0123456789abcdef"
	mailToken = "ya29.made-up-token-drive-mail-0123456789abcdef"
	allToken  = "ya29.made-up-token-drive-calendar-chat-mail-0123456789"
	// offToken has drive and mail, from a login whose project has not
	// switched the Gmail API on.
	offToken = "ya29.made-up-token-gmail-api-off-0123456789abcdef"
)

// apiOff names, for a token, the API its project has not switched on.
var apiOff = map[string]string{offToken: "gmail_v1"}

// tokens is what each token opens; a token not in it is old or wrong.
var tokens = map[string]map[string]bool{
	goodToken: granted,
	calToken:  grant("calendar"),
	chatToken: grant("chat"),
	mailToken: grant("mail"),
	allToken:  grant("calendar", "chat", "mail"),
	offToken:  grant("mail"),
}

// tokenNames are the columns of the scope table, in order.
var tokenNames = []struct{ name, token string }{
	{"drive", goodToken}, {"drive+calendar", calToken}, {"drive+chat", chatToken},
	{"drive+mail", mailToken}, {"all four", allToken},
}

func grant(keys ...string) map[string]bool {
	g := map[string]bool{}
	for s := range granted {
		g[s] = true
	}
	for _, k := range keys {
		for _, s := range googleScopes[k] {
			g[s] = true
		}
	}
	return g
}

// day0 is the start of today (UTC): the made-up messages and events are
// placed around it, so the helpers that look at "now" find them.
var day0 = time.Now().UTC().Truncate(24 * time.Hour)

func at(days int, hour int) time.Time {
	return day0.AddDate(0, 0, days).Add(time.Duration(hour) * time.Hour)
}

func rfc(t time.Time) string { return t.Format(time.RFC3339) }

func b64(s string) string { return base64.URLEncoding.EncodeToString([]byte(s)) }

// Made-up mail. Two messages in one thread; the first has a PDF attached.
const (
	me        = "ram@example.com"
	owner     = "owner@example.com"
	mailA     = "18c0a1b2c3d4e5f6"
	mailB     = "18c0a1b2c3d4e5f7"
	threadA   = mailA // a thread is named after its first message
	attID     = "ANGjdJ_made-up-attachment-id-0123456789"
	mailText  = "Please read the plan before Friday.\n"
	mailHTML  = "<p>Please read the plan before Friday.</p>"
	replyText = "Will do.\n"
	attBytes  = "%PDF-1.4 made-up plan\n"
	msgIDA    = "<plan-1@example.com>"
)

func mailHeaders(id string) [][2]string {
	if id == mailA {
		return [][2]string{{"From", "Plan Owner <" + owner + ">"}, {"To", me}, {"Subject", "Widget plan"},
			{"Date", at(-1, 9).Format(time.RFC1123Z)}, {"Message-ID", msgIDA}}
	}
	return [][2]string{{"From", me}, {"To", owner}, {"Subject", "Re: Widget plan"},
		{"Date", at(-1, 10).Format(time.RFC1123Z)}, {"Message-ID", "<plan-2@example.com>"}, {"In-Reply-To", msgIDA}}
}

func mailJSON(id, format string, only []string) map[string]any {
	m := map[string]any{"id": id, "threadId": threadA, "labelIds": []string{"INBOX"}, "snippet": strings.TrimSpace(replyText),
		"internalDate": fmt.Sprint(at(-1, 10).UnixMilli()), "sizeEstimate": 900}
	if id == mailA {
		m["labelIds"] = []string{"INBOX", "UNREAD"}
		m["snippet"] = strings.TrimSpace(mailText)
		m["internalDate"] = fmt.Sprint(at(-1, 9).UnixMilli())
	}
	var hs []any
	var raw strings.Builder
	for _, h := range mailHeaders(id) {
		fmt.Fprintf(&raw, "%s: %s\r\n", h[0], h[1])
		if len(only) == 0 || contains(only, h[0]) {
			hs = append(hs, map[string]any{"name": h[0], "value": h[1]})
		}
	}
	switch format {
	case "minimal":
		return m
	case "raw":
		body := replyText
		if id == mailA {
			body = mailText
		}
		m["raw"] = b64(raw.String() + "\r\n" + body)
		return m
	case "metadata":
		m["payload"] = map[string]any{"mimeType": "multipart/mixed", "headers": hs}
		return m
	}
	if id == mailB {
		m["payload"] = map[string]any{"partId": "", "mimeType": "text/plain", "headers": hs,
			"body": map[string]any{"size": len(replyText), "data": b64(replyText)}}
		return m
	}
	m["payload"] = map[string]any{"partId": "", "mimeType": "multipart/mixed", "headers": hs, "body": map[string]any{"size": 0},
		"parts": []any{
			map[string]any{"partId": "0", "mimeType": "multipart/alternative", "body": map[string]any{"size": 0}, "parts": []any{
				map[string]any{"partId": "0.0", "mimeType": "text/plain", "headers": []any{map[string]any{"name": "Content-Type", "value": "text/plain; charset=UTF-8"}},
					"body": map[string]any{"size": len(mailText), "data": b64(mailText)}},
				map[string]any{"partId": "0.1", "mimeType": "text/html", "headers": []any{map[string]any{"name": "Content-Type", "value": "text/html; charset=UTF-8"}},
					"body": map[string]any{"size": len(mailHTML), "data": b64(mailHTML)}},
			}},
			map[string]any{"partId": "1", "mimeType": "application/pdf", "filename": "plan.pdf",
				"headers": []any{map[string]any{"name": "Content-Disposition", "value": `attachment; filename="plan.pdf"`}},
				"body":    map[string]any{"attachmentId": attID, "size": len(attBytes)}},
		}}
	return m
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Made-up events on the primary calendar: a review tomorrow with a Meet
// link, and today's instance of a daily stand-up.
const (
	evReview  = "evt0review0widget0001"
	evStandup = "evt0standup0daily0002"
)

var standupInstance = evStandup + "_" + at(0, 9).Format("20060102T150405Z")

// eid is what an event's link carries: the event id and the calendar's
// address, base64 without padding.
func eid(eventID, calendar string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(eventID + " " + calendar))
}

func events() []map[string]any {
	ev := func(id, summary string, start time.Time, extra map[string]any) map[string]any {
		e := map[string]any{"kind": "calendar#event", "id": id, "status": "confirmed", "summary": summary,
			"htmlLink":  "https://www.google.com/calendar/event?eid=" + eid(id, me),
			"start":     map[string]any{"dateTime": rfc(start), "timeZone": "UTC"},
			"end":       map[string]any{"dateTime": rfc(start.Add(time.Hour)), "timeZone": "UTC"},
			"organizer": map[string]any{"email": owner, "displayName": "Plan Owner"},
			"creator":   map[string]any{"email": owner}}
		for k, v := range extra {
			e[k] = v
		}
		return e
	}
	return []map[string]any{
		ev(standupInstance, "Daily stand-up", at(0, 9), map[string]any{"recurringEventId": evStandup,
			"originalStartTime": map[string]any{"dateTime": rfc(at(0, 9))}}),
		ev(evReview, "Widget review", at(1, 10), map[string]any{
			"description": "Agenda: the plan.",
			"attendees": []any{
				map[string]any{"email": owner, "displayName": "Plan Owner", "organizer": true, "responseStatus": "accepted"},
				map[string]any{"email": me, "self": true, "responseStatus": "needsAction"},
			},
			"hangoutLink": "https://meet.google.com/abc-defg-hij",
			"conferenceData": map[string]any{"conferenceId": "abc-defg-hij", "entryPoints": []any{
				map[string]any{"entryPointType": "video", "uri": "https://meet.google.com/abc-defg-hij", "label": "meet.google.com/abc-defg-hij"}}},
		}),
	}
}

// Made-up Chat: one space with a thread of two messages (the first with a
// file) and an older one, and a direct message. Senders come as
// users/<number> and nothing more, as Chat gives them to a person's token.
const (
	space     = "spaces/AAAAwidget1"
	dmSpace   = "spaces/AAAAdirect2"
	thread1   = space + "/threads/thr1AbCdEf"
	chatMsg1  = space + "/messages/msg1AbCdEf"
	chatMsg2  = space + "/messages/msg2AbCdEf"
	chatOld   = space + "/messages/msg0OldOne"
	sender    = "users/112233445566778899000"
	dataRef   = "ATTdataRef-made-up-0123456789"
	chatBytes = "%PDF-1.4 made-up chat file\n"
)

func chatMessages() []map[string]any {
	msg := func(name, text string, t time.Time, thread string, extra map[string]any) map[string]any {
		m := map[string]any{"name": name, "sender": map[string]any{"name": sender, "type": "HUMAN"},
			"createTime": rfc(t), "text": text, "formattedText": text,
			"thread": map[string]any{"name": thread}, "space": map[string]any{"name": space}, "argumentText": text}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	return []map[string]any{
		msg(chatOld, "Old news.", at(-30, 8), space+"/threads/thr0OldOne", nil),
		msg(chatMsg1, "Here is the plan.", at(-1, 8), thread1, map[string]any{"attachment": []any{map[string]any{
			"name": chatMsg1 + "/attachments/att1", "contentName": "plan.pdf", "contentType": "application/pdf",
			"attachmentDataRef": map[string]any{"resourceName": dataRef}, "source": "UPLOADED_CONTENT"}}}),
		msg(chatMsg2, "Thanks, reading it now.", at(-1, 9), thread1, map[string]any{"threadReply": true}),
	}
}

var (
	createdAfter = regexp.MustCompile(`createTime\s*>\s*"([^"]+)"`)
	inThread     = regexp.MustCompile(`thread\.name\s*=\s*"?([^"\s]+)"?`)
)

// answerWorkspace serves the read methods of Gmail, Calendar and Chat that
// the proof uses. It reports whether it knew the method.
func (f *fake) answerWorkspace(id string, args []string, w http.ResponseWriter, r *http.Request) bool {
	q := r.URL.Query()
	switch id {
	case "gmail.users.messages.list":
		var ms []any
		for _, m := range []string{mailB, mailA} {
			// Enough of Gmail's search to tell the commands apart.
			if strings.Contains(q.Get("q"), "is:unread") && m != mailA {
				continue
			}
			if strings.Contains(q.Get("q"), "rfc822msgid:") && !strings.Contains(q.Get("q"), "rfc822msgid:"+mailHeaders(m)[4][1]) {
				continue
			}
			ms = append(ms, map[string]any{"id": m, "threadId": threadA})
		}
		writeJSON(w, 200, map[string]any{"messages": ms, "resultSizeEstimate": len(ms)})
	case "gmail.users.messages.get":
		if args[1] != mailA && args[1] != mailB {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			break
		}
		writeJSON(w, 200, mailJSON(args[1], q.Get("format"), q["metadataHeaders"]))
	case "gmail.users.threads.get":
		if args[1] != threadA {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			break
		}
		writeJSON(w, 200, map[string]any{"id": threadA, "messages": []any{
			mailJSON(mailA, q.Get("format"), q["metadataHeaders"]), mailJSON(mailB, q.Get("format"), q["metadataHeaders"])}})
	case "gmail.users.messages.attachments.get":
		if args[1] != mailA || args[2] != attID {
			apiError(w, 404, "NOT_FOUND", "notFound", "Requested entity was not found.")
			break
		}
		writeJSON(w, 200, map[string]any{"attachmentId": attID, "size": len(attBytes), "data": b64(attBytes)})

	case "calendar.events.list":
		if args[0] != "primary" && args[0] != me && args[0] != owner {
			apiError(w, 404, "NOT_FOUND", "notFound", "Not Found")
			break
		}
		// As at Google: ordering by start time needs single events.
		if q.Get("orderBy") == "startTime" && q.Get("singleEvents") != "true" {
			apiError(w, 400, "INVALID_ARGUMENT", "badRequest", "The requested ordering is not available for the particular query.")
			break
		}
		from, _ := time.Parse(time.RFC3339, q.Get("timeMin"))
		to, err := time.Parse(time.RFC3339, q.Get("timeMax"))
		if err != nil {
			to = day0.AddDate(1, 0, 0)
		}
		var items []any
		for _, e := range events() {
			s, _ := time.Parse(time.RFC3339, e["start"].(map[string]any)["dateTime"].(string))
			if s.Before(to) && s.Add(time.Hour).After(from) {
				items = append(items, e)
			}
		}
		writeJSON(w, 200, map[string]any{"kind": "calendar#events", "summary": me, "timeZone": "UTC", "items": items})
	case "calendar.events.get":
		for _, e := range events() {
			if (args[0] == "primary" || args[0] == me) && e["id"] == args[1] {
				writeJSON(w, 200, e)
				return true
			}
		}
		apiError(w, 404, "NOT_FOUND", "notFound", "Not Found")
	case "calendar.calendarList.list":
		writeJSON(w, 200, map[string]any{"items": []any{map[string]any{"id": me, "summary": me, "primary": true, "accessRole": "owner", "timeZone": "UTC"}}})

	case "chat.spaces.list":
		writeJSON(w, 200, map[string]any{"spaces": []any{
			map[string]any{"name": space, "displayName": "Widget team", "spaceType": "SPACE"},
			map[string]any{"name": dmSpace, "spaceType": "DIRECT_MESSAGE", "singleUserBotDm": false},
		}})
	case "chat.spaces.members.list":
		writeJSON(w, 200, map[string]any{"memberships": []any{
			map[string]any{"name": args[0] + "/members/112233445566778899000", "state": "JOINED", "role": "ROLE_MEMBER",
				"member": map[string]any{"name": sender, "displayName": "Plan Owner", "type": "HUMAN"}},
			map[string]any{"name": args[0] + "/members/998877665544332211000", "state": "JOINED", "role": "ROLE_MANAGER",
				"member": map[string]any{"name": "users/998877665544332211000", "displayName": "Ram Example", "type": "HUMAN"}},
		}})
	case "chat.spaces.members.get":
		if args[0] != space+"/members/112233445566778899000" {
			apiError(w, 404, "NOT_FOUND", "notFound", "Membership not found.")
			break
		}
		writeJSON(w, 200, map[string]any{"name": args[0], "state": "JOINED", "role": "ROLE_MEMBER",
			"member": map[string]any{"name": sender, "displayName": "Plan Owner", "type": "HUMAN"}})
	case "chat.spaces.get":
		writeJSON(w, 200, map[string]any{"name": args[0], "displayName": "Widget team", "spaceType": "SPACE"})
	case "chat.spaces.messages.list":
		if args[0] != space {
			writeJSON(w, 200, map[string]any{})
			break
		}
		filter := q.Get("filter")
		var ms []map[string]any
		for _, m := range chatMessages() {
			if c := createdAfter.FindStringSubmatch(filter); c != nil {
				after, err := time.Parse(time.RFC3339, c[1])
				if err != nil {
					apiError(w, 400, "INVALID_ARGUMENT", "badRequest", "Invalid filter: "+filter)
					return true
				}
				if ct, _ := time.Parse(time.RFC3339, m["createTime"].(string)); !ct.After(after) {
					continue
				}
			}
			if c := inThread.FindStringSubmatch(filter); c != nil && m["thread"].(map[string]any)["name"] != c[1] {
				continue
			}
			ms = append(ms, m)
		}
		if q.Get("orderBy") == "createTime desc" {
			sort.Slice(ms, func(i, j int) bool { return ms[i]["createTime"].(string) > ms[j]["createTime"].(string) })
		}
		out := map[string]any{"messages": ms}
		var n int
		if fmt.Sscan(q.Get("pageSize"), &n); n > 0 && len(ms) > n {
			out["messages"], out["nextPageToken"] = ms[:n], "page-2-made-up"
		}
		writeJSON(w, 200, out)
	case "chat.spaces.messages.get":
		for _, m := range chatMessages() {
			if m["name"] == args[0] {
				writeJSON(w, 200, m)
				return true
			}
		}
		apiError(w, 404, "NOT_FOUND", "notFound", "Message not found.")
	case "chat.media.download":
		if args[0] != dataRef {
			apiError(w, 404, "NOT_FOUND", "notFound", "Not found.")
			break
		}
		w.Header().Set("Content-Type", "application/pdf")
		fmt.Fprint(w, chatBytes)
	default:
		return false
	}
	return true
}
