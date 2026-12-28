package runtime

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	ghconn "github.com/MelloB1989/karmax/internal/connectors/github"
	googleconn "github.com/MelloB1989/karmax/internal/connectors/google"
	slackconn "github.com/MelloB1989/karmax/internal/connectors/slack"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// guardedPaths is every file that sends through the guard and the tools that
// reach it. A new one fails the test below until it is listed here, and its
// tool in comms.SendingTools.
var guardedPaths = map[string][]string{
	"internal/connectors/github/act.go":        {"github.reply", "github.review"},
	"internal/connectors/github/github.go":     {"github.comment"},
	"internal/connectors/google/tools.go":      {"google.mail.send", "google.chat.post", "google.calendar.create"},
	"internal/connectors/slack/tools.go":       {"slack.post"},
	"internal/sources/googleacct/calendar.go":  {"gcal.create"},
	"internal/sources/googleacct/chat.go":      {"gchat.send"},
	"internal/sources/googleacct/direct.go":    nil, // a request put to one person through the API, not a tool
	"internal/sources/googleacct/mail.go":      {"gmail.send", "gmail.reply"},
	"internal/sources/slack/send.go":           {"slack.send_as_operator"},
	"internal/tools/builtin/voicecall.go":      {"call.start"}, // the door itself writes a call down
	"internal/tools/builtin/email.go":          {"email.send"},
	"internal/tools/builtin/whatsapp_route.go": {"whatsapp_send_message"},
	"internal/connectors/slack/notify.go":      nil, // a loop's notice, not a tool
	"internal/runtime/brainmonitor.go":         nil, // the word that the brain is down, to the operator
}

// notGuarded are tools whose names read like a send but whose words do not go
// to a person through the guard.
var notGuarded = map[string]string{
	"notify.send":         "the operator's own notifications",
	"notify.push":         "the operator's own notifications",
	"app.push":            "the operator's own app",
	"harness.send":        "words to a coding session",
	"orchestrator.send":   "words to a coding session",
	"sessions.tell":       "words to a coding session",
	"x.post":              "a public post, held by social.Publish's own guard",
	"linkedin.post":       "a public post, held by social.Publish's own guard",
	"whatsapp.send_media": "not registered; the wacli tool sends media",
}

func TestEverySendingToolTakesRepeat(t *testing.T) {
	root := filepath.Join("..", "..")
	named := regexp.MustCompile(`Name:\s+(?:c\.name\()?"([a-z_]+\.[a-z_]+)"`)
	sends := regexp.MustCompile(`(^|[._])(send|post|reply|comment|review|push|tell|invite|message)($|_)`)
	listed := map[string]bool{}
	for _, names := range guardedPaths {
		for _, n := range names {
			listed[n] = true
			if !comms.SendingTools[n] {
				t.Errorf("%s sends through the guard and is not in comms.SendingTools", n)
			}
		}
	}
	for n := range comms.SendingTools {
		if n != "comms.send" && !listed[n] {
			t.Errorf("%s is in comms.SendingTools and no guarded path is listed for it", n)
		}
	}
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if _, known := guardedPaths[filepath.ToSlash(rel)]; !known && strings.Contains(string(raw), "comms.Guarded(ctx") {
			t.Errorf("%s sends through the guard and is not in guardedPaths", rel)
		}
		for _, m := range named.FindAllStringSubmatch(string(raw), -1) {
			if sends.MatchString(m[1]) && !comms.SendingTools[m[1]] && notGuarded[m[1]] == "" {
				t.Errorf("%s: the tool %s reads like a send: put it in comms.SendingTools, or say in notGuarded why not", rel, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Every one of them says so in its manifest with the guard on, and in none
// with it off.
func TestTheRepeatFlagIsInEveryManifest(t *testing.T) {
	all := func() map[string]json.RawMessage {
		out := map[string]json.RawMessage{}
		var ts []tools.Tool
		ts = append(ts, &builtin.CommsSendTool{}, &builtin.EmailTool{}, &builtin.VoiceCallTool{}, &slackSendTool{})
		ts = append(ts, googleacct.Tools(nil, nil, "", nil)...)
		for _, ct := range [][]connectorkit.Tool{(&ghconn.Actor{}).Tools(), (&ghconn.Connector{}).Tools(), (&googleconn.Connector{}).Tools(), (&slackconn.Connector{}).Tools()} {
			for _, c := range ct {
				ts = append(ts, selfCredentialedTool{c})
			}
		}
		for _, x := range ts {
			out[x.Manifest().Name] = x.Manifest().Parameters
		}
		return out
	}
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	on := all()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	off := all()
	for n := range comms.SendingTools {
		if n == "whatsapp_send_message" {
			continue // wacli's; its wrapper is tested in builtin
		}
		if !strings.Contains(string(on[n]), `"repeat"`) {
			t.Errorf("%s has no repeat with the guard on", n)
		}
		if strings.Contains(string(off[n]), `"repeat"`) {
			t.Errorf("%s has repeat with the guard off", n)
		}
	}
}
