package toolscope

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Bind is what an argument of a tool may name, for a turn that answers somebody
// other than the operator. What is read must belong to the one it is read for.
type Bind string

const (
	// Words: text, a number, a time or a choice. It names nothing.
	Words Bind = "words"
	// Checked: it names something that the tool or its class already holds to
	// the asker: memory cut to them, their own sign-in, a shared account, their chat.
	Checked Bind = "checked"
	// Shared: the account a tool acts as. It has to be named, and be one the
	// operator shared; the default is the operator's.
	Shared Bind = "shared"
	// Sends: where words of the call go. Nothing is read from there.
	Sends Bind = "sends"
	// Self: a person, and only the asker.
	Self Bind = "self"
	// Unbound: a file, a link or an id that nothing ties to a circle, so it is
	// the operator's. KARMAX keeps no file of another circle: attachments are
	// not stored, and their sessions write none.
	Unbound Bind = "unbound"
)

// binds says of every argument of every tool another circle is offered what it
// names. A tool that is not here, or has an argument that is not, is not offered.
var binds = func() map[string]map[string]Bind {
	out := map[string]map[string]Bind{}
	for _, line := range strings.Split(strings.TrimSpace(`
call.hangup
memory.lookup query
gmail.read max_chars account=checked message_id=checked thread_id=checked
gmail.reply text reply_all cc=sends account=checked message_id=checked thread_id=checked repeat repeat_reason
gmail.send to=sends cc=sends bcc=sends subject text account=checked repeat repeat_reason
gmail.label add remove archive mark_read account=checked message_id=checked thread_id=checked
gchat.send space=sends thread=sends to=sends text account=shared repeat repeat_reason
gchat.messages space=checked max account=checked
gcal.respond event_id=checked calendar_id=checked response comment account=checked
gcal.reschedule event_id=checked calendar_id=checked start end notify account=checked
gcal.create title start end attendees=sends description location meet notify calendar_id=checked account=checked repeat repeat_reason
github.accounts repo=checked account=checked
github.read comments diff repo=checked number=checked account=checked
github.reply body in_reply_to=checked repo=checked number=checked account=checked repeat repeat_reason
github.review event body sha repo=checked number=checked account=checked repeat repeat_reason
github.merge method sha commit_title commit_message repo=checked number=checked account=checked
google.mail.search query limit
google.mail.read id=checked
google.mail.send to=sends subject body reply_to_id=checked repeat repeat_reason
google.calendar.list from to limit
google.calendar.create summary start end description attendees=sends repeat repeat_reason
google.drive.search query limit
google.drive.read id=checked
google.chat.post space=sends text repeat repeat_reason
slack.post channel=sends text thread_ts=sends repeat repeat_reason
slack.user user=self
slack.history channel=checked limit
mem_search query limit since until chat=checked person=checked
mem_recent limit
tree_search query limit
tree_navigate node_id=checked
memory.retrieve query agentic limit since until
comms.escalate primary_channel_id=sends action risk floor
memory.ingest content category tags importance pinned occurred_at date source_channel=unbound source_chat=unbound source_dir=unbound ttl_days scope replaces=unbound subject subject_type kind field
memory.forget id=unbound query
whatsapp.read chat=checked limit list_chats
karmax.capabilities section
memory.correct id=unbound content date
app.push title body kind data priority urgent
comms.send channel_id=sends target=sends to=sends content repeat repeat_reason
tools.load names name
tools.search query limit
google.schema command
notify.push message title priority tags topic=sends
propose title summary action kind urgency withdraw=unbound floor
notify.send title body urgency
self.remind prompt in at
whatsapp.send_media to=sends path=unbound caption
`), "\n") {
		f := strings.Fields(line)
		args := map[string]Bind{}
		for _, a := range f[1:] {
			name, bind, said := strings.Cut(a, "=")
			if !said {
				bind = string(Words)
			}
			args[name] = Bind(bind)
		}
		out[tools.CanonicalName(f[0])] = args
	}
	return out
}()

// bound reports a tool whose every argument is declared, and which can be
// called without one that is Unbound.
func bound(m tools.ToolManifest) bool {
	base, _ := split(m.Name)
	args, ok := binds[base]
	if !ok {
		return false
	}
	if len(m.Parameters) == 0 {
		return true
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(m.Parameters, &schema) != nil {
		return false
	}
	for name := range schema.Properties {
		if args[name] == "" {
			return false
		}
	}
	if args["account"] == Shared && len(current().SharedAccounts) == 0 {
		return false
	}
	for _, name := range schema.Required {
		if args[name] == Unbound {
			return false
		}
	}
	return true
}

// unbound is why a call for who names something that is not theirs, "" when it
// does not. An argument nobody declared counts as one.
func unbound(who memory.Asker, base string, input map[string]any) string {
	args, ok := binds[base]
	if !ok {
		return "" // not offered; its class and RefuseStart decide
	}
	for name, v := range input {
		if v == nil || v == "" {
			continue
		}
		switch args[name] {
		case Words, Checked, Sends, Shared:
			continue
		case Self:
			if s, _ := v.(string); s != "" && s == who.Source().Person {
				continue
			}
		}
		return fmt.Sprintf("%q names something that is not known to belong to this chat, and this session does not answer the operator now", name)
	}
	return ""
}
