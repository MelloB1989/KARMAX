package comms

import (
	"errors"
	"testing"
	"time"
)

func TestOffDump(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for _, durable := range []bool{false, true} {
		chs, s, _ := accountsManager(t, durable, "acct-a")
		ch := chs[0]
		mk := func(id, by, text string, kind RevisionKind, of string, at int) Message {
			return Message{ID: id, ChannelID: "C1", SenderID: by, Direction: Inbound, Content: text,
				Timestamp: base.Add(time.Duration(at) * time.Minute), Revision: Revision{Kind: kind, Of: of}}
		}
		for _, m := range []Message{
			mk("m1", "ana", "at 4", "", "", 1), mk("e1", "ana", "at 5", RevisionEdited, "m1", 2),
			mk("e0", "ana", "at 3", RevisionEdited, "m1", 1), mk("x1", "raj", "stranger", RevisionEdited, "m1", 3),
			mk("d1", "ana", "[deleted] at 5", RevisionDeleted, "m1", 4), mk("d1", "ana", "[deleted] at 5", RevisionDeleted, "m1", 4),
			mk("d2", "ana", "[deleted] z", RevisionDeleted, "m2", 4), mk("m2", "ana", "z", "", "", 1),
			mk("m2", "ana", "z", "", "", 1), mk("e3", "ana", "early", RevisionEdited, "m3", 5), mk("m3", "ana", "late", "", "", 1),
		} {
			t.Logf("ROW ack %s %v", m.ID, handledBy(ch, m))
		}
		mgr := defaultManager.Load()
		for _, txt := range []string{"hello there", "hello there", "something else entirely"} {
			t.Logf("ROW send %v", mgr.Send("acct-a", "C9", txt))
		}
		ch.sendErr = errors.New("boom")
		t.Logf("ROW send %v", mgr.Send("acct-a", "C9", "never arrives at all"))
		ch.sendErr = nil
		t.Logf("ROW send %v", mgr.Send("acct-a", "C9", "never arrives at all"))
		for _, q := range []string{
			`SELECT channel_id||'|'||sender_id||'|'||direction||'|'||content||'|'||metadata||'|'||CASE direction WHEN 'inbound' THEN id||created_at ELSE '' END FROM channel_messages ORDER BY rowid`,
			`SELECT grp||'|'||key||'|'||value FROM kv_memory ORDER BY grp,key`} {
			rows, err := s.DB().Query(q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var v string
				_ = rows.Scan(&v)
				t.Logf("ROW db %s", v)
			}
			rows.Close()
		}
		t.Logf("ROW events %d", inboundEvents(t, s))
	}
}
