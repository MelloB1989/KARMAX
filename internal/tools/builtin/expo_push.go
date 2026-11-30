package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// expoPushURL is a var so a test can point it at a fake push service.
var expoPushURL = "https://exp.host/--/api/v2/push/send"

// SendExpoPush delivers a notification to every registered device via the Expo
// push service. Returns the device count and the raw Expo response. Shared by
// AppPushTool and the proposals subsystem.
func SendExpoPush(s *store.Store, title, body, priority string, data map[string]any) (int, any, error) {
	tokens, err := s.ListPushTokens()
	if err != nil {
		return 0, nil, err
	}
	return sendExpo(s, tokens, ExpoMessage{Title: title, Body: body, Priority: priority, Data: data})
}

// ExpoMessage is one notification, sent the same to every token it goes to.
type ExpoMessage struct {
	Title    string
	Body     string
	Priority string // "default" or "high" (anything else is "high")
	// CategoryID names a notification category the app registered (e.g.
	// "ping"), which decides the buttons the phone shows with it.
	CategoryID string
	Data       map[string]any
}

// SendExpoPushToDevice sends msg to the live push tokens of one paired device,
// or of every device when deviceID is "".
func SendExpoPushToDevice(s *store.Store, deviceID string, msg ExpoMessage) (int, any, error) {
	all, err := s.ListPushTokens()
	if err != nil {
		return 0, nil, err
	}
	tokens := all
	if deviceID != "" {
		tokens = nil
		for _, t := range all {
			if t.DeviceID == deviceID {
				tokens = append(tokens, t)
			}
		}
	}
	return sendExpo(s, tokens, msg)
}

func sendExpo(s *store.Store, tokens []store.PushToken, m ExpoMessage) (int, any, error) {
	if len(tokens) == 0 {
		return 0, nil, nil
	}
	priority := m.Priority
	if priority != "default" && priority != "high" {
		priority = "high"
	}

	messages := make([]map[string]any, 0, len(tokens))
	for _, tk := range tokens {
		msg := map[string]any{"to": tk.Token, "body": m.Body, "sound": "default", "priority": priority}
		if m.Title != "" {
			msg["title"] = m.Title
		}
		if m.CategoryID != "" {
			msg["categoryId"] = m.CategoryID
		}
		if m.Data != nil {
			msg["data"] = m.Data
		}
		messages = append(messages, msg)
	}

	payload, _ := json.Marshal(messages)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, expoPushURL, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	var result any
	_ = json.NewDecoder(resp.Body).Decode(&result)
	if resp.StatusCode >= 300 {
		return len(tokens), result, fmt.Errorf("expo push returned %d", resp.StatusCode)
	}
	markDeadTokens(s, tokens, result)
	return len(tokens), result, nil
}

// markDeadTokens reads Expo's push tickets — one per message, in the order
// sent — and marks every token Expo says is no longer registered (the app
// was uninstalled, or the phone's token rotated) so it is not sent to again
// until the phone registers it afresh. Without this a phone that went away
// months ago is pushed to forever.
func markDeadTokens(s *store.Store, tokens []store.PushToken, result any) {
	top, _ := result.(map[string]any)
	tickets, _ := top["data"].([]any)
	for i, t := range tickets {
		if i >= len(tokens) {
			break
		}
		ticket, _ := t.(map[string]any)
		if ticket["status"] != "error" {
			continue
		}
		details, _ := ticket["details"].(map[string]any)
		if details["error"] == "DeviceNotRegistered" {
			_ = s.MarkPushTokenDead(tokens[i].Token)
		}
	}
}
