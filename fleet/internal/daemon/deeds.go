package daemon

import (
	"encoding/json"
	"strings"
)

// deeds are the usual tools of KARMAX in plain words, after "wants to". They go to a locked phone, so none of them
// says to whom, where or what.
var deeds = map[string]string{
	"google.mail.send":       "send an email",
	"google.calendar.create": "create a calendar event",
	"google.chat.post":       "send a Google Chat message",
	"comms.send":             "send a message",
	"whatsapp.send_media":    "send a file on WhatsApp",
	"slack.post":             "send a Slack message",
	"slack.send_as_operator": "send a Slack message",
	"github.comment":         "comment on GitHub",
	"github.reply":           "comment on GitHub",
	"github.review":          "review a pull request on GitHub",
	"github.merge":           "merge a pull request on GitHub",
	"file.write":             "write a file",
}

// Deed is what a call does in plain words ("send an email"), and whether fleetd has words for the tool. Without them it
// is the tool by its name ("call x.y").
func Deed(tool string, args json.RawMessage) (string, bool) {
	name, _, _ := strings.Cut(tool, "@") // github.comment@work is the same tool with an account of its own
	does, ok := deeds[name]
	if !ok {
		return "call " + tool, false
	}
	var in map[string]any
	_ = json.Unmarshal(args, &in)
	switch name {
	case "comms.send": // the channel is left out when it is the usual one, and nothing says which one that is
		if to, _ := in["channel_id"].(string); strings.HasPrefix(strings.ToLower(to), "whatsapp") {
			return "send a WhatsApp message", true
		}
	case "github.review":
		switch in["event"] {
		case "APPROVE":
			return "approve a pull request on GitHub", true
		case "REQUEST_CHANGES":
			return "ask for changes to a pull request on GitHub", true
		}
	}
	return does, true
}
