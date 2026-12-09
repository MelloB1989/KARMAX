package runtime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func TestListenAccountsAreReadFromTheirSetting(t *testing.T) {
	got := listenAccounts(func(k string) string {
		if k != "KARMAX_WA_LISTEN" {
			return ""
		}
		return " Personal = http://127.0.0.1:8766/ , family=http://127.0.0.1:8767, personal=http://127.0.0.1:9000," +
			"other=http://127.0.0.1:8767, no-address, =http://127.0.0.1:1, bad name=http://127.0.0.1:2, ftp=ftp://x"
	}, zap.NewNop())
	want := []listenAccount{{"personal", "http://127.0.0.1:8766"}, {"family", "http://127.0.0.1:8767"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("accounts = %v, want %v", got, want)
	}
	if n := len(listenAccounts(func(string) string { return "" }, zap.NewNop())); n != 0 {
		t.Fatalf("no setting, yet %d accounts", n)
	}
}

// Each account has a loop, and so settings and cursors, of its own.
func TestAListenAccountIsReadByALoopOfItsOwn(t *testing.T) {
	env := map[string]string{
		"KARMAX_WA_LISTEN":                "personal=http://127.0.0.1:1",
		"KARMAX_WA_MEMORY_SINCE":          "2026-01-01",
		"KARMAX_WA_MEMORY_PERSONAL_SINCE": "2025-06-01",
	}
	getenv := func(k string) string { return env[k] }
	var loops []string
	d := chatMemoryDeps{Store: testStore(t), Getenv: getenv, Home: t.TempDir(), Log: zap.NewNop(),
		Covered: &sources.MemorySync{}, Register: func(l loopkit.Loop) { loops = append(loops, l.Name) }}

	if n, _ := startListenAccounts(d, &listChats{}, "http://127.0.0.1:1", nil, listenHooks{}); n != 1 || len(loops) != 1 || loops[0] != "wa-memory-personal" {
		t.Fatalf("started %d, loops %v; want wa-memory-personal", n, loops)
	}
	m := listenAccount{Name: "personal"}.memory()
	cfg, on := m.config(getenv, d.Home)
	if !on || cfg.Since.Format("2006-01-02") != "2025-06-01" || cfg.Tag != "whatsapp" || cfg.Service != "WhatsApp" {
		t.Errorf("the account's loop read %+v; want its own since, filed as WhatsApp", cfg)
	}

	env["KARMAX_WA_MEMORY_PERSONAL"] = "off"
	loops = nil
	if n, _ := startListenAccounts(d, &listChats{}, "http://127.0.0.1:1", nil, listenHooks{}); n != 0 || len(loops) != 0 {
		t.Errorf("switched off, yet started %d (%v)", n, loops)
	}
}

// listChats is a source that only lists chats.
type listChats struct {
	chatmemory.Source
	chats []chatmemory.Chat
	err   error
}

func (l *listChats) Chats(context.Context) ([]chatmemory.Chat, error) { return l.chats, l.err }

func listenOver(own, spoken *listChats, self ...string) *listenSource {
	return &listenSource{Source: own, name: "personal", spoken: spoken.Chats, log: zap.NewNop(), now: time.Now,
		self: func(context.Context) ([]string, error) { return self, nil }}
}

func TestAListenAccountLeavesOutWhatTheSpokenAccountReads(t *testing.T) {
	own := &listChats{chats: []chatmemory.Chat{
		{ID: "120363000000000001@g.us", Name: "Both are in", IsGroup: true},
		{ID: "120363000000000002@g.us", Name: "Only this account", IsGroup: true},
		{ID: "15550100009@s.whatsapp.net", Name: "The spoken account"},
		{ID: "99900000000009@lid", Name: "The spoken account, by its other id"},
		{ID: "15550100001@s.whatsapp.net", Name: "Avery"},
	}}
	spoken := &listChats{chats: []chatmemory.Chat{
		{ID: "120363000000000001@g.us", Name: "Both are in", IsGroup: true},
		{ID: "15550100001@s.whatsapp.net", Name: "Avery"}, // a different conversation with the same person
	}}
	got, err := listenOver(own, spoken, "15550100009:4@s.whatsapp.net", "99900000000009@lid").Chats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
	}
	if fmt.Sprint(names) != "[Only this account Avery]" {
		t.Fatalf("read %v; want only the conversations the spoken account is not in", names)
	}
}

// A group both accounts are in is read through the spoken account only while
// that account still receives it.
func TestASharedGroupTheSpokenAccountHasStoppedReceivingIsReadHere(t *testing.T) {
	today := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	own := &listChats{chats: []chatmemory.Chat{
		{ID: "120363000000000001@g.us", Name: "Both receive it", IsGroup: true, LastMessageAt: today},
		{ID: "120363000000000002@g.us", Name: "The spoken account left", IsGroup: true, LastMessageAt: today},
	}}
	spoken := &listChats{chats: []chatmemory.Chat{
		{ID: "120363000000000001@g.us", IsGroup: true, LastMessageAt: today.Add(-time.Minute)},
		{ID: "120363000000000002@g.us", IsGroup: true, LastMessageAt: today.Add(-90 * 24 * time.Hour)},
	}}
	got, err := listenOver(own, spoken).Chats(context.Background())
	if err != nil || len(got) != 1 || got[0].Name != "The spoken account left" {
		t.Fatalf("read %v, err %v; want only the group the spoken account no longer receives", got, err)
	}
}

func TestAListenAccountNotRunningIsQuietAndOneThatCannotBeComparedIsNotRead(t *testing.T) {
	down := &listChats{err: fmt.Errorf("dial: %w", syscall.ECONNREFUSED)}
	if got, err := listenOver(down, &listChats{}).Chats(context.Background()); err != nil || len(got) != 0 {
		t.Errorf("a daemon that is not running: %v chats, err %v; want none and no failure", len(got), err)
	}

	own := &listChats{chats: []chatmemory.Chat{{ID: "15550100001@s.whatsapp.net", Name: "Avery"}}}
	if got, err := listenOver(own, &listChats{err: errors.New("the spoken account is down")}).Chats(context.Background()); err == nil || len(got) != 0 {
		t.Errorf("the spoken account's chats unknown: %v chats, err %v; want nothing read this tick", len(got), err)
	}
	broken := &listChats{err: errors.New("500")}
	if _, err := listenOver(broken, &listChats{}).Chats(context.Background()); err == nil {
		t.Error("a daemon that answers with an error is a failure, not an account with no chats")
	}
}

// A newly linked account is read only once its history has stopped arriving.
func TestAListenAccountIsNotReadWhileItsHistoryIsArriving(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	arrived := now.Add(-2 * time.Minute)
	l := listenOver(&listChats{chats: []chatmemory.Chat{{ID: "15550100001@s.whatsapp.net", Name: "Avery"}}}, &listChats{})
	l.now = func() time.Time { return now }
	l.arrived = func(context.Context) (time.Time, error) { return arrived, nil }

	if got, err := l.Chats(context.Background()); err != nil || len(got) != 0 {
		t.Fatalf("history arrived two minutes ago: read %d chats, err %v; want none yet", len(got), err)
	}
	arrived = now.Add(-listenSettle - time.Minute)
	if got, err := l.Chats(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("history settled: read %d chats, err %v; want the chat", len(got), err)
	}
	arrived = time.Time{} // an account that never received any
	if got, err := l.Chats(context.Background()); err != nil || len(got) != 1 {
		t.Fatalf("no history ever: read %d chats, err %v; want the chat", len(got), err)
	}
}

func TestHistoryArrivalIsReadFromTheDaemonsStatus(t *testing.T) {
	body := `{"connected":true,"last_history_sync":"2026-03-01T10:00:00Z"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, body)
	}))
	defer srv.Close()
	at, err := historyArrivedAt(context.Background(), srv.URL)
	if err != nil || !at.Equal(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("arrived at %v, err %v", at, err)
	}
	body = `{"connected":true}`
	if at, err = historyArrivedAt(context.Background(), srv.URL); err != nil || !at.IsZero() {
		t.Fatalf("no history: %v, err %v; want the zero time", at, err)
	}
}
