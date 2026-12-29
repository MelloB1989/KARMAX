package tailnet

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// WhoIs remembers an answer; WhoIsNow asks again, and WhoIs then says the new one.
func TestWhoIsNowAsksAgain(t *testing.T) {
	var asked atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"Node":{"Name":"laptop.example.ts.net.","StableID":"n-1"},"UserProfile":{"LoginName":"user%d@example.com"}}`, asked.Add(1))
	}))
	defer s.Close()
	l := &Local{Addr: s.Listener.Addr().(*net.TCPAddr).String(), Token: "made-up"}
	for i, k := range []struct {
		ask  func(context.Context, string) (Who, error)
		want string
	}{{l.WhoIs, "user1@example.com"}, {l.WhoIs, "user1@example.com"}, {l.WhoIsNow, "user2@example.com"}, {l.WhoIs, "user2@example.com"}} {
		if w, err := k.ask(context.Background(), "100.64.0.2:40000"); err != nil || w.Login != k.want {
			t.Errorf("%d: %+v %v, want %s", i, w, err, k.want)
		}
	}
}
