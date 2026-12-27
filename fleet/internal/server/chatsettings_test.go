package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// setDesk is chatFake with settings of its sessions.
type setDesk struct {
	*chatFake
	set   fleetapi.ChatSettings
	err   error
	reads int
}

func (d *setDesk) Settings(context.Context, string, string) (fleetapi.ChatSettings, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.reads++
	return d.set, d.err
}

func (d *setDesk) is(model, effort string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.set, d.err = fleetapi.ChatSettings{Model: &fleetapi.ChatModel{ID: model, Label: strings.ToUpper(model)}, Effort: effort}, err
}

func TestSettingsAreToldWhenTheyChange(t *testing.T) {
	t.Parallel()
	d := &setDesk{chatFake: newChatRig(t).f}
	d.is("m1", "high", nil)
	rec := httptest.NewRecorder()
	e := newEvents(rec, func() error { return nil })
	s := fleetapi.DeskSession{Name: "chat-out", Claude: "claude-out"}
	may := &fleetapi.ChatMay{Models: []fleetapi.ChatMayModel{{ChatModel: fleetapi.ChatModel{ID: "m2", Label: "M2"}, Efforts: []string{"low"}}}}
	var set streamSettings
	round := func(may *fleetapi.ChatMay) string {
		t.Helper()
		set.look(t.Context(), d, s, true)
		for end := time.Now().Add(5 * time.Second); set.read != nil && len(set.read) == 0; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("not read")
			}
		}
		set.look(t.Context(), d, s, false)
		rec.Body.Reset()
		if err := set.tell(e, may); err != nil {
			t.Fatal(err)
		}
		return rec.Body.String()
	}
	if got := round(nil); got != "" {
		t.Errorf("to one who may not switch: %q", got)
	}
	want := "event: settings\ndata: " + `{"model":{"id":"m1","label":"M1"},"effort":"high","may":{"models":[{"id":"m2","label":"M2","efforts":["low"]}]}}` + "\n\n"
	if got := round(may); got != want {
		t.Errorf("at first: %q", got)
	}
	if got := round(may); got != "" {
		t.Errorf("the same again: %q", got)
	}
	d.is("m2", "low", nil)
	if got := round(may); !strings.Contains(got, `"id":"m2","label":"M2"},"effort":"low"`) {
		t.Errorf("a switch: %q", got)
	}
	d.is("", "", errors.New("no answer"))
	if got := round(may); got != "" {
		t.Errorf("a failed read: %q", got)
	}
}

// All who see a session see what it runs with; the cached answer carries nobody's May.
func TestTheListHasTheSettings(t *testing.T) {
	t.Parallel()
	d := &setDesk{chatFake: newChatRig(t).f}
	d.write("claude-out", userLine("u1", "hi")) // the fake has an error for none
	d.is("m1", "high", nil)
	a := agentChats{last: &lastSaid{}}
	s := fleetapi.DeskSession{Name: "chat-out", Command: "claude", Claude: "claude-out", Running: true}
	one := func() string {
		b, _ := json.Marshal(a.sessions(t.Context(), d, chatRights{}, s)[0].Settings)
		return string(b)
	}
	if got := one(); got != `{"model":{"id":"m1","label":"M1"},"effort":"high"}` {
		t.Errorf("%s", got)
	}
	d.is("m2", "low", nil)
	one()
	if d.reads != 1 {
		t.Errorf("read %d times at once", d.reads)
	}
	a.last.forget("claude-out")
	if got := one(); !strings.Contains(got, `"m2"`) {
		t.Errorf("after a switch: %s", got)
	}
	a.last, d.err = &lastSaid{}, errors.New("no answer")
	if got := one(); got != "null" {
		t.Errorf("not known: %s", got)
	}
}

// A session that has gone on is read anew at once: a list never shows its question beside words from before it.
func TestTheListsLastWordsGoWithTheStatus(t *testing.T) {
	t.Parallel()
	d := &setDesk{chatFake: newChatRig(t).f}
	d.write("claude-out", userLine("u1", "hi"))
	a := agentChats{last: &lastSaid{}}
	s := fleetapi.DeskSession{Name: "chat-out", Command: "claude", Claude: "claude-out", Running: true, Status: fleetapi.StatusIdle}
	is := func(want string) {
		t.Helper()
		if got := a.sessions(t.Context(), d, chatRights{}, s)[0].Last; got == nil || got.Text != want {
			t.Errorf("last %+v, want %q", got, want)
		}
	}
	is("hi")
	d.write("claude-out", userLine("u2", "one"))
	is("hi") // nothing says it went on: read again after lastFor
	s.Status, s.AskedAt = fleetapi.StatusWaiting, time.Unix(1, 0)
	is("one")
	d.write("claude-out", userLine("u3", "two"))
	s.AskedAt = time.Unix(2, 0) // the next question
	is("two")
}
