package fleetctl

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// A long paste is one message under fleetd's read limit, and Sync answers once fleetd has read it.
func TestADeskTermSendsALongPasteAsOneMessage(t *testing.T) {
	got := make(chan []byte, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionContextTakeover})
		if err != nil {
			return
		}
		ws.SetReadLimit(1 << 20) // fleetd's (term.NewConn)
		for {
			_, b, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			got <- b
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	term := &hosts.WSTerm{WS: ws}
	go func() { // as the TUI reads, which takes the pongs
		for {
			if _, _, err := term.Recv(ctx); err != nil {
				return
			}
		}
	}()
	paste := bytes.Repeat([]byte("a line of a long paste, 0123456789\n"), (900<<10)/36)
	if err := term.Send(ctx, paste); err != nil {
		t.Fatal(err)
	}
	if err := term.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case b := <-got:
		if !bytes.Equal(b, paste) {
			t.Fatalf("fleetd read %d bytes, want the %d of the paste", len(b), len(paste))
		}
	default:
		t.Fatal("Sync answered before fleetd read the paste")
	}
	if err := term.Send(ctx, []byte("k")); err != nil {
		t.Fatal(err)
	}
	if b := <-got; string(b) != "k" {
		t.Fatalf("then %q", b)
	}
}
