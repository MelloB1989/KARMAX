package whatsapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// wacli's `send` prints its refusals as `die("send: %v", err)` (wacli
// main.go:893): with "send: " in front. Each comes before WhatsApp is called,
// so each is a refusal, not an unknown outcome the operator is asked about.
func TestReviewCh2FixesWacliRefusalsAsItPrintsThem(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	for _, words := range []string{
		"send: chat 15550009999@s.whatsapp.net is locked",
		"send: DND mode is off; automation is disabled",
		"send: text or media_path required",
		"send: read media file: open /tmp/x.jpg: no such file or directory",
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "wacli")
		if err := os.WriteFile(bin, []byte("#!/bin/bash\necho '"+words+"' >&2\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := New("acct-a", bin, "", "", zap.NewNop()).Send(context.Background(), "15550009999@s.whatsapp.net", "hello")
		if !errors.Is(err, comms.ErrRejected) || errors.Is(err, comms.ErrUnknownOutcome) {
			t.Errorf("wacli said %q: got %v, want a refusal", words, err)
		}
	}
}
