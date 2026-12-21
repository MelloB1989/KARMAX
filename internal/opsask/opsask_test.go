package opsask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// post is one PostThread call.
type post struct {
	channel, to, thread, text string
}

// fakeSender records posts and threads them per channel, like Google Chat.
type fakeSender struct {
	mu    sync.Mutex
	posts []post
	fail  map[string]bool
	n     int
}

func (f *fakeSender) PostThread(_ context.Context, channelID, target, thread, content string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail[channelID] {
		return "", errors.New("channel down")
	}
	if thread == "" {
		f.n++
		thread = fmt.Sprintf("%s-t%d", channelID, f.n)
	}
	f.posts = append(f.posts, post{channelID, target, thread, content})
	return thread, nil
}

func (f *fakeSender) on(channel string) []post {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []post
	for _, p := range f.posts {
		if p.channel == channel {
			out = append(out, p)
		}
	}
	return out
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

var testTargets = []Target{
	{Channel: "whatsapp", From: []string{"15550100001"}},
	{Channel: "gchat", From: []string{"spaces/AAAA"}},
}

func newService(t *testing.T) (*Service, *fakeSender, *clock) {
	t.Helper()
	clk := &clock{t: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}
	send := &fakeSender{}
	svc := New(newStore(t), send, Config{Targets: testTargets, Now: clk.now}, zap.NewNop())
	t.Cleanup(svc.Close)
	return svc, send, clk
}

func TestCreateValidates(t *testing.T) {
	svc, _, clk := newService(t)
	tests := []struct {
		name string
		in   Ask
	}{
		{"no title", Ask{Title: "  "}},
		{"unknown kind", Ask{Title: "x", Kind: "launch"}},
		{"one option", Ask{Title: "x", Options: []string{"ok"}}},
		{"option with a space", Ask{Title: "x", Options: []string{"go ahead", "stop"}}},
		{"option that reads as a code", Ask{Title: "x", Options: []string{"ab23", "stop"}}},
		{"expired already", Ask{Title: "x", Expires: clk.now().Add(-time.Minute)}},
		{"callback not http", Ask{Title: "x", CallbackURL: "file:///etc/passwd"}},
	}
	for _, tt := range tests {
		if _, err := svc.Create(context.Background(), tt.in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", tt.name, err)
		}
	}
}

func TestCreatePostsToEveryOperatorChat(t *testing.T) {
	svc, send, clk := newService(t)
	a, err := svc.Create(context.Background(), Ask{Kind: KindMerge, Title: "Merge fleet/agent-01/x", From: "agent-01", Ref: "T6"})
	if err != nil {
		t.Fatal(err)
	}
	if !isCode(a.Code) || a.State != StatePending || !a.Expires.Equal(clk.now().Add(24*time.Hour)) {
		t.Fatalf("ask = %+v", a)
	}
	if !equal(a.Options, DefaultOptions) {
		t.Errorf("options = %v, want the default", a.Options)
	}
	for _, ch := range []string{"whatsapp", "gchat"} {
		p := send.on(ch)
		if len(p) != 1 || !strings.Contains(p[0].text, a.Code) || !strings.Contains(p[0].text, "(merge)") ||
			!strings.Contains(p[0].text, "approve "+a.Code) || !strings.Contains(p[0].text, "from agent-01") {
			t.Errorf("%s got %+v", ch, p)
		}
	}
	got, err := svc.Get(strings.ToLower(a.Code))
	if err != nil || got.ID != a.ID || len(got.Deliveries) != 2 {
		t.Errorf("Get by code = %+v, %v", got, err)
	}
	if _, err := svc.Get("no-such-ask"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get unknown = %v, want ErrNotFound", err)
	}
}

func TestADownChannelIsRecordedAndSkippedLater(t *testing.T) {
	svc, send, _ := newService(t)
	send.fail = map[string]bool{"gchat": true}
	a, err := svc.Create(context.Background(), Ask{Title: "Rotate the key"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Deliveries[1].Error == "" {
		t.Fatalf("deliveries = %+v, want gchat's error kept", a.Deliveries)
	}
	if _, err := svc.Decide(a.Code, "approve", "", "operator", "whatsapp"); err != nil {
		t.Fatal(err)
	}
	if n := len(send.on("whatsapp")); n != 2 {
		t.Errorf("whatsapp posts = %d, want the ask and its follow-up", n)
	}
}

func TestDecideFirstAnswerWins(t *testing.T) {
	svc, send, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Ship the spec", Options: []string{"ship", "hold"}})

	if _, err := svc.Decide(a.ID, "maybe", "", "operator", "fleet"); !errors.Is(err, ErrBadOption) {
		t.Fatalf("bad option err = %v", err)
	}
	got, err := svc.Decide(a.ID, "Ship", "looks good", "op", "fleet")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDecided || got.Decision != "ship" || got.Reason != "looks good" || got.DecidedVia != "fleet" || got.DecidedAt == nil {
		t.Fatalf("decided = %+v", got)
	}
	again, err := svc.Decide(a.Code, "hold", "", "op", "whatsapp")
	if !errors.Is(err, ErrAlreadyClosed) || again.Decision != "ship" {
		t.Fatalf("second answer = %+v, %v; want ErrAlreadyClosed with the first decision", again, err)
	}
	for _, ch := range []string{"whatsapp", "gchat"} {
		p := send.on(ch)
		if len(p) != 2 || p[1].text != a.Code+" decided ship by op via fleet: Ship the spec (looks good)" {
			t.Errorf("%s follow-ups = %+v", ch, p)
		}
		if p[1].thread != p[0].thread {
			t.Errorf("%s follow-up not in the ask's thread", ch)
		}
	}
}

func TestDecideRacesHaveOneWinner(t *testing.T) {
	svc, _, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Race"})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := svc.Decide(a.ID, []string{"approve", "deny"}[i%2], "", "op", fmt.Sprint("ch", i)); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Errorf("winners = %d, want 1", wins)
	}
}

func TestWaitReturnsOnDecision(t *testing.T) {
	svc, _, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Wait for me"})

	done := make(chan Ask, 1)
	go func() {
		got, _ := svc.Wait(context.Background(), a.ID, time.Minute)
		done <- got
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := svc.Decide(a.ID, "deny", "", "op", "fleet"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.State != StateDecided || got.Decision != "deny" {
			t.Errorf("Wait = %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return on the decision")
	}

	b, _ := svc.Create(context.Background(), Ask{Title: "Nobody answers"})
	start := time.Now()
	got, err := svc.Wait(context.Background(), b.ID, 100*time.Millisecond)
	if err != nil || got.State != StatePending || time.Since(start) < 100*time.Millisecond {
		t.Errorf("Wait timeout = %+v, %v after %s", got, err, time.Since(start))
	}
}

func TestSweepRemindsOnceThenExpires(t *testing.T) {
	svc, send, clk := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Approve the milestone", Kind: KindMilestone, Expires: clk.now().Add(4 * time.Hour)})

	clk.add(time.Hour)
	svc.Sweep()
	if n := len(send.on("gchat")); n != 1 {
		t.Fatalf("posts before half-life = %d, want 1", n)
	}
	clk.add(time.Hour + time.Minute)
	svc.Sweep()
	svc.Sweep()
	p := send.on("gchat")
	if len(p) != 2 || !strings.HasPrefix(p[1].text, "Reminder: ") || p[1].thread != p[0].thread {
		t.Fatalf("after half-life = %+v, want one reminder in the thread", p)
	}
	clk.add(2 * time.Hour)
	svc.Sweep()
	got, _ := svc.Get(a.ID)
	if got.State != StateExpired {
		t.Fatalf("state = %s, want expired", got.State)
	}
	p = send.on("whatsapp")
	if len(p) != 3 || !strings.Contains(p[2].text, "expired with no answer") {
		t.Errorf("whatsapp = %+v, want ask, reminder, expiry", p)
	}
	if _, err := svc.Decide(a.ID, "approve", "", "op", "fleet"); !errors.Is(err, ErrAlreadyClosed) {
		t.Errorf("deciding an expired ask = %v, want ErrAlreadyClosed", err)
	}
}

func TestCallbackCarriesTheDecision(t *testing.T) {
	got := make(chan Ask, 1)
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		var a Ask
		_ = json.NewDecoder(r.Body).Decode(&a)
		got <- a
	}))
	defer srv.Close()

	svc, _, _ := newService(t)
	a, err := svc.Create(context.Background(), Ask{Title: "Call me back", CallbackURL: srv.URL + "/asks/done", CallbackToken: "cb-token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Decide(a.ID, "approve", "", "op", "gchat"); err != nil {
		t.Fatal(err)
	}
	select {
	case cb := <-got:
		if cb.ID != a.ID || cb.Decision != "approve" || cb.DecidedVia != "gchat" || auth != "Bearer cb-token" {
			t.Errorf("callback = %+v, auth %q", cb, auth)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no callback")
	}
}

func TestHandleInboundIgnoresWhatIsNotAnAnswer(t *testing.T) {
	svc, send, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Only the operator"})
	tests := []struct {
		name    string
		channel string
		msg     comms.Message
	}{
		{"a channel that is not the operator's", "team-slack", comms.Message{Direction: comms.Inbound, Content: "approve " + a.Code, Metadata: map[string]any{"sender_is_operator": true}}},
		{"someone else on an operator channel", "gchat", comms.Message{Direction: comms.Inbound, ChannelID: "spaces/BBBB", Content: "approve " + a.Code}},
		{"a group", "whatsapp", comms.Message{Direction: comms.Inbound, Content: "approve " + a.Code, Metadata: map[string]any{"is_group": true, "sender_is_operator": true}}},
		{"our own outbound", "whatsapp", comms.Message{Direction: comms.Outbound, Content: "approve " + a.Code, Metadata: map[string]any{"sender_is_operator": true}}},
		{"ordinary chat", "whatsapp", comms.Message{Direction: comms.Inbound, Content: "yes please book it", Metadata: map[string]any{"sender_is_operator": true}}},
	}
	for _, tt := range tests {
		if svc.HandleInbound(tt.channel, tt.msg) {
			t.Errorf("%s: consumed", tt.name)
		}
	}
	if got, _ := svc.Get(a.ID); got.State != StatePending {
		t.Errorf("state = %s, want still pending", got.State)
	}
	if n := len(send.on("whatsapp")); n != 1 {
		t.Errorf("whatsapp posts = %d, want only the ask", n)
	}
}

func TestHandleInboundAnswersUnknownCodesAndBadOptions(t *testing.T) {
	svc, send, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "Pick", Options: []string{"ship", "hold"}})
	op := map[string]any{"sender_is_operator": true}

	if !svc.HandleInbound("whatsapp", comms.Message{Direction: comms.Inbound, ChannelID: "chat-1", Content: "approve ZZ99", Metadata: op}) {
		t.Fatal("unknown code not consumed")
	}
	if !svc.HandleInbound("whatsapp", comms.Message{Direction: comms.Inbound, ChannelID: "chat-1", Content: a.Code + " maybe", Metadata: op}) {
		t.Fatal("bad option not consumed")
	}
	p := send.on("whatsapp")
	if len(p) != 3 || p[1].text != "There is no ask ZZ99." || p[2].text != a.Code+": answer with ship or hold." {
		t.Errorf("answers = %+v", p)
	}
}

func TestQuotedReplyWithSeveralOpenAsksAsksForTheCode(t *testing.T) {
	svc, send, _ := newService(t)
	a, _ := svc.Create(context.Background(), Ask{Title: "First"})
	b, _ := svc.Create(context.Background(), Ask{Title: "Second"})
	msg := comms.Message{Direction: comms.Inbound, ChannelID: "chat-1", Content: "yes",
		Metadata: map[string]any{"sender_is_operator": true, "quoted_is_from_me": true}}
	if !svc.HandleInbound("whatsapp", msg) {
		t.Fatal("ambiguous reply not consumed")
	}
	p := send.on("whatsapp")
	if last := p[len(p)-1].text; !strings.Contains(last, "Several asks are open") {
		t.Errorf("answer = %q", last)
	}
	if _, err := svc.Decide(b.ID, "deny", "", "op", "fleet"); err != nil {
		t.Fatal(err)
	}
	if !svc.HandleInbound("whatsapp", msg) {
		t.Fatal("quoted reply with one open ask not consumed")
	}
	if got, _ := svc.Get(a.ID); got.Decision != "approve" || got.DecidedVia != "whatsapp" {
		t.Errorf("first = %+v", got)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
