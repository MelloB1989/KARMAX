package whatsapp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

const groupJID = "120363000000000001@g.us"

func revisionBody(kind, of, content string) string {
	b, _ := json.Marshal(map[string]any{"event": "incoming_message", "payload": map[string]any{
		"chat": map[string]any{"jid": groupJID, "is_group": true},
		"message": map[string]any{"id": "R1", "chat_jid": groupJID, "sender_jid": "15550003333@s.whatsapp.net",
			"content": content, "message_type": kind, kind + "_of": of},
		"source": "whatsapp_event"}})
	return string(b)
}

// wacli's edit and delete for everyone arrive as revisions of the original,
// under the id the original was stored with; an unsigned webhook vouches for
// nobody. With the switch off they are not messages at all.
func TestAnEditAndADeletionArriveAsRevisions(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	w := New("wa", "wacli", "", "", zap.NewNop())
	e := route(t, w, revisionBody("edit", "ORIG1", "meet at 5"))
	if e.Revision.Kind != comms.RevisionEdited || e.Revision.Of != messageKey(groupJID, "ORIG1") || e.Content != "meet at 5" {
		t.Fatalf("edit: %+v", e)
	}
	if !e.SenderUnverified {
		t.Error("an edit through an unsigned webhook was not marked unverified")
	}
	d := route(t, w, revisionBody("revoke", "ORIG2", ""))
	if d.Revision.Kind != comms.RevisionDeleted || d.Revision.Of != messageKey(groupJID, "ORIG2") {
		t.Fatalf("deletion: %+v", d)
	}

	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	var env wacliWebhookEnvelope
	_ = json.Unmarshal([]byte(revisionBody("edit", "ORIG1", "meet at 5")), &env)
	if got := w.routeEventDone(env, nil); got != routeDropped {
		t.Fatalf("switch off: an edit was routed (%v), want dropped as before", got)
	}
}

// A group's roster and admins come from wacli's group info, once per TTL; a
// direct chat has none.
func TestAGroupsRosterComesFromWacli(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "wacli")
	script := "#!/bin/sh\necho x >> " + calls + "\n" + `echo '{"group":{"jid":"` + groupJID + `","participants":[` +
		`{"jid":"15550003333@s.whatsapp.net","is_admin":false},{"jid":"15550004444@s.whatsapp.net","is_admin":true}]}}'` + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w := New("wa", bin, "", "", zap.NewNop())
	for i := 0; i < 2; i++ {
		m, known, err := w.Members(context.Background(), groupJID)
		if err != nil || !known || len(m.People) != 2 || len(m.Admins) != 1 || m.Admins[0] != normalizeJID("15550004444@s.whatsapp.net") {
			t.Fatalf("members %+v known %v err %v", m, known, err)
		}
	}
	if raw, _ := os.ReadFile(calls); len(raw) != 2 {
		t.Fatalf("wacli asked %d times, want once", len(raw)/2)
	}
	if _, known, _ := w.Members(context.Background(), "15550003333@s.whatsapp.net"); known {
		t.Fatal("a direct chat has a roster")
	}
}
