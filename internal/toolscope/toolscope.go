// Package toolscope says which tools may run for whom: every tool KARMAX has is
// in one class, and a turn that answers somebody other than the operator is
// refused the tools that show or change what is the operator's.
package toolscope

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// Config is the `for_others:` block of karmax.yaml: what somebody other than the
// operator may be served with. Both lists are empty unless the operator fills
// them; no prompt and no tool changes them.
type Config struct {
	// Tools are lifted one by one, by name. An account in the name lifts the
	// tool for that account only (github.read@work).
	Tools []string `yaml:"tools"`
	// SharedAccounts belong to the company and not to the operator, as a tool
	// names them: github.read@work, or account: office@example.com.
	SharedAccounts []string `yaml:"shared_accounts"`
}

// Rules are what holds in this process.
type Rules struct {
	Config
	// Memory: the rule of memory scopes holds, so what cannot be cut to an
	// asker is not shown to one.
	Memory bool
	// People: KARMAX_PEOPLE=on, so the operator's own data is theirs.
	People bool
}

var rules atomic.Pointer[Rules]

// Set puts the rules in force. Until then nothing is refused.
func Set(r Rules) { rules.Store(&r) }

func current() Rules {
	if r := rules.Load(); r != nil {
		return *r
	}
	return Rules{}
}

// Class is what a tool shows or changes.
type Class string

const (
	// ReadsForAsker: memory, for the asker the tool finds in its context.
	ReadsForAsker Class = "reads for its asker"
	// Uncut: memory or chats that cannot be cut to an asker.
	Uncut Class = "cannot be cut to an asker"
	// OneChat: one chat, named by an argument (see chats).
	OneChat Class = "one chat"
	// OperatorData: mail, calendar, tasks, files, accounts: the operator's own.
	OperatorData Class = "the operator's own data"
	// SenderData: the account of whoever wrote, by their own sign-in.
	SenderData Class = "the sender's own data"
	// Open: nothing of the above.
	Open Class = "open"
)

// chats is where a OneChat tool is told which chat, and on which channel.
var chats = map[string]struct{ channel, arg string }{
	"whatsapp_read":       {"whatsapp", "chat"},
	"whatsapp_view_media": {"whatsapp", "chat"},
	"gchat_messages":      {"gchat", "space"},
	"slack_history":       {"slack", "channel"},
}

// classes is every tool, by canonical name. A tool in more than one class stops
// KARMAX, and one in none fails TestEveryToolSaysWhatItReads.
var classes = func() map[string]Class {
	out := map[string]Class{}
	for class, names := range map[Class]string{
		ReadsForAsker: `memory.retrieve mem_search mem_recent tree_search tree_navigate memory.ingest memory.forget memory.correct claude_code.call memory.lookup`,
		Uncut: `profile_read profile_update chat_summaries sessions.consult harness.transcript
			gchat.read google.chat.spaces slack.channels wacli whatsapp_download_media whatsapp_get_chat whatsapp_group_info whatsapp_group_participants
			whatsapp_list_calls whatsapp_list_chats whatsapp_list_groups whatsapp_logs whatsapp_message_receipts whatsapp_search_messages`,
		OneChat: `whatsapp.read whatsapp.view_media gchat.messages slack.history`,
		// Shell, files, the browser and http.request are the operator's machine and
		// sign-ins, and mail can be read through them.
		OperatorData: `activity.recent app.notify aws.read browser calendar.add contact.add contact.update cost.report email.send
			file.list file.read file.write gcal.create gcal.read gcal.reschedule gcal.respond
			github.accounts github.comment github.issue github.issues github.merge github.read github.reply github.review
			gmail.label gmail.read gmail.reply gmail.send google google.accounts
			harness.close harness.list harness.model harness.prune harness.send harness.show harness.stop http.request left.close
			lyzn.status lyzn.work.claim lyzn.work.list lyzn.work.report operator.whereabouts proposal.list recipe.write reminder.add
			resources.status review.resolve scheduler.add sessions.list sessions.peek sessions.tell shell.exec subagent.spawn
			task.create task.list task.progress task.start task.status task.update
			views.get views.list views.remove views.save
			attention.preferences linkedin.post proposal.decide slack.send_as_operator x.post
			whatsapp.monitored whatsapp_monitor whatsapp_check_numbers whatsapp_create_group whatsapp_delete_message whatsapp_edit_message
			whatsapp_get_contact whatsapp_group_invite_link whatsapp_join_group whatsapp_leave_group whatsapp_list_contacts
			whatsapp_list_triggers whatsapp_rename_group whatsapp_resolve whatsapp_send_story whatsapp_status whatsapp_sync`,
		SenderData: `google.calendar.create google.calendar.list google.drive.read google.drive.search google.mail.read google.mail.search google.mail.send`,
		Open: `app.push call.hangup call.start comms.escalate comms.send gchat.send google.chat.post google.schema karmax.capabilities
			notify.push notify.send orchestrator.send propose self.remind slack.post slack.user tools.load tools.search whatsapp.send_media
			whatsapp_answer_call whatsapp_bulk_send whatsapp_call_status whatsapp_end_call whatsapp_place_call whatsapp_reject_call
			whatsapp_send_message whatsapp_set_presence whatsapp_set_typing`,
	} {
		for _, n := range strings.Fields(names) {
			n = tools.CanonicalName(n)
			if was, twice := out[n]; twice {
				panic(fmt.Sprintf("tool %s is both %q and %q", n, was, class))
			}
			out[n] = class
		}
	}
	return out
}()

// ClassOf is a tool's class, "" for one KARMAX does not know. A connector with
// several accounts names its tools once for each: github.comment@dana.
func ClassOf(name string) Class {
	base, _ := split(name)
	return classes[base]
}

// Names are the tools of a class, or of all of them for "".
func Names(c Class) (out []string) {
	for n, class := range classes {
		if c == "" || class == c {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func split(name string) (base, account string) {
	base, account, _ = strings.Cut(name, "@")
	return tools.CanonicalName(base), strings.ToLower(strings.TrimSpace(account))
}

// ownInbox are the channels where something reached the operator's own account
// and nobody spoke to KARMAX: it works through them for the operator.
var ownInbox = []string{"gmail", "github", "gcal"}

// answersAnother reports that who is a person or a group that is not the
// operator in their own chat. Loops, sweeps and KARMAX's own work are nobody.
func answersAnother(who memory.Asker) bool {
	return !who.Operator && who.Conversation != "" && !slices.Contains(ownInbox, strings.ToLower(who.Source().Channel))
}

// Refuse is why a turn may not run a tool, "" when it may. ctx carries whom it
// answers and on whose behalf it acts, not the tool's arguments.
func Refuse(ctx context.Context, name string, input map[string]any) string {
	who := memory.AskerFrom(ctx)
	if !answersAnother(who) {
		return ""
	}
	return refuse(ctx, who, current().Memory || who.Strict, name, input)
}

// RefuseCall is Refuse for a call of a session's own token. There the memory rule
// is the reader's to say (closed), and holds between turns too.
func RefuseCall(ctx context.Context, closed bool, name string, input map[string]any) string {
	return refuse(ctx, memory.AskerFrom(ctx), closed, name, input)
}

func refuse(ctx context.Context, who memory.Asker, closed bool, name string, input map[string]any) string {
	r := current()
	base, account := split(name)
	for _, lifted := range r.Tools {
		if b, a := split(lifted); b == base && (a == "" || a == account) {
			return ""
		}
	}
	people := r.People && answersAnother(who)
	if people {
		if why := unbound(who, base, input); why != "" {
			return why
		}
		if binds[base]["account"] == Shared && !shared(r.SharedAccounts, account, input) {
			return "this acts as an account, and this session may only name one that is shared (for_others.shared_accounts)"
		}
		if classes[base] != OperatorData && !theirAccount(r.SharedAccounts, who, account, input) {
			return "this names an account that is not this chat's, and this session does not answer the operator now"
		}
	}
	const theirs = "this session does not answer the operator now"
	switch classes[base] {
	case ReadsForAsker, Open:
		return ""
	case Uncut:
		// Writing the profile shows nothing, but it is the operator's.
		action, _ := input["action"].(string)
		writes := base == "profile_update" && strings.EqualFold(strings.TrimSpace(action), "write")
		if people || closed && !writes {
			return "this shows or changes what is the operator's, and " + theirs
		}
	case OneChat:
		if chat := chats[base]; (people || closed) && !ownChat(who, chat.channel, chat.arg, input) {
			return fmt.Sprintf("this session answers one chat now and may read that one only, by its id in %q", chat.arg)
		}
	case SenderData:
		if people && connectorkit.ActorFrom(ctx) == "" {
			return "nobody is known whose account this would be, and " + theirs
		}
	case OperatorData:
		if people && !shared(r.SharedAccounts, account, input) {
			return "this is the operator's own data, and " + theirs
		}
	default:
		if people {
			return "KARMAX does not know what this tool shows, and " + theirs + "; the operator can allow it in for_others.tools"
		}
	}
	return ""
}

func ownChat(who memory.Asker, channel, arg string, input map[string]any) bool {
	at := who.Source()
	asked, _ := input[arg].(string)
	_, lists := input["list_chats"]
	return at.Chat != "" && strings.EqualFold(at.Channel, channel) && strings.TrimSpace(asked) == at.Chat && !lists
}

// theirAccount reports a call that names no account, in its name or its input, or
// one that the chat came in on or that is shared. What is the operator's own is
// stricter: see shared.
func theirAccount(accounts []string, who memory.Asker, inName string, input map[string]any) bool {
	given, isText := input["account"].(string)
	if input["account"] != nil && !isText {
		return false
	}
	for _, a := range []string{inName, strings.TrimSpace(given)} {
		same := func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), a) }
		if a != "" && !same(who.Source().Account) && !slices.ContainsFunc(accounts, same) {
			return false
		}
	}
	return true
}

// shared reports a call on an account the operator marked as the company's. The
// account has to be named: a default is the operator's.
func shared(accounts []string, inName string, input map[string]any) bool {
	is := func(a string) bool {
		return slices.ContainsFunc(accounts, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), a) })
	}
	raw, given := input["account"]
	arg, _ := raw.(string)
	arg = strings.TrimSpace(arg)
	if given && !is(arg) || inName != "" && !is(inName) || arg == "" && inName == "" {
		return false
	}
	return !picksAccount(input["args"])
}

// picksAccount reports a command line that could name an account of its own, over
// the one in the call: gog's --account and -a, alone or among other short flags.
func picksAccount(args any) bool {
	flag := func(s string) bool {
		s = strings.TrimSpace(s)
		return strings.HasPrefix(s, "--acc") || strings.HasPrefix(s, "-") && !strings.HasPrefix(s, "--") && strings.Contains(s, "a")
	}
	switch args := args.(type) {
	case nil:
		return false
	case []string:
		return slices.ContainsFunc(args, flag)
	case []any:
		return slices.ContainsFunc(args, func(v any) bool { s, ok := v.(string); return !ok || flag(s) })
	}
	return true
}

// RefuseTool is Refuse, and then the tool's own word: with the People rule on,
// one that does not say it starts nothing is the operator's alone, whatever its
// class and whatever the config lifts.
func RefuseTool(ctx context.Context, m tools.ToolManifest, input map[string]any) string {
	if why := Refuse(ctx, m.Name, input); why != "" {
		return why
	}
	return RefuseStart(ctx, m)
}

// RefuseStart is why a turn that answers somebody else may not call a tool that
// does not say it starts nothing, or "".
func RefuseStart(ctx context.Context, m tools.ToolManifest) string {
	if current().People && !m.StartsNothing && answersAnother(memory.AskerFrom(ctx)) {
		return startsRefusal
	}
	return ""
}

const startsRefusal = "this tool can start code, a model or a session, so it is only for the operator"

// OfferedTool is Offered for a tool that says it starts nothing; no other is
// shown to somebody else.
func OfferedTool(m tools.ToolManifest) bool {
	if !m.StartsNothing || !Offered(m.Name) {
		return false
	}
	return !current().People || lifted(m.Name) || bound(m)
}

// lifted reports a tool the operator opened to others by name, in for_others.tools.
func lifted(name string) bool {
	base, account := split(name)
	return slices.ContainsFunc(current().Tools, func(l string) bool {
		b, a := split(l)
		return b == base && (a == "" || a == account)
	})
}

// Offered reports whether a session that answers only somebody other than the
// operator is shown the tool at all: one that some call of it could pass. What
// can only be refused to them (the operator's data, what cannot be cut to an
// asker, a tool nobody classed) is not offered, so the model never sees it. A
// call of an offered tool is still judged, input and all, by RefuseCall.
func Offered(name string) bool {
	r := current()
	base, account := split(name)
	for _, lifted := range r.Tools {
		if b, a := split(lifted); b == base && (a == "" || a == account) {
			return true
		}
	}
	switch classes[base] {
	case ReadsForAsker, Open, OneChat, SenderData:
		return true
	case OperatorData:
		// Only a tool on an account the operator marked as the company's.
		return account != "" && slices.ContainsFunc(r.SharedAccounts, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), account) })
	}
	return false
}
