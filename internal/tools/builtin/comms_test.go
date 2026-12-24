package builtin

import (
	"context"
	"strings"
	"testing"
)

func sendTool(sent *[]string) *CommsSendTool {
	return &CommsSendTool{
		SendFunc: func(channelID, target, content string) error {
			*sent = append(*sent, channelID+"|"+target)
			return nil
		},
		DefaultChannelID: func() (string, bool) { return "whatsapp-main", true },
		KnownChannelID:   func(id string) bool { return id == "whatsapp-main" },
	}
}

func TestCommsSendRejectsAChannelIDAsRecipient(t *testing.T) {
	var sent []string
	res, err := sendTool(&sent).Execute(context.Background(), map[string]any{
		"target": "whatsapp-main", "content": "hi",
	})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !res.IsError {
		t.Fatal("sending to a channel id must fail rather than reach the transport")
	}
	if len(sent) != 0 {
		t.Errorf("nothing should have been sent, got %v", sent)
	}
	// The message has to say what to do instead, or the model retries the same
	// call and the failure becomes a loop.
	for _, want := range []string{"channel", "not a recipient", "channel_id"} {
		if !strings.Contains(res.Error, want) {
			t.Errorf("error should mention %q, got: %s", want, res.Error)
		}
	}
}

func TestCommsSendAllowsARealRecipient(t *testing.T) {
	var sent []string
	res, err := sendTool(&sent).Execute(context.Background(), map[string]any{
		"target": "15555550101", "content": "hi",
	})
	if err != nil || res.IsError {
		t.Fatalf("a real target must send: %v %v", err, res.Error)
	}
	if len(sent) != 1 || sent[0] != "whatsapp-main|15555550101" {
		t.Errorf("sent = %v", sent)
	}
}

func TestCommsSendSaysWhenItWentToTheDefaultChat(t *testing.T) {
	var sent []string
	tool := sendTool(&sent)
	tool.SentToDefault = func(channelID, target string) bool { return channelID == "hook" && target == "sales" }
	for target, want := range map[string]bool{"sales": true, "ops": false} {
		res, err := tool.Execute(context.Background(), map[string]any{"channel_id": "hook", "target": target, "content": "hi " + target})
		if err != nil || res.IsError {
			t.Fatalf("%v %+v", err, res)
		}
		warning, _ := res.Output.(map[string]any)["warning"].(string)
		if strings.Contains(warning, "sales isn't configured") != want {
			t.Errorf("%s: warning %q", target, warning)
		}
	}
}
