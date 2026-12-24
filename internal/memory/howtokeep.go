package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
)

// What KARMAX keeps in its own database about how-tos: who is writing one now,
// what each document last said, what waits for the operator's yes, and the
// versions that can be brought back. The commands of `karmax memory howtos`
// only read these and leave an answer; the running KARMAX acts on it.

func howtoGroup(namespace, what string) string { return "howtos-" + what + ":" + namespace }

func (m *Manager) howtoGroup(what string) string { return howtoGroup(m.namespace, what) }

const (
	// howtoLockFor outlives the longest write: two questions to the judge and
	// the reads around them.
	howtoLockFor  = 5 * time.Minute
	howtoLockWait = 2 * time.Minute
)

// lockHowtos has one how-to at a time looked up and written, in this process
// and in any other on the same database.
func (m *Manager) lockHowtos(ctx context.Context, remote *gitloomBackend) (unlock func(), err error) {
	m.deciding.Lock()
	group, me := m.howtoGroup("lock"), uuid.New().String()
	until := time.Now().Add(howtoLockWait)
	for {
		won, _, err := m.db.KVClaim(group, "write", me, howtoLockFor)
		if err == nil && won {
			break
		}
		if err == nil && time.Now().After(until) {
			err = errors.New("memory: another KARMAX has been writing a how-to for too long; try again")
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		if err != nil {
			m.deciding.Unlock()
			return nil, err
		}
	}
	if out := remote.queueing(); out != nil { // the other may have queued something
		out.some.Store(true)
		out.changed()
	}
	return func() {
		defer m.deciding.Unlock()
		if who, ok, err := m.db.KVGet(group, "write"); err == nil && ok && who == me {
			_ = m.db.KVDelete(group, "write") // it lapses by itself
		}
	}, nil
}

// howtoVersion is what a document said when this database last wrote it.
type howtoVersion struct {
	Path string `json:"path"`
	Text string `json:"text"`
	// Said is when it was told and Wrote when it was written, in Unix
	// milliseconds.
	Said  int64 `json:"said"`
	Wrote int64 `json:"wrote"`
}

func (m *Manager) howtoVersion(path string) (v howtoVersion, known bool, err error) {
	raw, ok, err := m.db.KVGet(m.howtoGroup("version"), shortHash(path))
	if err != nil || !ok {
		return v, false, err
	}
	return v, true, json.Unmarshal([]byte(raw), &v)
}

func (m *Manager) setHowtoVersion(v howtoVersion) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return m.db.KVSet(m.howtoGroup("version"), shortHash(v.Path), string(raw), 0)
}

// saidAgain records that what a document says was said later too, so that a
// telling from between the two does not replace it.
func (m *Manager) saidAgain(path, text string, at time.Time) error {
	v, known, err := m.howtoVersion(path)
	if err != nil || known && at.UnixMilli() <= v.Said {
		return err
	}
	if !known {
		v = howtoVersion{Path: path, Text: text}
	}
	v.Said = at.UnixMilli()
	return m.setHowtoVersion(v)
}

// howtoSettles is how long the store may go on showing what a document said
// before a write.
const howtoSettles = 15 * time.Minute

// howtoNow is what a document says, or will once the store has caught up with
// what any KARMAX on this database wrote.
func (m *Manager) howtoNow(ctx context.Context, remote *gitloomBackend, path string) (string, error) {
	text, err := remote.howtoText(ctx, path)
	if err != nil {
		return "", err
	}
	last, known, err := m.howtoVersion(path)
	if err != nil || !known || factHash(last.Text) == factHash(text) || time.Since(time.UnixMilli(last.Wrote)) > howtoSettles {
		return text, err
	}
	// One that was forgotten since has no source left.
	from, err := m.factSources([]string{path})
	if err != nil || len(from[docKey(m.namespace, path)][factHash(last.Text)]) == 0 {
		return text, err
	}
	return last.Text, nil
}

// HeldHowto is a how-to that is not in use until the operator says yes.
type HeldHowto struct {
	ID    string `json:"id"`
	Howto Howto  `json:"howto"`
	Why   string `json:"why"`
	// Path is the document it would replace, "" for one of its own.
	Path string    `json:"path,omitempty"`
	At   time.Time `json:"at"`
	// Yes is the operator's answer; a no removes it.
	Yes bool `json:"yes,omitempty"`
	// Told: the operator has been told that it waits.
	Told bool `json:"told,omitempty"`

	Tags       []string `json:"tags,omitempty"`
	Importance int      `json:"importance,omitempty"`
	Said       int64    `json:"said"`
	Source     Source   `json:"source"`
}

func setHeldHowto(db *store.Store, namespace string, h HeldHowto) error {
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	return db.KVSet(howtoGroup(namespace, "held"), h.ID, string(raw), 0)
}

// holdHowto keeps a how-to for the operator and returns the error that says
// so.
func (m *Manager) holdHowto(h Howto, e MemoryEntry, path, why string) error {
	held := HeldHowto{ID: shortHash(h.Text(), path, e.Source.audience(), e.Source.Boundary)[:8], Howto: h, Why: why, Path: path,
		At: time.Now(), Tags: e.Tags, Importance: e.Importance, Said: saidAt(e).UnixMilli(), Source: e.Source}
	if _, there, err := m.db.KVGet(m.howtoGroup("held"), held.ID); err != nil {
		return err
	} else if !there {
		if err := setHeldHowto(m.db, m.namespace, held); err != nil {
			return err
		}
	}
	return &HowtoError{Why: why, Held: held.ID}
}

// HeldHowtos are the how-tos that wait for the operator, the oldest first.
func HeldHowtos(db *store.Store, namespace string) ([]HeldHowto, error) {
	rows, err := db.KVList(howtoGroup(namespace, "held"))
	if err != nil {
		return nil, err
	}
	out := make([]HeldHowto, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal([]byte(r.Value), &out[i]); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b HeldHowto) int { return a.At.Compare(b.At) })
	return out, nil
}

// NewlyHeldHowtos are those that wait and that the operator has not been told
// of; each is returned once.
func (m *Manager) NewlyHeldHowtos() (out []HeldHowto, err error) {
	held, err := HeldHowtos(m.db, m.namespace)
	for _, h := range held {
		if h.Told || h.Yes {
			continue
		}
		h.Told = true
		if err := setHeldHowto(m.db, m.namespace, h); err != nil {
			return out, err
		}
		out = append(out, h)
	}
	return out, err
}

// AnswerHowto records the operator's yes, on which the running KARMAX acts, or
// drops the how-to.
func AnswerHowto(db *store.Store, namespace, id string, yes bool) error {
	held, err := HeldHowtos(db, namespace)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(held, func(h HeldHowto) bool { return h.ID == id })
	if i < 0 {
		return fmt.Errorf("no how-to waits under %q", id)
	}
	if !yes {
		return db.KVDelete(howtoGroup(namespace, "held"), id)
	}
	held[i].Yes = true
	return setHeldHowto(db, namespace, held[i])
}

// HowtoVersion is what a how-to said before one change.
type HowtoVersion struct {
	ID, Text, Why string
	Until         time.Time
}

// HowtoVersions are the versions of a how-to before the one in use, the newest
// first.
func HowtoVersions(db *store.Store, namespace, path string) ([]HowtoVersion, error) {
	rows, err := db.MemoryHistory(docKey(namespace, path), 100)
	var out []HowtoVersion
	for _, r := range rows {
		if strings.TrimSpace(r.Old) != "" {
			out = append(out, HowtoVersion{ID: r.ID, Text: r.Old, Why: r.Why, Until: time.UnixMilli(r.At)})
		}
	}
	return out, err
}

type howtoRestore struct {
	Path    string `json:"path"`
	Version string `json:"version"`
}

// RestoreHowto asks the running KARMAX to put a version of a how-to back. What
// it says now becomes a version like the others. version may be the start of
// an id.
func RestoreHowto(db *store.Store, namespace, path, version string) error {
	all, err := HowtoVersions(db, namespace, path)
	if err != nil {
		return err
	}
	var ids []string
	for _, v := range all {
		if version != "" && strings.HasPrefix(v.ID, version) {
			ids = append(ids, v.ID)
		}
	}
	if len(ids) != 1 {
		return fmt.Errorf("%d versions of %s are called %q; `karmax memory howtos versions %s` lists them", len(ids), path, version, path)
	}
	raw, err := json.Marshal(howtoRestore{path, ids[0]})
	if err != nil {
		return err
	}
	return db.KVSet(howtoGroup(namespace, "restore"), shortHash(path), string(raw), 0)
}

// AnsweredHowtos does what the operator has answered: writes the how-tos they
// said yes to, and puts back the versions they asked for. An answer stays until
// it is done.
func (m *Manager) AnsweredHowtos(ctx context.Context) (done int, err error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if !HowtosFromEnv() || remote == nil {
		return 0, nil
	}
	held, err := HeldHowtos(m.db, m.namespace)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, h := range held {
		if !h.Yes {
			continue
		}
		if err := m.agreedHowto(ctx, remote, h); err != nil {
			errs = append(errs, err)
			continue
		}
		done++
		errs = append(errs, m.db.KVDelete(m.howtoGroup("held"), h.ID))
	}
	rows, err := m.db.KVList(m.howtoGroup("restore"))
	errs = append(errs, err)
	for _, r := range rows {
		var want howtoRestore
		if err := json.Unmarshal([]byte(r.Value), &want); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := m.restoreHowto(ctx, remote, want); err != nil {
			errs = append(errs, err)
			continue
		}
		done++
		errs = append(errs, m.db.KVDelete(m.howtoGroup("restore"), r.Key))
	}
	return done, errors.Join(errs...)
}

func (m *Manager) agreedHowto(ctx context.Context, remote *gitloomBackend, h HeldHowto) error {
	e := MemoryEntry{Role: "system", Tags: h.Tags, Importance: h.Importance, OccurredAt: time.UnixMilli(h.Said), Source: h.Source}
	if h.Path == "" {
		_, err := m.saveHowto(ctx, h.Howto, e, true)
		return err
	}
	unlock, err := m.lockHowtos(ctx, remote)
	if err != nil {
		return err
	}
	defer unlock()
	text, err := m.howtoNow(ctx, remote, h.Path)
	if err != nil {
		return err
	}
	if text == "" { // forgotten since
		_, err := m.putHowto(ctx, remote, h.Path, h.Howto.text("", false), h.Howto.cues(), nil, e, "first told")
		return err
	}
	from, err := m.howtoSource(h.Path, text)
	if err != nil {
		return err
	}
	_, err = m.takeHowto(ctx, remote, h.Howto, &heldHowto{path: h.Path, text: text, from: from}, e, true)
	return err
}

func (m *Manager) restoreHowto(ctx context.Context, remote *gitloomBackend, want howtoRestore) error {
	unlock, err := m.lockHowtos(ctx, remote)
	if err != nil {
		return err
	}
	defer unlock()
	rows, err := m.db.MemoryHistory(docKey(m.namespace, want.Path), 100)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rows, func(r store.MemoryHistoryRow) bool { return r.ID == want.Version })
	if i < 0 {
		return nil // no longer kept; asking again would not help
	}
	old := rows[i].Old
	now, err := m.howtoNow(ctx, remote, want.Path)
	if err != nil || factHash(now) == factHash(old) {
		return err
	}
	// It is told by whoever told it then; nobody known, when the row is gone.
	src := Source{Audience: AudienceOperator}
	if rows[i].Why == whyHeardLater {
		_ = json.Unmarshal([]byte(rows[i].Source), &src)
	} else if j := slices.IndexFunc(rows, func(r store.MemoryHistoryRow) bool { return factHash(r.New) == factHash(old) }); j >= 0 {
		_ = json.Unmarshal([]byte(rows[j].Source), &src)
	}
	_, err = m.putHowto(ctx, remote, want.Path, old, parseHowto(old).cues(), textsOf(now),
		MemoryEntry{Role: "system", OccurredAt: time.Now(), Source: src}, "brought back")
	return err
}

// whyHeardLater is the history of a telling older than the document, which was
// not taken.
const whyHeardLater = "an earlier telling, heard later"
