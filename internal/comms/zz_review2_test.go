package comms

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

func durableRig(t *testing.T) (*fakeChannel, *store.Store, *reviserLog) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	chs, s, _ := accountsManager(t, true, "acct-a")
	log := &reviserLog{}
	defaultManager.Load().SetReviser(log)
	return chs[0], s, log
}

func TestYDurableHeldThenSaveFails(t *testing.T) {
	for _, kind := range []string{"delete", "edit"} {
		ch, s, log := durableRig(t)
		if kind == "delete" {
			deliverAll(t, ch, deletion("d1", "m1", "ana", 2*time.Minute))
		} else {
			deliverAll(t, ch, edit("e1", "m1", "ana", "at 5", 2*time.Minute))
		}
		mustExec(t, s, `CREATE TRIGGER lk BEFORE INSERT ON channel_messages BEGIN SELECT RAISE(FAIL,'database is locked'); END`)
		err := handledBy(ch, said("m1", "ana", "pin 1234", time.Minute))
		mustExec(t, s, `DROP TRIGGER lk`)
		err2 := handledBy(ch, said("m1", "ana", "pin 1234", time.Minute))
		t.Logf("%s: first ack=%v, second ack=%v, stored %q, told %d", kind, err, err2, storedText(t, s, "m1"), len(log.all()))
	}
}

// Crash after the deletion's record is stored, before the words are blanked: with the pending mark as the code leaves it.
func TestYDurableDeletionCrash(t *testing.T) {
	for _, durable := range []bool{false, true} {
		t.Setenv("KARMAX_COMMS_REVISIONS", "1")
		chs, s, _ := accountsManager(t, durable, "acct-a")
		ch, m := chs[0], defaultManager.Load()
		log := &reviserLog{}
		m.SetReviser(log)
		deliverAll(t, ch, said("m1", "ana", "pin 1234", time.Minute))
		d := deletion("d1", "m1", "ana", 2*time.Minute)
		if durable {
			_ = s.KVSet(pendingGroup, InboundEventID(ch.ID(), d.ID), "1", pendingTTL)
		}
		_ = s.SaveChannelMessage(store.StoredChannelMessage{ID: m.storedMessageID(ch.ID(), d), ChannelID: "C1", ChannelType: "slack",
			SenderID: "ana", Direction: "inbound", Content: revisedContent(d), CreatedAt: d.Timestamp})
		err := handledBy(ch, d)
		t.Logf("durable=%v: redelivered ack=%v stored %q told %d", durable, err, storedText(t, s, "m1"), len(log.all()))
	}
}

// Retry loop holds a deletion just as its message is stored.
func TestYHeldAfterArrival(t *testing.T) {
	ch, s, _ := revisionRig(t)
	m := defaultManager.Load()
	lost := 0
	for i := 0; i < 300; i++ {
		id := "h" + time.Duration(i).String()
		_ = m.owe(ch, deletion("d"+id, id, "ana", 2*time.Minute), errRig)
		done := make(chan struct{})
		go func() { m.retryRevisions(); close(done) }()
		time.Sleep(time.Duration(i%20) * 50 * time.Microsecond)
		_ = handledBy(ch, said(id, "ana", "pin 1234", time.Minute))
		<-done
		if r, _, _ := s.ChannelMessageByID("C1", []string{"acct-a/" + id}); r.Content == "pin 1234" {
			lost++
		}
	}
	t.Logf("deletion lost %d of 300", lost)
}

var errRig = errStr("x")

type errStr string

func (e errStr) Error() string { return string(e) }
