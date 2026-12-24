package gchat

import (
	"context"
	"sort"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/sources"
)

// Revision is a message as Google Chat holds it now: its current text and
// when it last changed, or that it was deleted and by whom (Chat's
// deletionType: CREATOR, SPACE_OWNER, ADMIN, …; Chat itself decides who may).
type Revision struct {
	Name      string // spaces/…/messages/…
	Sender    string // users/…
	Text      string
	Created   time.Time
	Updated   time.Time
	Deleted   bool
	DeletedBy string
}

// RevisionAPI lists a space's recent messages as they are now, deleted ones
// included. known is false when the path to the account cannot say (it gives
// no edit time or hides deletions): then nothing is learnt, never a guess.
type RevisionAPI interface {
	ChatRevisions(ctx context.Context, account, space string, since time.Time, max int) (revs []Revision, known bool, err error)
}

// Rechecker finds edits and deletions in Google Chat, which delivers neither
// to KARMAX: a bounded re-read of each space's recent messages, after the
// sync's own read. It hands each change on once, in the order made.
type Rechecker struct {
	API     RevisionAPI
	Seen    sources.Seen // remembers the last change handed on per message
	Reviser comms.Reviser
	Window  time.Duration // how far back to look; 48h when zero
	Max     int           // messages per space; 50 when zero
	Now     func() time.Time
}

const deletedMark = "deleted"

// Space re-reads one space (with KARMAX_COMMS_REVISIONS=1).
func (r *Rechecker) Space(ctx context.Context, account, space string) error {
	if r == nil || r.API == nil || r.Reviser == nil || !comms.Revisions() {
		return nil
	}
	window, max, now := r.Window, r.Max, time.Now
	if window <= 0 {
		window = 48 * time.Hour
	}
	if max <= 0 {
		max = 50
	}
	if r.Now != nil {
		now = r.Now
	}
	revs, known, err := r.API.ChatRevisions(ctx, account, space, now().Add(-window), max)
	if err != nil || !known {
		return err
	}
	sort.SliceStable(revs, func(i, j int) bool { return revs[i].Updated.Before(revs[j].Updated) })
	for _, v := range revs {
		key := "rev:" + account + ":" + v.Name
		last, seen, err := r.Seen.Get(r.Seen.Group, key)
		if err != nil {
			return err
		}
		if seen && last == deletedMark {
			continue // nothing follows a deletion
		}
		out := comms.Revised{Service: "gchat", Account: account, Chat: space, MessageID: v.Name, Author: v.Sender, Sent: v.Created}
		mark := ""
		switch {
		case v.Deleted:
			out.Kind, out.By, out.At, mark = comms.RevisionDeleted, v.DeletedBy, v.Updated, deletedMark
		case v.Updated.After(v.Created.Add(time.Second)):
			if t, err := time.Parse(time.RFC3339Nano, last); seen && err == nil && !v.Updated.After(t) {
				continue // handed on already, or older than one that was
			}
			out.Kind, out.Text, out.By, out.At = comms.RevisionEdited, v.Text, v.Sender, v.Updated
			mark = v.Updated.UTC().Format(time.RFC3339Nano)
		default:
			continue
		}
		if err := r.Reviser.Revise(ctx, out); err != nil {
			return err
		}
		if err := r.Seen.Set(r.Seen.Group, key, mark, window*2); err != nil {
			return err
		}
	}
	return nil
}
