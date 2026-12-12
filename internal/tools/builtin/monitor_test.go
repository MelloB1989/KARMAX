package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testHookURL = "http://127.0.0.1:9/comms/whatsapp"

// fakeWacli is a stand-in wacli that lists the given hooks and records every other call.
func fakeWacli(t *testing.T, hooksJSON string) (bin, calls string) {
	t.Helper()
	dir := t.TempDir()
	hooks := filepath.Join(dir, "hooks.json")
	calls = filepath.Join(dir, "calls.log")
	if err := os.WriteFile(hooks, []byte(hooksJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1 $2\" = \"webhooks list\" ]; then cat '" + hooks + "'; exit 0; fi\n" +
		"if [ \"$1\" = resolve ]; then printf '{\"matches\":[{\"jid\":\"%s\",\"name\":\"Lee\"}]}' \"$4\"; exit 0; fi\n" +
		"echo \"$*\" >> '" + calls + "'\n" +
		"echo '{}'\n"
	bin = filepath.Join(dir, "wacli")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, calls
}

func recorded(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

const wideHooks = `{"webhooks":[{"id":41,"url":"` + testHookURL + `","scope":"all_unlocked","chat_jids":[],"secret":"s3cret",` +
	`"events":["incoming_message","outgoing_message","call.incoming","call.ended"],"message_types":["*"],"context_limit":12,"include_mentions":true}]}`

// Once the hook delivers every unlocked chat, nothing in this tool may turn it back into a short list.
func TestAWideHookIsNeverNarrowed(t *testing.T) {
	bin, calls := fakeWacli(t, wideHooks)
	tool := &WhatsAppMonitorTool{WacliPath: bin, WebhookURL: testHookURL, Secret: "s3cret"}

	for _, action := range []string{"list", "add", "remove"} {
		_, _ = tool.Execute(context.Background(), map[string]any{"action": action, "chat": "15550100002@s.whatsapp.net"})
	}
	if changed, _, _ := tool.Reconcile(context.Background()); changed {
		t.Errorf("Reconcile reported rebuilding a hook that delivers every unlocked chat")
	}
	if got := recorded(t, calls); strings.Contains(got, "webhooks") {
		t.Fatalf("the wide hook was touched:\n%s", got)
	}
}

// A wide hook with the wrong secret fails every delivery; it is reported, not rebuilt.
func TestAWideHookWithoutTheSecretIsReported(t *testing.T) {
	bin, calls := fakeWacli(t, wideHooks)
	tool := &WhatsAppMonitorTool{WacliPath: bin, WebhookURL: testHookURL, Secret: "rotated"}
	changed, _, err := tool.Reconcile(context.Background())
	if changed || err == nil || !strings.Contains(err.Error(), "secret") {
		t.Fatalf("changed=%v err=%v, want an error naming the secret", changed, err)
	}
	if got := recorded(t, calls); strings.Contains(got, "webhooks") {
		t.Fatalf("the wide hook was touched:\n%s", got)
	}
}
