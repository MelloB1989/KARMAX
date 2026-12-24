package googleacct

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// An email with a hidden copy is lost and released. What the turn is told is
// one list of addresses: written to as told, the hidden one is shown to all,
// and the ledger takes it for the same message.
func TestReviewCh2F2AReleasedEmailKeepsItsHiddenCopyHidden(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	m := comms.NewManager(nil, s, zap.NewNop())
	f, c := gmailHost(scopeModify)
	f.on("gws", "", "gmail users messages send", reply{out: `{"id":"n1","threadId":"n1"}`})
	first := Outgoing{To: []string{"dana@example.org"}, Bcc: []string{"lawyer@example.org"}, Subject: "Lease", Body: "Hello"}
	if _, err := c.SendMail(context.Background(), acctAddr, first); err != nil {
		t.Fatal(err)
	}
	rows, err := s.KVList("comms.sends")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	var r comms.SendRecord
	if err := json.Unmarshal([]byte(rows[0].Value), &r); err != nil {
		t.Fatal(err)
	}
	// As if its answer had been lost an hour ago, and the operator asked.
	r.State, r.At, r.WireAt = comms.SendUnknown, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
	r.No, r.Asked = 1, time.Now().Add(-time.Minute)
	raw, _ := json.Marshal(r)
	if err := s.KVSet("comms.sends", rows[0].Key, string(raw), time.Hour); err != nil {
		t.Fatal(err)
	}
	told, ok := m.ReleaseSend("send again 1", time.Now())
	if !ok {
		t.Fatal("not released")
	}
	if !strings.Contains(told.Target, "lawyer@example.org") {
		return
	}
	subject, body, _ := strings.Cut(told.Text, "\n")
	if _, err := c.SendMail(context.Background(), acctAddr, Outgoing{To: strings.Split(told.Target, ","), Subject: subject, Body: body}); err != nil {
		t.Logf("refused: %v", err)
		return
	}
	t.Errorf("sent to %q, all in To: the hidden copy is shown to dana, and nothing says which it was", told.Target)
}
