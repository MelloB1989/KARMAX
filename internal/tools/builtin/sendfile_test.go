package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karma/ai"
	"github.com/MelloB1989/karmax/internal/tools"
)

func TestEverySendingToolRefusesASecretAndSendsAReport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	report, secret := filepath.Join(home, "report.pdf"), filepath.Join(home, ".env")
	program, log := filepath.Join(home, "program"), filepath.Join(home, "ran")
	for p, text := range map[string]string{report: "x", secret: "x",
		program: "#!/bin/sh\necho \"$@\" >> '" + log + "'\necho '{}'\n"} {
		if err := os.WriteFile(p, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ran := func() string { b, _ := os.ReadFile(log); return string(b) }
	args := func(a ...any) map[string]any { return map[string]any{"args": a} }
	raw, gog := &WacliTool{WacliPath: program}, &GogTool{Path: program}
	sdk := FromGoFunctionTool(ai.GoFunctionTool{Name: "whatsapp_send_message",
		Handler: func(_ context.Context, p ai.FuncParams) (string, error) {
			return "{}", os.WriteFile(log, []byte(ran()+p["media"].(string)), 0o600)
		}})
	for name, c := range map[string]struct {
		tool tools.Tool
		in   func(path string) map[string]any
	}{
		"send_media":   {&WhatsAppSendMediaTool{WacliPath: program}, func(p string) map[string]any { return map[string]any{"to": "1", "path": p} }},
		"wacli":        {raw, func(p string) map[string]any { return args("send", "--to", "1", "--media", p) }},
		"items-file":   {raw, func(p string) map[string]any { return args("bulk-send", "--items-file", p) }},
		"body-file":    {raw, func(p string) map[string]any { return args("api", "--body-file", p, "POST", "/send") }},
		"wacli's own":  {sdk, func(p string) map[string]any { return map[string]any{"to": "1", "media": p} }},
		"gmail attach": {gog, func(p string) map[string]any { return args("gmail", "send", "--attach", p) }},
		"drive upload": {gog, func(p string) map[string]any { return args("drive", "upload", p) }},
	} {
		before := ran()
		if res, err := c.tool.Execute(t.Context(), c.in(secret)); err != nil || !res.IsError || ran() != before {
			t.Errorf("%s: a secret was not refused: %v %v", name, res, err)
		}
		res, err := c.tool.Execute(t.Context(), c.in(report))
		if err != nil || res.IsError || !strings.Contains(strings.TrimPrefix(ran(), before), report) {
			t.Errorf("%s: a report was not sent: %v %v", name, res, err)
		}
	}
	if res, err := gog.Execute(t.Context(), args("auth", "credentials", secret)); err != nil || res.IsError {
		t.Error("gog's own sign-in was refused:", res, err)
	}
}
