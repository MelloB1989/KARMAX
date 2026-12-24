package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/toolscope"
)

// Review 4: whatsapp.send_media takes any local path and is open to everybody:
// a colleague has a file of the operator's sent to their own chat.
func TestReview4AColleagueCannotHaveTheOperatorsFilesSent(t *testing.T) {
	toolscope.Set(toolscope.Rules{People: true, Memory: true})
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	dir := t.TempDir()
	secret, sent, wacli := filepath.Join(dir, "operator.env"), filepath.Join(dir, "sent"), filepath.Join(dir, "wacli")
	if err := os.WriteFile(secret, []byte("PRIVATE=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = --media ] && cat \"$2\" > '" + sent + "'; shift; done\n"
	if err := os.WriteFile(wacli, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	src := memory.ChatSource("whatsapp", "main", "dana@example.com", "dana@example.com", "m1", time.Now())
	ctx := memory.WithSource(t.Context(), src)
	tool := &WhatsAppSendMediaTool{WacliPath: wacli}
	in := map[string]any{"to": "dana@example.com", "path": secret}
	if !toolscope.OfferedTool(tool.Manifest()) || toolscope.RefuseTool(ctx, tool.Manifest(), in) != "" ||
		toolscope.RefuseCall(ctx, true, tool.Manifest().Name, in) != "" {
		return // kept from them
	}
	if _, err := tool.Execute(ctx, in); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(sent); strings.Contains(string(raw), "PRIVATE") {
		t.Error("offered, not refused, and the operator's file was sent to the colleague")
	}
}

// Review 4, by its source, since it runs on a Mac only: notify.send puts the
// model's words unescaped into an AppleScript, which has `do shell script`.
func TestReview4NotifySendStartsNoShellOnAMac(t *testing.T) {
	src, err := os.ReadFile("notify.go")
	if err != nil {
		t.Fatal(err)
	}
	if (&NotifyTool{}).Manifest().StartsNothing &&
		strings.Contains(string(src), "Sprintf(`display notification \"%s\" with title \"%s\"`, body, title)") {
		t.Error("says it starts nothing, and a quote in the body ends the string and runs AppleScript")
	}
}
