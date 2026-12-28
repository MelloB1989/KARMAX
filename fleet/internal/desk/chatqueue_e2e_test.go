package desk_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/server"
)

// Over a real tmux: two people write at the same moment while a third has
// words standing in the box. Those stay as they are, over a restart of the
// queue, and once they are gone all messages go in, each once and alone.
func TestTwoWriteWhileOneTypes(t *testing.T) {
	t.Parallel()
	d, keys, screen := desk.BoxDesk(t)
	file, path := filepath.Join(t.TempDir(), custom.File), filepath.Join(t.TempDir(), "fleet.db")
	if err := os.WriteFile(file, []byte("groups:\n  writers:\n    logins: [ada@example.com, bob@example.com]\n    allow:\n"+
		"      - {api: desk.view, sessions: [\"lead-*\"]}\n      - {api: desk.send, sessions: [\"lead-*\"]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const ada, bob = "100.64.0.21", "100.64.0.22"
	who := people{ada: "ada@example.com", bob: "bob@example.com"}
	start := func() (h http.Handler, stop func()) {
		db, err := ledger.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		q := &server.ChatQueue{DB: db, Log: t.Logf}
		h = server.Tailnet(server.Handler(server.WithChatQueue(server.WithDesk(noOps{}, d), q), server.Tokens{Full: "full"}, nil), who, noTags{},
			&config.Tailnet{Listen: "100.64.0.1:7878", Dist: t.TempDir()}, server.WithGroups(&server.Groups{Path: file, Log: t.Logf}), server.WithQueue(q))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); q.Run(ctx) }()
		return h, func() { cancel(); <-done; db.Close() }
	}
	h, stop := start()
	defer func() { stop() }()
	do := func(ip, method, body string) (int, string) {
		req := httptest.NewRequest(method, fleetapi.PathChat+"/lead-shop/messages", strings.NewReader(body))
		req.RemoteAddr, req.Host = ip+":40000", "100.64.0.1:7878"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	read := func() (out fleetapi.ChatMessages) {
		t.Helper()
		code, body := do(ada, "GET", "")
		if err := json.Unmarshal([]byte(body), &out); err != nil || code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		return out
	}
	until := func(what string, is func() bool) {
		t.Helper()
		for end := time.Now().Add(60 * time.Second); !is(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("not in time: %s\n%s\n%+v", what, screen(), read())
			}
		}
	}
	until("it is up", func() bool { why, err := d.Taking(context.Background(), "lead-shop"); return err == nil && why == "" })

	const draft = "do not send this, I am still"
	keys("-l", draft)
	until("the words stand there", func() bool { return strings.Contains(screen(), draft) })
	var wg sync.WaitGroup
	for ip, name := range map[string]string{ada: "ada", bob: "bob"} {
		wg.Go(func() {
			for i := range 2 {
				if code, body := do(ip, "POST", fmt.Sprintf(`{"text":"%s says %d","id":"%s-message-%d","queue":true}`, name, i, name, i)); code != 200 || !strings.Contains(body, `"queued":true`) || !strings.Contains(body, `"why":"box","place":1`) && !strings.Contains(body, `"why":"behind"`) {
					t.Errorf("%d %s", code, body)
				}
			}
		})
	}
	wg.Wait()
	want := read().Queue
	if len(want) != 4 {
		t.Fatalf("%+v", want)
	}
	stop()
	h, stop = start()
	time.Sleep(1500 * time.Millisecond) // a look or two
	if s := screen(); !strings.Contains(s, "❯ "+draft+"\n") || len(read().Messages) != 0 {
		t.Fatalf("the words at the terminal were touched:\n%s", s)
	}
	keys("C-u")
	until("all are in", func() bool { m := read(); return len(m.Messages) == 4 && len(m.Queue) == 0 })
	for i, m := range read().Messages {
		if m.ID != want[i].ID || m.Text != want[i].Text || m.By == nil || !strings.HasPrefix(m.Text, m.By.Email[:3]+" says ") {
			t.Errorf("%d: %+v, want %+v", i, m, want[i])
		}
	}
}
