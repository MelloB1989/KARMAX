package runtime

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms/webhookchat"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A file a channel refuses for good is owed no longer: its notice is posted
// once, not on every round of owed deliveries.
func TestAnOwedFileAChannelRefusesIsSaidOnce(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posts.Add(1); _, _ = w.Write([]byte("{}")) }))
	defer srv.Close()
	rt, _ := criticalRuntime(t, policy.Default())
	if err := rt.comms.Register(webhookchat.New("gchat", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop()), "nexus"); err != nil {
		t.Fatal(err)
	}
	file := t.TempDir() + "/report.txt"
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.store.BeginDelivery(store.Delivery{Key: "task:t1:file", ChannelID: "gchat", Target: "spaces/A", Content: "[file] report.txt", FilePath: file}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		rt.deliverOwedResults()
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("%d posts to the chat, want 1", n)
	}
}

// Text a channel refuses (a 403, say) stays owed: the task's result is not
// dropped, and a later round tries it again.
func TestRefusedOwedTextStaysOwed(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	rt, _ := criticalRuntime(t, policy.Default())
	if err := rt.comms.Register(webhookchat.New("gchat", map[string]string{"preset": "googlechat", "url": srv.URL}, zap.NewNop()), "nexus"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.store.BeginDelivery(store.Delivery{Key: "task:t2:result", ChannelID: "gchat", Target: "spaces/A", Content: "The report is ready."}); err != nil {
		t.Fatal(err)
	}
	rt.deliverOwedResults()
	owed, err := rt.store.OwedDeliveries("task:t2:")
	if err != nil {
		t.Fatal(err)
	}
	if posts.Load() == 0 || len(owed) != 1 {
		t.Fatalf("%d posts, %d owed: want the refused text tried and still owed", posts.Load(), len(owed))
	}
}
