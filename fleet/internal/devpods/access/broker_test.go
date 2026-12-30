package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

const (
	token = "ghp_madeUpForTests0123456789abcdefghijkl"
	other = "ghp_anotherMadeUpOne0123456789abcdefghij"
)

var github = []devpods.Offered{{Kind: devpods.GitHub}}

type event struct {
	name string
	data any
}

type fixture struct {
	*Broker
	mu     sync.Mutex
	events []event
	kept   []devpods.Record
}

// newFixture has chat "a" of ann's and chat "b" of bob's.
func newFixture() *fixture {
	f := &fixture{}
	f.Broker = New(time.Now, func(_ string, r devpods.Record) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.kept = append(f.kept, r)
	})
	f.Owner = func(chat string) string { return map[string]string{"a": "ann", "b": "bob"}[chat] }
	f.Notify = func(_, name string, data any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event{name, data})
	}
	return f
}

type result struct {
	values map[string]string
	until  time.Time
	err    error
}

// start asks in the background and waits until the request is open or refused.
func (f *fixture) start(ctx context.Context, chat, kind, name string) chan result {
	out := make(chan result, 1)
	go func() {
		v, until, err := f.Ask(ctx, chat, kind, name)
		out <- result{v, until, err}
	}()
	synctest.Wait()
	return out
}

func (f *fixture) openID(t *testing.T, chat string) string {
	t.Helper()
	open := f.Access(chat).Open
	if len(open) != 1 {
		t.Fatalf("%d requests are open, want 1", len(open))
	}
	return open[0].ID
}

func is(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func refused(t *testing.T, r result, part string) {
	t.Helper()
	var no *Refusal
	if !errors.As(r.err, &no) || !strings.Contains(no.Reason, part) {
		t.Fatalf("got %v, want a refusal with %q", r.err, part)
	}
}

func values(v string) devpods.Answer {
	return devpods.Answer{Values: map[string]string{"token": v}}
}

func TestOnlyAConnectedClientOfTheOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		refused(t, <-f.start(t.Context(), "a", "github", ""), "not connected")
		is(t, f.Offer("a", "ann", github), ErrNoClient)

		// Bob's stream on Ann's chat counts for nothing.
		defer f.Connect("a", "bob", "pc2")()
		is(t, f.Offer("a", "bob", github), ErrNoClient)
		is(t, f.Offer("a", "ann", github), ErrNoClient)
		if f.Access("a").Client {
			t.Fatal("a stranger's stream is a client")
		}

		leave := f.Connect("a", "ann", "pc1")
		refused(t, <-f.start(t.Context(), "a", "github", ""), "does not offer github")
		if err := f.Offer("a", "ann", github); err != nil {
			t.Fatal(err)
		}
		got := f.start(t.Context(), "a", "github", "")
		id := f.openID(t, "a")
		defer f.Connect("b", "bob", "pc2")()
		is(t, f.Answer("a", "bob", id, values(other)), ErrNoClient)
		is(t, f.Answer("a", "", id, values(other)), ErrNoClient)
		is(t, f.Answer("b", "bob", id, values(other)), ErrOver)
		leave()
		is(t, f.Answer("a", "ann", id, values(other)), ErrNoClient)
		if len(f.Access("a").Offer.Access) != 0 {
			t.Fatal("the offer outlived the last client")
		}
		// The client is back within the time: it may answer still.
		defer f.Connect("a", "ann", "pc1")()
		if err := f.Answer("a", "ann", id, values(token)); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r.err != nil || r.values["token"] != token {
			t.Fatalf("not the answer: %v", r.err)
		}
	})
}

func TestWithoutOwnerNobodyIsAsked(t *testing.T) {
	b := New(time.Now, nil)
	defer b.Connect("a", "", "")()
	is(t, b.Offer("a", "", github), ErrNoClient)
}

func TestTheFirstAnswerCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		defer f.Connect("a", "ann", "pc2")()
		_ = f.Offer("a", "ann", github)
		got := f.start(t.Context(), "a", "github", "")
		id := f.openID(t, "a")
		errs := make(chan error, 20)
		for range 20 {
			go func() { errs <- f.AnswerFrom("a", "ann", "pc2", id, values(token)) }()
		}
		taken := 0
		for range 20 {
			if err := <-errs; err == nil {
				taken++
			} else {
				is(t, err, ErrOver)
			}
		}
		if r := <-got; taken != 1 || r.err != nil {
			t.Fatalf("%d answers were taken, %v", taken, r.err)
		}
		synctest.Wait()
		if len(f.events) != 2 || f.events[0].name != devpods.EventAccess || !reflect.DeepEqual(f.events[1], event{devpods.EventAccessOver, devpods.Over{ID: id, How: devpods.Answered}}) {
			t.Fatalf("events: %v", f.events)
		}
		if r := f.kept[0]; len(f.kept) != 1 || r.Login != "ann" || r.Device != "pc2" || r.Kind != "github" || r.How != devpods.Answered || r.Until == nil {
			t.Fatalf("record: %+v", f.kept)
		}
	})
}

func TestLateAfter120Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		start := time.Now()
		got := f.start(t.Context(), "a", "github", "")
		id := f.openID(t, "a")
		refused(t, <-got, "in time")
		if d := time.Since(start); d != 120*time.Second {
			t.Fatalf("it waited %v", d)
		}
		is(t, f.Answer("a", "ann", id, values(token)), ErrOver)
		if how := f.Access("a").Record[0].How; how != devpods.Late {
			t.Fatal(how)
		}
	})
}

func TestTheDevpodAsksNoMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		ctx, cancel := context.WithCancel(t.Context())
		got := f.start(ctx, "a", "github", "")
		id := f.openID(t, "a")
		cancel()
		is(t, (<-got).err, context.Canceled)
		is(t, f.Answer("a", "ann", id, values(token)), ErrOver)
		if how := f.Access("a").Record[0].How; how != devpods.Gone {
			t.Fatal(how)
		}
	})
}

func TestRefusedByPersonOrByANewOffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		got := f.start(t.Context(), "a", "github", "")
		is(t, f.Answer("a", "ann", f.openID(t, "a"), devpods.Answer{Refuse: "two\nlines"}), ErrBad)
		is(t, f.Answer("a", "ann", f.openID(t, "a"), devpods.Answer{Refuse: strings.Repeat("x", 201)}), ErrBad)
		if err := f.Answer("a", "ann", f.openID(t, "a"), devpods.Answer{Refuse: "not today"}); err != nil {
			t.Fatal(err)
		}
		refused(t, <-got, "not today")
		got = f.start(t.Context(), "a", "github", "")
		if err := f.Offer("a", "ann", nil); err != nil {
			t.Fatal(err)
		}
		refused(t, <-got, "does not offer")
	})
}

func TestWhatAnAnswerMayBe(t *testing.T) {
	now := time.Now()
	in := func(d time.Duration) *time.Time { u := now.Add(d); return &u }
	aws := map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": "made/up+secret/for0tests1234567890abcdef", "session_token": strings.Repeat("madeUpSession", 20)}
	for _, c := range []struct {
		name  string
		kind  string
		a     devpods.Answer
		until time.Duration // 0: not taken
	}{
		{"a token has an hour", "github", values(token), time.Hour},
		{"or less", "github", devpods.Answer{Values: values(token).Values, Expires: in(time.Minute)}, time.Minute},
		{"never more", "aws", devpods.Answer{Values: aws, Expires: in(12 * time.Hour)}, time.Hour},
		{"aws needs expires", "aws", devpods.Answer{Values: aws}, 0},
		{"google needs expires", "google", values(token), 0},
		{"google an hour at most", "google", devpods.Answer{Values: values(token).Values, Expires: in(2 * time.Hour)}, time.Hour},
		{"expired", "aws", devpods.Answer{Values: aws, Expires: in(0)}, 0},
		{"other values", "aws", devpods.Answer{Values: values(token).Values, Expires: in(time.Minute)}, 0},
		{"one too many", "github", devpods.Answer{Values: map[string]string{"token": token, "more": token}}, 0},
		{"none", "github", devpods.Answer{}, 0},
		{"too short to mask", "github", values("short"), 0},
		{"a line end", "github", values(token + "\nhost=example.com"), 0},
	} {
		v, until, err := checkAnswer(c.kind, c.a, now)
		if c.until == 0 {
			if !errors.Is(err, ErrBad) || v != nil {
				t.Errorf("%s: taken, %v", c.name, err)
			}
			if err != nil && (strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "short to")) {
				t.Errorf("%s: a value is in the error", c.name)
			}
		} else if err != nil || !until.Equal(now.Add(c.until)) {
			t.Errorf("%s: %v until %v", c.name, err, until)
		}
	}
}

func TestWhatAnOfferMayBe(t *testing.T) {
	for _, bad := range [][]devpods.Offered{
		{{Kind: "unknown"}},
		{{Kind: "aws"}},
		{{Kind: "github", Name: "x"}},
		{{Kind: "aws", Name: "dev]\ncredential_process = evil"}},
		{{Kind: "aws", Name: "-dev"}},
		{{Kind: "aws", Name: "dev", Set: map[string]string{"region": "a\nb = c"}}},
		{{Kind: "aws", Name: "dev", Set: map[string]string{"credential_process": "evil"}}},
		{{Kind: "github"}, {Kind: "github"}},
		{{Kind: "google", Name: "work"}},
		{{Kind: "google", Set: map[string]string{"drive": "write"}}},
		{{Kind: "google", Set: map[string]string{"gmail": "read"}}},
		{{Kind: "google"}},
		{{Kind: "google", Set: map[string]string{"drive": "read", "mail": "send"}}},
	} {
		is(t, checkOffer(bad), ErrBad)
	}
	if err := checkOffer([]devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "dev", Set: map[string]string{"region": "eu-west-1"}}, {Kind: "aws", Name: "prod", Ask: true}, {Kind: "google", Set: map[string]string{"drive": "read", "chat": "read", "calendar": "read", "mail": "read"}}}); err != nil {
		t.Error(err)
	}
	if err := checkOffer([]devpods.Offered{{Kind: "google", Set: map[string]string{"calendar": "read"}}}); err != nil { // any one alone
		t.Fatal(err)
	}
}

func TestAnotherKindIsOneEntry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		Kinds["registry"] = Kind{Values: []string{"password"}, Named: true}
		defer delete(Kinds, "registry")
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		if err := f.Offer("a", "ann", []devpods.Offered{{Kind: "registry", Name: "npm"}}); err != nil {
			t.Fatal(err)
		}
		got := f.start(t.Context(), "a", "registry", "npm")
		if err := f.Answer("a", "ann", f.openID(t, "a"), devpods.Answer{Values: map[string]string{"password": token}}); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r.values["password"] != token {
			t.Fatal(r.err)
		}
	})
}

func TestAValueSaysHidden(t *testing.T) {
	v := Values{"token": Secret(token)}
	inJSON, err := json.Marshal(struct {
		V Values
		S Secret
	}{v, v["token"]})
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "v", v, "s", v["token"])
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "v", v, "s", v["token"])
	said := string(inJSON) + log.String() + v["token"].String() + fmt.Sprintf("%v %+v %#v %s %q %x %d", v, v, v, v["token"], v["token"], v["token"], v["token"])
	if strings.Contains(said, token[:8]) || strings.Contains(said, fmt.Sprintf("%x", token[:8])) || strings.Contains(said, fmt.Sprint([]byte(token[:4]))[1:12]) {
		t.Fatal(said)
	}
}

func TestValuesAreOverwritten(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		var a *ask
		watch := func() {
			f.Broker.mu.Lock()
			defer f.Broker.mu.Unlock()
			for _, one := range f.chats["a"].open {
				a = one
			}
		}
		got := f.start(t.Context(), "a", "github", "")
		watch()
		if err := f.Answer("a", "ann", a.ID, values(token)); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r.values["token"] != token {
			t.Fatal(r.err)
		}
		if len(a.values) != 0 {
			t.Fatal("the broker still has the value")
		}
		one := Secret(token)
		Values{"token": one}.Wipe()
		if strings.Trim(string([]byte(one)), "\x00") != "" {
			t.Fatal("wiped is not overwritten")
		}
	})
}

func TestTheRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		for range 250 {
			got := f.start(t.Context(), "a", "github", "")
			if err := f.Answer("a", "ann", f.openID(t, "a"), values(token)); err != nil {
				t.Fatal(err)
			}
			<-got
		}
		f.Wipe("a")
		all := f.Access("a")
		if len(all.Record) != 200 || all.Record[0].How != devpods.Ordered || all.Record[1].Device != "pc1" {
			t.Fatalf("%d records, the newest %+v", len(all.Record), all.Record[0])
		}
		out, _ := json.Marshal([]any{all, f.kept, f.events})
		if strings.Contains(string(out), "ghp_") {
			t.Fatal("a value is in the record")
		}
	})
}

func TestEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture()
		defer f.Connect("a", "ann", "pc1")()
		_ = f.Offer("a", "ann", github)
		got := f.start(t.Context(), "a", "github", "")
		f.End("a")
		refused(t, <-got, "ended")
		if a := f.Access("a"); a.Client || len(a.Record) != 0 {
			t.Fatalf("%+v", a)
		}
		f.Broker.mu.Lock()
		defer f.Broker.mu.Unlock()
		if len(f.people) != 0 || len(f.chats) != 0 {
			t.Fatal("the person of the last chat is not forgotten")
		}
	})
}

func TestReplyLineIsMadeInOnePiece(t *testing.T) {
	v := Values{}
	for i := range 20 {
		v[fmt.Sprint("value", i)] = Secret(strings.Repeat("x", mostValue))
	}
	for _, r := range []Reply{{Values: v, Until: time.Now()}, {Refuse: strings.Repeat("é\"", 200)}} {
		line := ReplyLine(1<<63, r)
		size := 256
		for k, s := range r.Values {
			size += len(k) + len(s) + 8
		}
		why, _ := json.Marshal(r.Refuse)
		if len(line) > size+len(why) {
			t.Fatal("it grew")
		}
		var d Down
		if err := json.Unmarshal(line, &d); err != nil || d.Refuse != r.Refuse || len(d.Values) != len(r.Values) || d.ID != 1<<63 {
			t.Fatal("it does not read back", err)
		}
	}
}
