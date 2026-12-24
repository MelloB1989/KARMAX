package whatsapp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"go.uber.org/zap"
)

// scriptedWacli is a wacli whose `send` answers as told and records each file
// it is given in files.
func scriptedWacli(t *testing.T, result commstest.SendResult) (bin, files string) {
	t.Helper()
	dir := t.TempDir()
	bin, files = filepath.Join(dir, "wacli"), filepath.Join(dir, "files")
	answer := map[commstest.SendResult]string{
		commstest.SendOK:          `echo '{"ok": true, "message": {"id": "3EB0AAA"}}'`,
		commstest.SendRateLimited: `echo 'client is not connected'; exit 1`,
		commstest.SendRejected:    `echo 'recipient is not on WhatsApp'; exit 1`,
		commstest.SendTimeout:     `sleep 60; echo '{"ok": true}'`,
		commstest.SendServerError: `exit 1`,
	}[result]
	script := "#!/bin/bash\nfor a in \"$@\"; do if [ \"$prev\" = --media ]; then echo \"$a\" >> " + files + "; fi; prev=$a; done\n" + answer + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, files
}

func (*wacliProvider) Send(t *testing.T, result commstest.SendResult) error {
	quickRetries(t)
	bin, _ := scriptedWacli(t, result)
	w := New("acct-a", bin, "", "", zap.NewNop())
	// Only a timeout waits for the clock: under load starting wacli is slow.
	wait := 30 * time.Second
	if result == commstest.SendTimeout {
		wait = 300 * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	return w.Send(ctx, "15550009999@s.whatsapp.net", "hello")
}

func (*wacliProvider) SendChannel(t *testing.T) (comms.Channel, func() int) {
	bin, files := scriptedWacli(t, commstest.SendOK)
	return New("acct-a", bin, "", "", zap.NewNop()), func() int {
		b, _ := os.ReadFile(files)
		return strings.Count(string(b), "\n")
	}
}

// wacli's store being busy can come after WhatsApp took the message (wacli
// stores it after sending), so the outcome is unknown: neither retried nor
// given up.
func TestABusyWacliStoreIsAnUnknownOutcome(t *testing.T) {
	err := sendFailure(context.Background(), "send", "database is locked", errors.New("exit status 1"))
	var limited comms.ErrRateLimited
	if !errors.Is(err, comms.ErrUnknownOutcome) || errors.As(err, &limited) || errors.Is(err, comms.ErrRejected) {
		t.Fatalf("got %v, want ErrUnknownOutcome only", err)
	}
}
