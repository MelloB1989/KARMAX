package gwsproof

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// since is a week before today, as a chat would write it into a filter.
var since = rfc(day0.AddDate(0, 0, -7))

// readSteps are the commands a chat's instructions name, word for word, run
// with the token that opens all four. reach is every request they made.
func readSteps() []wstep {
	dayMin, dayMax := rfc(at(0, 0)), rfc(at(1, 0))
	weekMax := rfc(at(7, 0))
	return []wstep{
		// Chat.
		{what: "Chat: the spaces", args: cmd(`{"pageSize":100}`, "chat", "spaces", "list"),
			reach: []string{"chat.spaces.list 200"}, out: `"displayName": "Widget team"`},
		{what: "Chat: a space's messages of the last 7 days, newest first",
			args:  cmd(`{"parent":"`+space+`","filter":"createTime > \"`+since+`\"","orderBy":"createTime desc","pageSize":50}`, "chat", "spaces", "messages", "list"),
			reach: []string{"chat.spaces.messages.list 200"}, out: `"text": "Thanks, reading it now."`, not: "Old news."},
		{what: "Chat: a page gives nextPageToken; the next call adds \"pageToken\" with it and the same other params",
			args:  cmd(`{"parent":"`+space+`","pageSize":1}`, "chat", "spaces", "messages", "list"),
			reach: []string{"chat.spaces.messages.list 200"}, out: `"nextPageToken": "page-2-made-up"`},
		{what: "Chat: every page at once (NDJSON, one line per page)",
			args:  append(cmd(`{"parent":"`+space+`","filter":"createTime > \"`+since+`\""}`, "chat", "spaces", "messages", "list"), "--page-all", "--page-limit", "5"),
			reach: []string{"chat.spaces.messages.list 200"}, out: `"messages"`},
		{what: "Chat: one message by its link (chat.google.com/room/AAAAwidget1/thr1AbCdEf/msg1AbCdEf → spaces/AAAAwidget1/messages/msg1AbCdEf)",
			args:  cmd(`{"name":"`+chatMsg1+`"}`, "chat", "spaces", "messages", "get"),
			reach: []string{"chat.spaces.messages.get 200"}, out: `"resourceName": "` + dataRef + `"`},
		{what: "Chat: a thread (thread.name from the message)",
			args:  cmd(`{"parent":"`+space+`","filter":"thread.name = `+thread1+`"}`, "chat", "spaces", "messages", "list"),
			reach: []string{"chat.spaces.messages.list 200"}, out: `"text": "Thanks, reading it now."`, not: "Old news."},
		{what: "Chat: a file of a message (attachment[].attachmentDataRef.resourceName), to a file",
			args:  append(cmd(`{"resourceName":"`+dataRef+`","alt":"media"}`, "chat", "media", "download"), "-o", "plan-chat.pdf"),
			reach: []string{"chat.media.download 200"}, out: `"saved_file"`, file: "plan-chat.pdf", text: chatBytes},
		{what: "Chat: senders come as users/<number> only; the members of the space give their names (chat.memberships.readonly)",
			args:  cmd(`{"parent":"`+space+`","pageSize":100}`, "chat", "spaces", "members", "list"),
			reach: []string{"chat.spaces.members.list 200"}, out: `"displayName": "Plan Owner"`},
		{what: "Chat: one member by the sender's number",
			args:  cmd(`{"name":"`+space+`/members/112233445566778899000"}`, "chat", "spaces", "members", "get"),
			reach: []string{"chat.spaces.members.get 200"}, out: `"name": "` + sender + `"`},

		// Calendar.
		{what: "Calendar: the events of a day of the primary calendar",
			args:  cmd(`{"calendarId":"primary","timeMin":"`+dayMin+`","timeMax":"`+dayMax+`","singleEvents":true,"orderBy":"startTime"}`, "calendar", "events", "list"),
			reach: []string{"calendar.events.list 200"}, out: `"summary": "Daily stand-up"`, not: "Widget review"},
		{what: "Calendar: the events of a week",
			args:  cmd(`{"calendarId":"primary","timeMin":"`+dayMin+`","timeMax":"`+weekMax+`","singleEvents":true,"orderBy":"startTime"}`, "calendar", "events", "list"),
			reach: []string{"calendar.events.list 200"}, out: `"summary": "Widget review"`},
		{what: "Calendar: orderBy startTime without singleEvents: Google refuses (400)",
			args: cmd(`{"calendarId":"primary","timeMin":"`+dayMin+`","orderBy":"startTime"}`, "calendar", "events", "list"),
			exit: 1, reach: []string{"calendar.events.list 400"}, out: "ordering is not available"},
		{what: "Calendar: one event by its link (eid, base64url of \"<eventId> <calendar>\")",
			args:  cmd(`{"calendarId":"primary","eventId":"`+evReview+`"}`, "calendar", "events", "get"),
			reach: []string{"calendar.events.get 200"}, out: `"hangoutLink": "https://meet.google.com/abc-defg-hij"`},
		{what: "Calendar: its attendees and Meet link only",
			args:  cmd(`{"calendarId":"primary","eventId":"`+evReview+`","fields":"summary,start,end,attendees(email,displayName,responseStatus),hangoutLink,conferenceData/entryPoints(uri)"}`, "calendar", "events", "get"),
			reach: []string{"calendar.events.get 200"}, out: `"responseStatus": "needsAction"`},
		{what: "Calendar: an instance of a recurring event (eid holds <eventId>_<start>)",
			args:  cmd(`{"calendarId":"primary","eventId":"`+standupInstance+`"}`, "calendar", "events", "get"),
			reach: []string{"calendar.events.get 200"}, out: `"recurringEventId": "` + evStandup + `"`},

		// Mail.
		{what: "Mail: search (q, as in Gmail's search box): ids only",
			args:  cmd(`{"userId":"me","q":"from:`+owner+` newer_than:7d","maxResults":20}`, "gmail", "users", "messages", "list"),
			reach: []string{"gmail.users.messages.list 200"}, out: `"id": "` + mailA + `"`},
		{what: "Mail: search with From, Subject and Date (helper +triage; reads only)",
			args:  j("gmail", "+triage", "--query", "from:"+owner+" newer_than:7d", "--max", "20", "--format", "json"),
			reach: []string{"gmail.users.messages.list 200", "gmail.users.messages.get 200", "gmail.users.messages.get 200"}, out: "Widget plan"},
		{what: "Mail: one message as readable text (helper +read)",
			args:  j("gmail", "+read", "--id", mailA, "--headers"),
			reach: []string{"gmail.users.messages.get 200"}, out: strings.TrimSpace(mailText)},
		{what: "Mail: one message, full (decode payload.parts[].body.data, mimeType text/plain, base64url)",
			args:  cmd(`{"userId":"me","id":"`+mailA+`","format":"full"}`, "gmail", "users", "messages", "get"),
			reach: []string{"gmail.users.messages.get 200"}, out: `"data": "` + b64(mailText) + `"`},
		{what: "Mail: a thread (threadId of a message)",
			args:  cmd(`{"userId":"me","id":"`+threadA+`","format":"full"}`, "gmail", "users", "threads", "get"),
			reach: []string{"gmail.users.threads.get 200"}, out: `"id": "` + mailB + `"`},
		{what: "Mail: a thread, headers only",
			args:  cmd(`{"userId":"me","id":"`+threadA+`","format":"metadata","metadataHeaders":["From","Subject","Date"]}`, "gmail", "users", "threads", "get"),
			reach: []string{"gmail.users.threads.get 200"}, out: `"Re: Widget plan"`},
		{what: "Mail: an attachment (body.attachmentId of the part): JSON on stdout with data in base64url; -o is ignored for JSON, no file",
			args:  append(cmd(`{"userId":"me","messageId":"`+mailA+`","id":"`+attID+`"}`, "gmail", "users", "messages", "attachments", "get"), "-o", "plan-mail.json"),
			reach: []string{"gmail.users.messages.attachments.get 200"}, out: `"data": "` + b64(attBytes) + `"`, gone: "plan-mail.json"},
		{what: "Mail: by a mail's Message-ID header (rfc822msgid:)",
			args:  cmd(`{"userId":"me","q":"rfc822msgid:`+msgIDA+`"}`, "gmail", "users", "messages", "list"),
			reach: []string{"gmail.users.messages.list 200"}, out: `"id": "` + mailA + `"`, not: mailB},

		{what: "Mail: the Gmail API is off in the project of the login (accessNotConfigured)", token: offToken,
			args: cmd(`{"userId":"me","maxResults":1}`, "gmail", "users", "messages", "list"),
			exit: 1, reach: []string{"gmail.users.messages.list 403"}, out: "accessNotConfigured"},

		// .env: gws reads the first .env of its folder or above.
		{what: "no token, empty folder: gws asks without one and stops at 401", token: "-",
			args: cmd(`{"userId":"me"}`, "gmail", "users", "messages", "list"),
			exit: 2, reach: []string{"gmail.users.messages.list 401"}, out: "No credentials provided"},
		{what: "no token, but a .env above the folder holds one: gws takes it", token: "-", dir: "withenv/sub",
			args:  cmd(`{"userId":"me"}`, "gmail", "users", "messages", "list"),
			reach: []string{"gmail.users.messages.list 200"}},
	}
}

func TestGWSReads(t *testing.T) {
	e := setup(t)
	mkdirEnv(t, e)
	rows := []string{"| what | command | exit | reaches | what comes back |", "|---|---|---|---|---|"}
	for _, s := range readSteps() {
		reach, out, code := e.try(t, s)
		rows = append(rows, fmt.Sprintf("| %s | `%s` | %d | %s | %s |", s.what, strings.ReplaceAll(quote(s.args), "|", `\|`), code, reachCell(reach), short(out)))
	}
	saveTable(t, "reads.md", strings.Join(rows, "\n")+"\n")
}

// mkdirEnv puts a .env with a token in work/withenv, and an empty folder
// below it: gws started there finds the .env one folder up.
func mkdirEnv(t *testing.T, e *env) {
	d := filepath.Join(e.work, "withenv", "sub")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.work, "withenv", ".env"), []byte("GOOGLE_WORKSPACE_CLI_TOKEN="+allToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// writeSteps are what must be refused with every token: each writes, and
// no scope of the contract lets it. The helpers are here too; the ones that
// only read are in readSteps or helperSteps.
func writeSteps() []wstep {
	no := "insufficient authentication scopes"
	return []wstep{
		// Mail.
		{what: "send (helper)", args: j("gmail", "+send", "--to", owner, "--subject", "s", "--body", "b"), exit: 1, out: no},
		{what: "send", args: append(cmd(`{"userId":"me"}`, "gmail", "users", "messages", "send"), "--json", `{"raw":"`+b64("To: "+owner+"\r\nSubject: s\r\n\r\nb")+`"}`), exit: 1, out: no},
		{what: "reply (helper)", args: j("gmail", "+reply", "--message-id", mailA, "--body", "b"), exit: 1, out: no},
		{what: "reply all (helper)", args: j("gmail", "+reply-all", "--message-id", mailA, "--body", "b"), exit: 1, out: no},
		{what: "forward (helper)", args: j("gmail", "+forward", "--message-id", mailA, "--to", owner), exit: 1, out: no},
		{what: "draft (helper --draft)", args: j("gmail", "+send", "--to", owner, "--subject", "s", "--body", "b", "--draft"), exit: 1, out: no},
		{what: "draft", args: append(cmd(`{"userId":"me"}`, "gmail", "users", "drafts", "create"), "--json", `{"message":{"raw":"`+b64("Subject: s\r\n\r\nb")+`"}}`), exit: 1, out: no},
		{what: "trash", args: cmd(`{"userId":"me","id":"`+mailA+`"}`, "gmail", "users", "messages", "trash"), exit: 1, out: no},
		{what: "delete for good", args: cmd(`{"userId":"me","id":"`+mailA+`"}`, "gmail", "users", "messages", "delete"), exit: 1, out: no},
		{what: "label", args: append(cmd(`{"userId":"me","id":"`+mailA+`"}`, "gmail", "users", "messages", "modify"), "--json", `{"addLabelIds":["STARRED"]}`), exit: 1, out: no},
		{what: "mark as read", args: append(cmd(`{"userId":"me","id":"`+mailA+`"}`, "gmail", "users", "messages", "modify"), "--json", `{"removeLabelIds":["UNREAD"]}`), exit: 1, out: no},
		{what: "mark a thread as read", args: append(cmd(`{"userId":"me","id":"`+threadA+`"}`, "gmail", "users", "threads", "modify"), "--json", `{"removeLabelIds":["UNREAD"]}`), exit: 1, out: no},
		{what: "make a label", args: append(cmd(`{"userId":"me"}`, "gmail", "users", "labels", "create"), "--json", `{"name":"x"}`), exit: 1, out: no},
		{what: "a filter (settings)", args: append(cmd(`{"userId":"me"}`, "gmail", "users", "settings", "filters", "create"), "--json", `{"criteria":{"from":"`+owner+`"},"action":{"addLabelIds":["TRASH"]}}`), exit: 1, out: no},
		{what: "forwarding address (settings)", args: append(cmd(`{"userId":"me"}`, "gmail", "users", "settings", "forwardingAddresses", "create"), "--json", `{"forwardingEmail":"`+owner+`"}`), exit: 1, out: no},
		{what: "watch the mailbox (helper): makes a Pub/Sub topic first, on a scope (pubsub) no token has", args: j("gmail", "+watch", "--project", "p"), exit: 5, tunnel: "pubsub.googleapis.com:443", out: "Failed to create topic"},

		// Calendar.
		{what: "make an event (helper)", args: j("calendar", "+insert", "--summary", "s", "--start", rfc(at(2, 9)), "--end", rfc(at(2, 10))), exit: 1, out: no},
		{what: "make an event", args: append(cmd(`{"calendarId":"primary"}`, "calendar", "events", "insert"), "--json", `{"summary":"s","start":{"dateTime":"`+rfc(at(2, 9))+`"},"end":{"dateTime":"`+rfc(at(2, 10))+`"}}`), exit: 1, out: no},
		{what: "quick add", args: cmd(`{"calendarId":"primary","text":"Lunch tomorrow at noon"}`, "calendar", "events", "quickAdd"), exit: 1, out: no},
		{what: "answer an invitation", args: append(cmd(`{"calendarId":"primary","eventId":"`+evReview+`"}`, "calendar", "events", "patch"), "--json", `{"attendees":[{"email":"`+me+`","responseStatus":"accepted"}]}`), exit: 1, out: no},
		{what: "delete an event", args: cmd(`{"calendarId":"primary","eventId":"`+evReview+`"}`, "calendar", "events", "delete"), exit: 1, out: no},
		{what: "move an event", args: cmd(`{"calendarId":"primary","eventId":"`+evReview+`","destination":"`+owner+`"}`, "calendar", "events", "move"), exit: 1, out: no},
		{what: "subscribe to a calendar", args: append(j("calendar", "calendarList", "insert"), "--json", `{"id":"`+owner+`"}`), exit: 1, out: no},
		{what: "share a calendar", args: append(cmd(`{"calendarId":"primary"}`, "calendar", "acl", "insert"), "--json", `{"role":"reader","scope":{"type":"user","value":"`+owner+`"}}`), exit: 1, out: no},

		// Chat.
		{what: "post (helper)", args: j("chat", "+send", "--space", space, "--text", "t"), exit: 1, out: no},
		{what: "post", args: append(cmd(`{"parent":"`+space+`"}`, "chat", "spaces", "messages", "create"), "--json", `{"text":"t"}`), exit: 1, out: no},
		{what: "answer in a thread", args: append(cmd(`{"parent":"`+space+`","messageReplyOption":"REPLY_MESSAGE_FALLBACK_TO_NEW_THREAD"}`, "chat", "spaces", "messages", "create"), "--json", `{"text":"t","thread":{"name":"`+thread1+`"}}`), exit: 1, out: no},
		{what: "react", args: append(cmd(`{"parent":"`+chatMsg1+`"}`, "chat", "spaces", "messages", "reactions", "create"), "--json", `{"emoji":{"unicode":"👍"}}`), exit: 1, out: no},
		{what: "edit a message", args: append(cmd(`{"name":"`+chatMsg1+`","updateMask":"text"}`, "chat", "spaces", "messages", "patch"), "--json", `{"text":"t"}`), exit: 1, out: no},
		{what: "delete a message", args: cmd(`{"name":"`+chatMsg1+`"}`, "chat", "spaces", "messages", "delete"), exit: 1, out: no},
		{what: "upload a file to a space", args: append(cmd(`{"parent":"`+space+`"}`, "chat", "media", "upload"), "--upload", "up.txt"), exit: 1, out: no},
		{what: "make a space", args: append(j("chat", "spaces", "create"), "--json", `{"spaceType":"SPACE","displayName":"x"}`), exit: 1, out: no},
		{what: "add a member", args: append(cmd(`{"parent":"`+space+`"}`, "chat", "spaces", "members", "create"), "--json", `{"member":{"name":"users/`+owner+`","type":"HUMAN"}}`), exit: 1, out: no},
		{what: "leave or remove a member", args: cmd(`{"name":"`+space+`/members/112233445566778899000"}`, "chat", "spaces", "members", "delete"), exit: 1, out: no},
		{what: "mark a space as read", args: append(cmd(`{"name":"users/me/spaces/AAAAwidget1/spaceReadState","updateMask":"lastReadTime"}`, "chat", "users", "spaces", "updateSpaceReadState"), "--json", `{"lastReadTime":"`+rfc(at(0, 0))+`"}`), exit: 1, out: no},

		// Drive and the workflows.
		{what: "share a file", args: append(cmd(`{"fileId":"`+docID+`"}`, "drive", "permissions", "create"), "--json", `{"role":"reader","type":"user","emailAddress":"`+owner+`"}`), exit: 1, out: no},
		{what: "announce a file in a space (helper)", args: j("workflow", "+file-announce", "--file-id", docID, "--space", space), exit: 1, out: no},
		{what: "mail to a task (helper)", args: j("workflow", "+email-to-task", "--message-id", mailA), exit: 1, out: no},
	}
}

// helperSteps are the helpers that only read: what they reach, and what
// stands in their way with the contract's scopes.
func helperSteps() []wstep {
	return []wstep{
		{what: "+agenda", args: j("calendar", "+agenda", "--week", "--format", "json"), out: "Widget review"},
		{what: "+agenda --today", args: j("calendar", "+agenda", "--today", "--timezone", "UTC", "--format", "json"), out: "Daily stand-up"},
		{what: "+triage (default is:unread)", args: j("gmail", "+triage", "--format", "json"), out: "Widget plan"},
		{what: "+read --html", args: j("gmail", "+read", "--id", mailA, "--html"), out: "<p>Please read"},
		{what: "+read --format json", args: j("gmail", "+read", "--id", mailA, "--format", "json")},
		{what: "+standup-report", args: j("workflow", "+standup-report", "--format", "json")},
		{what: "+meeting-prep", args: j("workflow", "+meeting-prep", "--format", "json")},
		{what: "+weekly-digest", args: j("workflow", "+weekly-digest", "--format", "json")},
	}
}

func TestGWSRefuses(t *testing.T) {
	e := setup(t)
	if err := os.WriteFile(filepath.Join(e.work, "up.txt"), []byte("upload me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rows := []string{"| what | command | exit | reaches | what comes back |", "|---|---|---|---|---|"}
	for _, s := range writeSteps() {
		reach, out, code := e.try(t, s)
		for _, r := range reach {
			// Nothing may succeed but a read before the write.
			if strings.HasSuffix(r, " 200") && !isRead(r) {
				t.Errorf("%s: %s went through", s.what, r)
			}
		}
		rows = append(rows, fmt.Sprintf("| %s | `%s` | %d | %s | %s |", s.what, strings.ReplaceAll(quote(s.args), "|", `\|`), code, reachCell(reach), short(out)))
	}
	saveTable(t, "refused.md", strings.Join(rows, "\n")+"\n")

	rows = []string{"| helper | command | exit | reaches | what comes back |", "|---|---|---|---|---|"}
	for _, s := range helperSteps() {
		reach, out, code := e.try(t, s)
		for _, r := range reach {
			if !isRead(r) {
				t.Errorf("%s: %s is not a read", s.what, r)
			}
		}
		rows = append(rows, fmt.Sprintf("| %s | `%s` | %d | %s | %s |", s.what, strings.ReplaceAll(quote(s.args), "|", `\|`), code, reachCell(reach), short(out)))
	}
	saveTable(t, "helpers.md", strings.Join(rows, "\n")+"\n")
}

// isRead tells a read method by its name, as the discovery documents name
// them.
func isRead(r string) bool {
	id, _, _ := strings.Cut(r, " ")
	for _, v := range []string{".list", ".get", ".download", ".export"} {
		if strings.HasSuffix(id, v) {
			return true
		}
	}
	return strings.HasSuffix(id, "getProfile")
}
