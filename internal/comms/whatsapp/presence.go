package whatsapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/hostpaths"
)

const presenceTimeout = 3 * time.Second

// SetTyping shows or clears "typing…" in a chat through wacli's /presence. It
// is the channel's comms.TypingIndicator. Failing to show presence is the
// caller's to ignore: it never stands between a message and its recipient.
func (w *WhatsAppChannel) SetTyping(ctx context.Context, target string, typing bool) error {
	w.mu.RLock()
	base := w.apiURL
	w.mu.RUnlock()
	if base == "" {
		base = hostpaths.WacliAPIURL()
	}
	body, _ := json.Marshal(map[string]any{"chat": target, "typing": typing})

	ctx, cancel := context.WithTimeout(ctx, presenceTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/presence", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("wacli presence: %s", resp.Status)
	}
	return nil
}
