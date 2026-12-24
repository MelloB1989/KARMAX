package api

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/agent"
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

// SetTurnTokens gives the server a way to tell an agent's own session by its
// token, which has the rights of the work token. Call it before Start.
func (s *Server) SetTurnTokens(agentOf func(token string) (agentID string)) { s.turnAgent = agentOf }

// workerCall reports a request with the work token or with an agent's own
// session's, and in that case says whose session it is, for its turn.
func (s *Server) workerCall(ctx context.Context, token string) (context.Context, bool) {
	if s.workerToken != "" && token == s.workerToken {
		return ctx, true
	}
	if s.turnAgent != nil && token != "" {
		if id := s.turnAgent(token); id != "" {
			return agent.FromSession(ctx, id), true
		}
	}
	return ctx, false
}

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
		harness.close harness.list harness.model harness.prune harness.send harness.show harness.stop harness.transcript left.close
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
