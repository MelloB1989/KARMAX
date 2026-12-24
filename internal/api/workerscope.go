package api

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// The sessions that do the operator's work (the main one, its tasks, a chat)
// need KARMAX's tools, which the session token (browserToken) refuses. They
// also read what strangers write, so they get a token of their own: the tools,
// the operator's memory and the state of the loops. It approves nothing, does
// not speak as the operator, and changes no setting. It may write the profile and
// add a monitored chat, which these sessions do for the operator every day; the
// profile is a file they can write anyway.

// workerRefusal is what a working session hears on a route it may not use.
const workerRefusal = "a session KARMAX started may use its tools and read memory; approving, speaking as the operator, and changing a setting are for the operator"

// SetWorkerToken gives the server the token of the working sessions. Call it
// before Start; without it there is no such token.
func (s *Server) SetWorkerToken(token string) { s.workerToken = strings.TrimSpace(token) }

// workerRoutes are the only routes the worker token may use, as browserScopedRoutes
// is for the session token.
var workerRoutes = map[string]func(*http.Request) bool{
	"GET /api/tools": anyRequest,
	// ?as= names the member a call acts for, which is for the operator to say.
	"POST /api/tools/{name}": func(r *http.Request) bool { return !r.URL.Query().Has("as") },
	// karmax memory search, and karmax memory export.
	"GET /api/memory/entries": func(r *http.Request) bool {
		return isMemorySearch(r) || r.Method == http.MethodGet && r.URL.RawQuery == url.Values{"limit": {"10000"}}.Encode()
	},
	// karmax status, scheduler list and scheduler run.
	"GET /api/loops/health":   anyRequest,
	"GET /api/activity":       anyRequest,
	"POST /api/jobs/{id}/run": anyRequest,
}

func anyRequest(*http.Request) bool { return true }

// workerTools is every tool a working session may call, by canonical name. A new
// tool is refused until it is added here (TestEveryToolIsClassified). A tool
// with actions listed may be called with those only.
//
// The tool's own rules (the operating policy, the approvals a send needs) hold
// as before. shell.exec is here because a session has a shell of its own
// anyway, and this one runs without KARMAX's secrets too.
var workerTools = func() map[string][]string {
	out := map[string][]string{
		"profile_update":   {"read", "sections", "write"},
		"whatsapp_monitor": {"list", "add"},
	}
	for _, name := range strings.Fields(`
		activity.recent app.push aws.read browser calendar.add call.start chat_summaries claude_code.call
		comms.escalate comms.send contact.add contact.update cost.report email.send file.list file.read file.write
		gcal.create gcal.read gcal.reschedule gcal.respond gchat.messages gchat.read gchat.send
		github.accounts github.comment github.issue github.issues github.merge github.read github.reply github.review gmail.label gmail.read gmail.reply gmail.send
		google google.accounts google.calendar.create google.calendar.list google.chat.post google.chat.spaces google.drive.read
		google.drive.search google.mail.read google.mail.search google.mail.send google.schema
		harness.close harness.list harness.model harness.prune harness.send harness.show harness.stop harness.transcript
		http.request karmax.capabilities lyzn.status lyzn.work.claim lyzn.work.list lyzn.work.report
		mem_recent mem_search memory.correct memory.forget memory.ingest memory.retrieve notify.push notify.send
		operator.whereabouts profile_read proposal.list propose recipe.write reminder.add resources.status review.resolve
		scheduler.add self.remind sessions.consult shell.exec slack.channels slack.history slack.post slack.user
		task.create task.list task.progress task.start task.status task.update tools.load tools.search tree_navigate tree_search
		whatsapp.monitored whatsapp.read whatsapp.send_media whatsapp.view_media
		whatsapp_answer_call whatsapp_bulk_send whatsapp_call_status whatsapp_check_numbers whatsapp_create_group
		whatsapp_delete_message whatsapp_download_media whatsapp_edit_message whatsapp_end_call whatsapp_get_chat
		whatsapp_get_contact whatsapp_group_info whatsapp_group_invite_link whatsapp_group_participants whatsapp_join_group
		whatsapp_leave_group whatsapp_list_calls whatsapp_list_chats whatsapp_list_contacts whatsapp_list_groups
		whatsapp_list_triggers whatsapp_logs whatsapp_message_receipts whatsapp_place_call whatsapp_reject_call
		whatsapp_rename_group whatsapp_resolve whatsapp_search_messages whatsapp_send_message whatsapp_send_story
		whatsapp_set_presence whatsapp_set_typing whatsapp_status whatsapp_sync`) {
		out[tools.CanonicalName(name)] = nil
	}
	return out
}()

// What a tool shows its caller of memory and of chats is what whoever the
// session answers may see, under the condition of GET /api/memory/entries. A
// tool that reads either is in one of these three (TestEveryToolSaysWhatItReads).
var (
	// askerTools read memory for the asker they find in their context.
	askerTools = canonical(`memory.retrieve mem_search mem_recent tree_search tree_navigate memory.ingest memory.forget claude_code.call`)
	// operatorReads show what cannot be cut to an asker: the operator's only.
	// Of profile_update it is every action but write.
	operatorReads = canonical(`profile_read profile_update chat_summaries sessions.consult harness.transcript
		gchat.read google.chat.spaces slack.channels whatsapp_download_media whatsapp_get_chat whatsapp_group_info whatsapp_group_participants
		whatsapp_list_calls whatsapp_list_chats whatsapp_list_groups whatsapp_logs whatsapp_message_receipts whatsapp_search_messages`)
	// chatReads show one chat, named by this argument: a chat is shown its own.
	chatReads = map[string]struct{ channel, arg string }{
		tools.CanonicalName("whatsapp.read"):       {"whatsapp", "chat"},
		tools.CanonicalName("whatsapp.view_media"): {"whatsapp", "chat"},
		tools.CanonicalName("gchat.messages"):      {"gchat", "space"},
		tools.CanonicalName("slack.history"):       {"slack", "channel"},
	}
)

func canonical(names string) map[string]bool {
	out := map[string]bool{}
	for _, n := range strings.Fields(names) {
		out[tools.CanonicalName(n)] = true
	}
	return out
}

// withheldRead is why a tool may not be read for this asker, "" when it may.
func (s *Server) withheldRead(who memory.Asker, name string, input map[string]any) string {
	base, _, _ := strings.Cut(name, "@")
	base = tools.CanonicalName(base)
	chat, isChat := chatReads[base]
	if !operatorReads[base] && !isChat || s.mem == nil || !s.mem.For("", s.defaultNamespace()).As(who).Closed() {
		return ""
	}
	if isChat {
		at := who.Source()
		asked, _ := input[chat.arg].(string)
		_, lists := input["list_chats"]
		if at.Chat != "" && strings.EqualFold(at.Channel, chat.channel) && strings.TrimSpace(asked) == at.Chat && !lists {
			return ""
		}
		return fmt.Sprintf("this session answers one chat now and may read that one only, by its id in %q", chat.arg)
	}
	if action, _ := input["action"].(string); base == tools.CanonicalName("profile_update") && strings.EqualFold(strings.TrimSpace(action), "write") {
		return ""
	}
	return "this shows what is the operator's, and this session does not answer the operator now"
}

// workerActions is workerTools for a tool's name as called. A connector with
// several accounts names its tools once for each: github.comment@dana.
func workerActions(name string) (actions []string, ok bool) {
	base, _, _ := strings.Cut(name, "@")
	actions, ok = workerTools[tools.CanonicalName(base)]
	return actions, ok
}

// workerAllowsInput reports whether a working session may call the tool with this
// input. The action is read as the tools read it.
func workerAllowsInput(name string, input map[string]any) bool {
	actions, ok := workerActions(name)
	if !ok || actions == nil {
		return ok
	}
	action, isText := input["action"].(string)
	if !isText && input["action"] != nil {
		return false
	}
	return slices.Contains(actions, cmp.Or(strings.ToLower(strings.TrimSpace(action)), actions[0]))
}

// workerManifest is a tool as a working session is told of it.
func workerManifest(m tools.ToolManifest) tools.ToolManifest {
	if actions, _ := workerActions(m.Name); actions != nil {
		m.Description = "In this session only action " + strings.Join(actions, " or ") + "; the rest is for the operator. " + m.Description
	}
	return m
}
