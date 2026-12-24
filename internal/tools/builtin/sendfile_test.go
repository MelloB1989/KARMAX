package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/tools"
)

// sendDesk is a home with an ordinary file and a secret, and a program that
// keeps its arguments and the content of every file they name.
func sendDesk(t *testing.T) (report, secret, program string, ran func() string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WACLI_HOME", "")
	report, secret = filepath.Join(home, "report.pdf"), filepath.Join(home, ".env")
	for p, text := range map[string]string{report: "ORDINARY", secret: "PRIVATE"} {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program = filepath.Join(home, "program")
	log := filepath.Join(home, "ran")
	script := "#!/bin/sh\nfor a in \"$@\"; do echo \"$a\"; [ -f \"${a##*=}\" ] && cat \"${a##*=}\"; done >> '" + log + "'\necho '{}'\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return report, secret, program, func() string { b, _ := os.ReadFile(log); return string(b) }
}

func TestEverySendingToolChecksItsFile(t *testing.T) {
	report, secret, program, ran := sendDesk(t)
	media, raw, gog := &WhatsAppSendMediaTool{WacliPath: program}, &WacliTool{WacliPath: program}, &GogTool{Path: program}
	args := func(a ...any) map[string]any { return map[string]any{"args": a} }
	for name, c := range map[string]struct {
		tool tools.Tool
		in   func(path string) map[string]any
	}{
		"send_media":   {media, func(p string) map[string]any { return map[string]any{"to": "15550100002", "path": p} }},
		"wacli send":   {raw, func(p string) map[string]any { return args("send", "--to", "1", "--media", p) }},
		"wacli =":      {raw, func(p string) map[string]any { return args("send", "--to", "1", "--media="+p) }},
		"wacli item":   {raw, func(p string) map[string]any { return args("bulk-send", "--item", "to=1,media="+p) }},
		"gmail attach": {gog, func(p string) map[string]any { return args("gmail", "send", "--attach", p) }},
		"drive upload": {gog, func(p string) map[string]any { return args("drive", "upload", p) }},
	} {
		before := ran()
		if res, err := c.tool.Execute(t.Context(), c.in(secret)); err != nil || !res.IsError {
			t.Errorf("%s: a secret was not refused: %v %v", name, res, err)
		}
		if ran() != before {
			t.Errorf("%s: the program ran for a secret", name)
		}
		if res, err := c.tool.Execute(t.Context(), c.in(report)); err != nil || res.IsError {
			t.Errorf("%s: an ordinary file of the operator's: %v %v", name, res, err)
		}
		if got := strings.TrimPrefix(ran(), before); !strings.Contains(got, "ORDINARY") || !strings.Contains(got, "report.pdf") {
			t.Errorf("%s: the program got %q", name, got)
		}
		before = ran()
		other := fsscope.WithOther(t.Context(), "15550100002@s.whatsapp.net", time.Now())
		if res, err := c.tool.Execute(other, c.in(report)); err != nil || !res.IsError || !strings.Contains(res.Error, "operator can still ask") {
			t.Errorf("%s: somebody else got the operator's file: %v %v", name, res, err)
		}
		if ran() != before {
			t.Errorf("%s: the program ran for somebody else", name)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "karmax-send-*")); len(left) > 0 {
		t.Logf("copies in the temp folder (another process may own them): %v", left)
	}
}

func TestWordsAndOutputsAreNotFilesToSend(t *testing.T) {
	report, secret, program, ran := sendDesk(t)
	gog := &GogTool{Path: program}
	in := map[string]any{"args": []any{"gmail", "send", "--body", report, "--subject", "a, b=c", "--track", `{"a": 1}`}}
	if res, err := gog.Execute(t.Context(), in); err != nil || res.IsError {
		t.Fatal(res, err)
	}
	for _, want := range []string{report + "\n", "a, b=c\n"} {
		if !strings.Contains(ran(), want) {
			t.Errorf("%q was changed: %q", want, ran())
		}
	}
	in = map[string]any{"args": []any{"drive", "download", "id", "--out", report}}
	if res, err := gog.Execute(fsscope.WithOther(t.Context(), "", time.Now()), in); err != nil || res.IsError {
		t.Error("a download onto a file was refused:", res, err)
	}
	in = map[string]any{"args": []any{"auth", "credentials", secret}}
	if res, err := gog.Execute(t.Context(), in); err != nil || res.IsError {
		t.Error("gog's own sign-in was refused:", res, err)
	}
}

func TestWaclisOwnToolsCheckTheirFiles(t *testing.T) {
	report, secret, _, _ := sendDesk(t)
	var got string
	tool := func(name string) tools.Tool {
		return FromGoFunctionTool(ai.GoFunctionTool{Name: name, Handler: func(_ context.Context, p ai.FuncParams) (string, error) {
			b, _ := json.Marshal(p)
			got = string(b)
			return "{}", nil
		}})
	}
	for name, in := range map[string]func(p string) map[string]any{
		"whatsapp_send_message": func(p string) map[string]any { return map[string]any{"to": "1", "media": p} },
		"whatsapp_send_story":   func(p string) map[string]any { return map[string]any{"media": p} },
		"whatsapp_place_call":   func(p string) map[string]any { return map[string]any{"to": "1", "audio": p} },
		"whatsapp_bulk_send": func(p string) map[string]any {
			return map[string]any{"items": []any{map[string]any{"to": "1", "Media": p}}}
		},
		"whatsapp_create_trigger": func(p string) map[string]any {
			return map[string]any{"actions": []any{map[string]any{"type": "send_media", "media_path": p}}}
		},
	} {
		got = ""
		if res, err := tool(name).Execute(t.Context(), in(secret)); err != nil || !res.IsError || got != "" {
			t.Errorf("%s: a secret: %v %v %s", name, res, err, got)
		}
		if res, err := tool(name).Execute(t.Context(), in(report)); err != nil || res.IsError || !strings.Contains(got, "report.pdf") {
			t.Errorf("%s: an ordinary file: %v %v %s", name, res, err, got)
		}
		if name == "whatsapp_create_trigger" && !strings.Contains(got, report) {
			t.Errorf("a trigger was given a copy that is gone when it fires: %s", got)
		}
	}
}

func TestAFileWrittenInSomebodyElsesTurnCanBeSentInIt(t *testing.T) {
	_, _, program, ran := sendDesk(t)
	ctx := fsscope.WithOther(t.Context(), "15550100002@s.whatsapp.net", time.Now())
	path := filepath.Join(t.TempDir(), "answer.txt")
	if res, err := (&FileWriteTool{}).Execute(ctx, map[string]any{"path": path, "content": "MADE"}); err != nil || res.IsError {
		t.Fatal(res, err)
	}
	res, err := (&WhatsAppSendMediaTool{WacliPath: program}).Execute(ctx, map[string]any{"to": "1", "path": path})
	if err != nil || res.IsError || !strings.Contains(ran(), "MADE") {
		t.Errorf("%v %v %q", res, err, ran())
	}
}
