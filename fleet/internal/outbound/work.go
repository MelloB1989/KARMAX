package outbound

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// KarmaxWork is KARMAX's record of live work (/api/work), called with the
// operator's token. A fleet task speaks there as a session of kind "fleet"
// whose id is the task's.
type KarmaxWork struct {
	URL    string
	Token  string
	Client *http.Client
}

// Why KARMAX gave no answer that can be used.
var (
	ErrWorkOff      = errors.New("KARMAX says it is off")
	ErrWorkMissing  = errors.New("this KARMAX does not have it yet")
	ErrWorkTooLarge = errors.New("KARMAX's answer is too large")
	ErrWorkNoItem   = errors.New("KARMAX knows no such work item")
	// ErrWorkRefused is an answer that asking again does not change.
	ErrWorkRefused = errors.New("KARMAX refused")
	// ErrWorkAway is no answer at all, or half of one: the call may have been obeyed.
	ErrWorkAway = errors.New("KARMAX does not answer")
	// ErrWorkUnsaid is a 200 that does not say that what was asked is done.
	ErrWorkUnsaid = errors.New("KARMAX's answer does not say that it was done")
)

// WorkAsk is which task asks, and where it works.
type WorkAsk struct {
	Task      string
	Item      string
	Directory string
	Remote    string
	Wait      time.Duration // how long KARMAX may wait for its own memory; 0 is its default
}

// WorkPack is what KARMAX tells a session when it starts.
type WorkPack struct {
	Boundary string `json:"boundary"`
	Item     string `json:"item"`
	State    string `json:"state"`
	Hash     string `json:"hash"`
	Text     string `json:"text"`
}

// WorkOwner is who is doing an item; an empty Kind is nobody.
type WorkOwner struct {
	Kind     string   `json:"kind"`
	Sessions []string `json:"sessions"`
}

// WorkItem is what fleetd reads of an item.
type WorkItem struct {
	ID         string    `json:"id"`
	Boundary   string    `json:"boundary"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`
	Severity   string    `json:"severity"`
	Epoch      int64     `json:"epoch"`
	Rev        int64     `json:"rev"`
	Owner      WorkOwner `json:"owner"`
	JoinedInto string    `json:"joined_into"`
	// DeadOwners counts the owners in a row whose lease ran out.
	DeadOwners int    `json:"dead_owners"`
	NextStep   string `json:"next_step"`
	WaitingFor string `json:"waiting_for"`
	Outcome    string `json:"outcome"`
	Summary    string `json:"summary"`
}

// Live says the item is still being worked on or waits to be.
func (i WorkItem) Live() bool {
	return i.Status == "open" || i.Status == "active" || i.Status == "blocked"
}

// WorkNote is a fact on an item. Event is the id its writer gave it.
type WorkNote struct {
	ID    string `json:"id"`
	Event string `json:"event"`
	Text  string `json:"text"`
	By    string `json:"by"`
}

// WorkView is an item with its live notes.
type WorkView struct {
	Item  WorkItem   `json:"item"`
	Notes []WorkNote `json:"notes"`
}

// maxWorkAnswer bounds an answer: a pack is 9,000 characters, sent twice.
const maxWorkAnswer = 512 << 10

type workBy struct {
	Kind    string `json:"kind"`
	Session string `json:"session"`
	Epoch   int64  `json:"epoch,omitempty"`
}

// fleetTask is a task as the one who acts. KARMAX refuses it once the item is
// no longer at that epoch; 0 is any.
func fleetTask(task string, epoch int64) workBy {
	return workBy{Kind: "fleet", Session: task, Epoch: epoch}
}

func (a WorkAsk) body() map[string]any {
	m := map[string]any{"session": a.Task, "kind": "fleet", "operator": true}
	for k, v := range map[string]string{"item": a.Item, "directory": a.Directory, "remote": a.Remote} {
		if v != "" {
			m[k] = v
		}
	}
	if a.Wait > 0 {
		m["wait_ms"] = a.Wait.Milliseconds()
	}
	return m
}

// Pack is what KARMAX has for a task. The task must be the operator's own:
// it is asked for as theirs.
func (k KarmaxWork) Pack(ctx context.Context, a WorkAsk) (WorkPack, error) {
	var out struct {
		Pack *WorkPack `json:"pack"`
	}
	if err := k.do(ctx, http.MethodPost, "/api/work/pack", a.body(), &out); err != nil {
		return WorkPack{}, err
	}
	if out.Pack == nil {
		return WorkPack{}, errors.New("KARMAX's answer has no pack in it")
	}
	return *out.Pack, nil
}

// Confirm is the receipt: the task was given the pack with this hash.
func (k KarmaxWork) Confirm(ctx context.Context, a WorkAsk, hash string) error {
	m := a.body()
	m["confirm"], m["report"] = hash, true
	var out struct {
		Mode string `json:"mode"`
	}
	err := k.do(ctx, http.MethodPost, "/api/work/pack", m, &out)
	if err == nil && out.Mode != "on" {
		err = ErrWorkUnsaid
	}
	return err
}

// Item reads an item and its notes.
func (k KarmaxWork) Item(ctx context.Context, id string) (WorkView, error) {
	var out WorkView
	err := k.do(ctx, http.MethodGet, "/api/work/items/"+url.PathEscape(id), nil, &out)
	if err == nil && out.Item.ID == "" {
		err = errors.New("KARMAX's answer has no item in it")
	}
	return out, err
}

// Beat says a task is alive, which keeps what it owns, and returns the
// company KARMAX takes its directory and remote to belong to.
func (k KarmaxWork) Beat(ctx context.Context, a WorkAsk) (string, error) {
	var out struct {
		Session struct {
			Session  string `json:"session"`
			Boundary string `json:"boundary"`
		} `json:"session"`
	}
	in := map[string]any{"session": a.Task, "kind": "fleet", "directory": a.Directory, "remote": a.Remote}
	err := k.do(ctx, http.MethodPost, "/api/work/heartbeat", in, &out)
	if err == nil && (out.Session.Session != a.Task || out.Session.Boundary == "") {
		err = ErrWorkUnsaid
	}
	return out.Session.Boundary, err
}

// Claim makes a task the owner of an item, unless someone has it. The item
// comes back either way. An epoch, when not 0, is the only one it is claimed at.
func (k KarmaxWork) Claim(ctx context.Context, item, task string, epoch int64) (bool, WorkItem, error) {
	var out struct {
		Won  bool     `json:"won"`
		Item WorkItem `json:"item"`
	}
	err := k.do(ctx, http.MethodPost, "/api/work/claim", map[string]any{"item": item, "by": fleetTask(task, epoch)}, &out)
	if err == nil && out.Item.ID == "" {
		err = ErrWorkUnsaid
	}
	return out.Won, out.Item, err
}

// Release leaves an item with nobody. KARMAX may obey one who does not own it:
// the caller looks first, and gives the epoch it saw, so that an owner who
// came since is not dropped.
func (k KarmaxWork) Release(ctx context.Context, item, task string, epoch int64) error {
	var out struct {
		Item WorkItem `json:"item"`
	}
	err := k.do(ctx, http.MethodPost, "/api/work/release",
		map[string]any{"item": item, "by": fleetTask(task, epoch), "to": map[string]any{}}, &out)
	if err == nil && out.Item.ID == "" {
		err = ErrWorkUnsaid
	}
	return err
}

// Note puts a fact on an item. KARMAX does not look at event for one it has
// already: the caller does, among Item's notes.
func (k KarmaxWork) Note(ctx context.Context, item, task, event, text string) error {
	var out struct {
		Note WorkNote `json:"note"`
	}
	err := k.do(ctx, http.MethodPost, "/api/work/note",
		map[string]any{"item": item, "event": event, "text": text, "by": fleetTask(task, 0)}, &out)
	if err == nil && (out.Note.ID == "" || out.Note.Event != event) {
		err = ErrWorkUnsaid
	}
	return err
}

func (k KarmaxWork) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(k.URL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Karmax-Client", "fleet")
	if k.Token != "" {
		req.Header.Set("Authorization", "Bearer "+k.Token)
	}
	c := http.Client{Timeout: 15 * time.Second}
	if k.Client != nil {
		c = *k.Client
	}
	// The token goes to KARMAX and nowhere it points to.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrWorkAway, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWorkAnswer+1))
	if err != nil {
		return fmt.Errorf("%w in full: %w", ErrWorkAway, err)
	}
	if len(raw) > maxWorkAnswer {
		return ErrWorkTooLarge
	}
	var said struct {
		Mode  string `json:"mode"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &said) // an error page is not JSON
	switch s := resp.StatusCode; {
	case s == http.StatusNotImplemented:
		return ErrWorkMissing
	case s == http.StatusNotFound && said.Error == "":
		return ErrWorkMissing // a KARMAX without these routes
	case s == http.StatusNotFound:
		return ErrWorkNoItem
	case s == http.StatusBadRequest || s == http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrWorkRefused, clipLine(said.Error, 200))
	case s != http.StatusOK:
		return fmt.Errorf("KARMAX answered %s", resp.Status)
	case said.Mode == "off":
		return ErrWorkOff
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("KARMAX's answer does not read")
	}
	return nil
}

func clipLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
