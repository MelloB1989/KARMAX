package notify

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func hexMark(c byte) string { return strings.Repeat(string(c), 32) }

func (r *rig) marked(login, name, mark string) fleetapi.NotifyDevice {
	r.t.Helper()
	d, err := r.Register(Device{Login: login}, fleetapi.NotifyRegister{Token: token(name), Platform: "ios", Version: "1.0", Mark: mark})
	if err != nil {
		r.t.Fatal(err)
	}
	return d
}

// marks are the data.mark of each push, by token; a push without one is "-".
func marks(t *testing.T, l []Message) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range l {
		v, ok := m.Data["mark"]
		if !ok {
			out[m.To] = "-"
			continue
		}
		s, _ := v.(string)
		out[m.To] += s
	}
	return out
}

// Each of a person's phones gets its own mark, and nobody else's.
func TestEachPhoneGetsItsOwnMark(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if d := r.marked(ada, "ada", hexMark('a')); d.Mark != hexMark('a') {
		t.Fatalf("the registration's answer: %+v", d)
	}
	r.marked(ada, "ada2", hexMark('b'))
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	r.tell(bob, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	got := marks(t, r.x.take())
	want := map[string]string{token("ada"): hexMark('a'), token("ada2"): hexMark('b'), token("bob"): "-"}
	if len(got) != len(want) {
		t.Fatalf("pushes %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: mark %q, want %q", k, got[k], v)
		}
	}
	// The list of devices names no mark: it is the phone's alone.
	l, err := r.Devices(ada)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(l)
	if strings.Contains(string(b), "mark") || strings.Contains(string(b), hexMark('a')) {
		t.Errorf("devices: %s", b)
	}
}

// Registering again replaces the mark, also with none; a phone that goes to somebody else does not keep it.
func TestRegisteringAgainReplacesTheMark(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.marked(ada, "ada", hexMark('a'))
	r.marked(ada, "ada", hexMark('c'))
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	if got := marks(t, r.x.take()); got[token("ada")] != hexMark('c') {
		t.Fatalf("after a new mark: %v", got)
	}
	if d := r.marked(ada, "ada", ""); d.Mark != "" {
		t.Fatalf("answer without a mark: %+v", d)
	}
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	if got := marks(t, r.x.take()); got[token("ada")] != "-" {
		t.Fatalf("after none: %v", got)
	}
	// Ada's phone, marked, goes to Bob, whose app sends no mark.
	r.marked(ada, "ada", hexMark('d'))
	r.marked(bob, "ada", "")
	r.tell(bob, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	if got := marks(t, r.x.take()); got[token("ada")] != "-" || got[token("bob")] != "-" {
		t.Fatalf("Bob's pushes: %v", got)
	}
}

// No mark: no field, in the push and in the answer, as an older app knows them.
func TestNoMarkIsNoField(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	d := r.marked(ada, "ada", "")
	if b, _ := json.Marshal(d); strings.Contains(string(b), "mark") {
		t.Errorf("answer: %s", b)
	}
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	got := r.x.take()
	if len(got) != 1 {
		t.Fatalf("pushes %+v", got)
	}
	if b, _ := json.Marshal(got[0]); strings.Contains(string(b), "mark") {
		t.Errorf("push: %s", b)
	}
}

// The mark is there whatever a push shows: no content, and several in one.
func TestEveryPushCarriesTheMark(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Content = ContentNone
	r.marked(ada, "ada", hexMark('a'))
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi"})
	got := r.x.take()
	if len(got) != 1 || got[0].Data["mark"] != hexMark('a') || got[0].Title != "There is news for you" || len(got[0].Data) != 2 {
		t.Fatalf("no content: %+v", got)
	}

	r = newRig(t)
	r.Content = ContentFull
	r.marked(ada, "ada", hexMark('a'))
	for _, k := range []string{"approval:1", "approval:2", "approval:3"} {
		r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: k})
	}
	r.step(0)
	got = r.step(bundleFor)
	if len(got) != 1 || got[0].Title != "3 approvals wait" || got[0].Data["mark"] != hexMark('a') || got[0].Data["count"] != float64(3) {
		t.Fatalf("several: %+v", got)
	}
	r.tell(ada, Note{Kind: fleetapi.NotifyMessage, Title: "hi", Link: "/intent/7"})
	got = r.x.take()
	if len(got) != 1 || got[0].Data["mark"] != hexMark('a') || got[0].Data["link"] != "/intent/7" {
		t.Fatalf("one, in full: %+v", got)
	}
}

// A mark is 1 to 64 letters or digits; anything else is refused and nothing is registered.
func TestAMarkIsChecked(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, bad := range []string{strings.Repeat("a", 65), "abc-def", "ab cd", "ab\ncd", "äbc", "abc/../d", "a\"b", "a{b}"} {
		_, err := r.Register(Device{Login: ada}, fleetapi.NotifyRegister{Token: token("ada3"), Platform: "ios", Mark: bad})
		if err == nil || !strings.Contains(err.Error(), "mark") || strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if n := r.devices(ada); n != 1 {
		t.Fatalf("%d devices", n)
	}
	for _, good := range []string{"a", strings.Repeat("Z9", 32), hexMark('f')} {
		if d := r.marked(ada, "ada3", good); d.Mark != good {
			t.Errorf("%q: %+v", good, d)
		}
	}
}
