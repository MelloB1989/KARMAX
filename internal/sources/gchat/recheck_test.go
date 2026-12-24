package gchat

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
)

type fakeRevisions struct{ revs []Revision }

func (f *fakeRevisions) ChatRevisions(context.Context, string, string, time.Time, int) ([]Revision, bool, error) {
	return f.revs, true, nil
}

type toldLog []comms.Revised

func (l *toldLog) Revise(_ context.Context, r comms.Revised) error { *l = append(*l, r); return nil }

func recheckRig(t *testing.T) (*Rechecker, *fakeRevisions, *toldLog) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	kv := map[string]string{}
	seen := sources.Seen{Group: "gchat-rev",
		Get: func(_, k string) (string, bool, error) { v, ok := kv[k]; return v, ok, nil },
		Set: func(_, k, v string, _ time.Duration) error { kv[k] = v; return nil }}
	api, told := &fakeRevisions{}, &toldLog{}
	return &Rechecker{API: api, Seen: seen, Reviser: told, Now: func() time.Time { return t0.Add(time.Hour) }}, api, told
}

func rev(name, text string, edited time.Duration) Revision {
	return Revision{Name: name, Sender: "users/300", Text: text, Created: t0, Updated: t0.Add(edited)}
}

// An edit is handed on once, and only a later one after it: the same re-read
// again, or an older state read after a newer one, changes nothing.
func TestARecheckHandsOnEachEditOnceInOrder(t *testing.T) {
	r, api, told := recheckRig(t)
	api.revs = []Revision{rev("spaces/S1/messages/m1", "meet at 6", 3*time.Minute), rev("spaces/S1/messages/m2", "unchanged", 0)}
	for i := 0; i < 2; i++ {
		if err := r.Space(context.Background(), "acct", "spaces/S1"); err != nil {
			t.Fatal(err)
		}
	}
	api.revs = []Revision{rev("spaces/S1/messages/m1", "meet at 5", 2*time.Minute)} // an older read
	_ = r.Space(context.Background(), "acct", "spaces/S1")
	if len(*told) != 1 || (*told)[0].Text != "meet at 6" || (*told)[0].Kind != comms.RevisionEdited {
		t.Fatalf("told %+v, want the edit to 6 once", *told)
	}
}

// A deletion is handed on once, with who deleted it, and nothing after it.
func TestARecheckHandsOnADeletionOnce(t *testing.T) {
	r, api, told := recheckRig(t)
	gone := rev("spaces/S1/messages/m1", "", 4*time.Minute)
	gone.Deleted, gone.DeletedBy = true, "CREATOR"
	api.revs = []Revision{gone}
	_ = r.Space(context.Background(), "acct", "spaces/S1")
	api.revs = []Revision{gone, rev("spaces/S1/messages/m1", "meet at 7", 5*time.Minute)}
	_ = r.Space(context.Background(), "acct", "spaces/S1")
	if len(*told) != 1 || (*told)[0].Kind != comms.RevisionDeleted || (*told)[0].By != "CREATOR" {
		t.Fatalf("told %+v", *told)
	}
}

// With the switch off the re-read asks nothing.
func TestARecheckIsOffWithoutTheSwitch(t *testing.T) {
	r, api, told := recheckRig(t)
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	api.revs = []Revision{rev("spaces/S1/messages/m1", "meet at 6", 3*time.Minute)}
	_ = r.Space(context.Background(), "acct", "spaces/S1")
	if len(*told) != 0 {
		t.Fatalf("told %+v", *told)
	}
}
