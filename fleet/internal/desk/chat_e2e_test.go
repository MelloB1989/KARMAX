package desk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// ChatDesk is a real desk on a tmux socket of its own with one session, the
// lead of the project shop: its claude takes one message and then asks q. For
// the end-to-end test in desk_test, which may import the server.
func ChatDesk(t *testing.T, q fleetapi.ChatQuestion) *Manager {
	d := askDesk(t, q, "")
	file, cdir := filepath.Join(t.TempDir(), "q.json"), filepath.Join(d.home, ".claude")
	b, _ := json.Marshal(q)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
id=$2
stty raw -echo
mkdir -p '`+cdir+`/sessions' '`+cdir+`/projects/x'
export FAKE_CHAT_SESSION='`+cdir+`/sessions/'$$.json FAKE_CHAT_PID=$$ FAKE_CHAT_ID=$id
export FAKE_ASK='`+file+`' FAKE_ASK_MODE= FAKE_ASK_LOG='`+cdir+`/projects/x/'$id.jsonl
'`+bin+`' -test.run '^TestFakeChat$'
`)
	d.create(fleetapi.DeskCreate{Name: "lead-shop", Label: "lead shop", Dir: "~/code", Command: "claude"})
	d.create(fleetapi.DeskCreate{Name: "private", Dir: "~/code", Command: "claude"})
	return d.Manager
}

// SwitchDesk is a real desk whose one session, lead-shop, shows the /model
// dialog; saved is a file that is there once a default was saved in it.
func SwitchDesk(t *testing.T) (m *Manager, saved string) {
	d, _, _, saved := menuDesk(t, "idle", "")
	return d.Manager, saved
}

// TestFakeChat is no test: it is ChatDesk's claude, before and with its dialog.
func TestFakeChat(t *testing.T) {
	session := os.Getenv("FAKE_CHAT_SESSION")
	if session == "" {
		t.Skip("the fake claude's, not a test")
	}
	is := func(status string) {
		tmp := session + ".new"
		os.WriteFile(tmp, fmt.Appendf(nil, `{"pid":%s,"sessionId":%q,%s,"name":"x"}`+"\n", os.Getenv("FAKE_CHAT_PID"), os.Getenv("FAKE_CHAT_ID"), status), 0o600)
		os.Rename(tmp, session)
	}
	log := func(line string) {
		f, err := os.OpenFile(os.Getenv("FAKE_ASK_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		f.WriteString(line + "\n")
	}
	fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + rule + "\r\n❯ \r\n" + rule + "\r\n")
	is(`"status":"idle"`)
	in := bufio.NewReader(os.Stdin)
	in.ReadString('~') // the paste's beginning
	text, err := in.ReadString('\x1b')
	if err != nil {
		return
	}
	fmt.Print("\x1b[H\x1b[2J" + rule + "\r\n❯ " + strings.ReplaceAll(strings.TrimSuffix(text, "\x1b"), "\n", "\r\n  ") + "\r\n" + rule + "\r\n")
	in.ReadString('\r')
	b, _ := json.Marshal(text[:len(text)-1])
	is(`"status":"busy"`)
	log(`{"type":"user","uuid":"u1","timestamp":"` + time.Now().UTC().Format(time.RFC3339Nano) + `","message":{"content":` + string(b) + `}}`)
	log(`{"type":"assistant","uuid":"a1","message":{"content":"One thing first."}}`)
	is(`"status":"waiting","waitingFor":"input needed"`)
	TestFakeAsk(t)
}
