package fleetd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// slowly gives a body a piece at a time.
type slowly struct {
	left int
	wait time.Duration
}

func (s *slowly) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.wait)
	s.left--
	return copy(p, "piece"), nil
}

// A connection that nothing is asked on is closed; what takes long is not.
func TestIdleConnectionsAreClosed(t *testing.T) {
	t.Parallel()
	const idle, long = 200 * time.Millisecond, 900 * time.Millisecond
	mux := http.NewServeMux()
	mux.HandleFunc("GET /poll", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(long):
			io.WriteString(w, "late")
		case <-r.Context().Done():
		}
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := range 3 {
			fmt.Fprintf(w, "data: %d\n\n", i)
			http.NewResponseController(w).Flush()
			time.Sleep(long / 2)
		}
	})
	mux.HandleFunc("PUT /upload", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		fmt.Fprint(w, len(b), err)
	})
	mux.HandleFunc("GET /terminal", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		if typ, b, err := c.Read(r.Context()); err == nil {
			c.Write(r.Context(), typ, b)
		}
	})
	s := newServer(mux)
	if s.IdleTimeout != idleFor || s.IdleTimeout <= 2*time.Minute || s.ReadHeaderTimeout == 0 || s.ReadTimeout != 0 || s.WriteTimeout != 0 {
		t.Fatalf("limits: idle %s, header %s, read %s, write %s", s.IdleTimeout, s.ReadHeaderTimeout, s.ReadTimeout, s.WriteTimeout)
	}
	s.IdleTimeout, s.ReadHeaderTimeout = idle, idle
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go s.Serve(ln)
	t.Cleanup(func() { s.Close() })
	base := "http://" + ln.Addr().String()

	t.Run("an old client's, kept after its answer", func(t *testing.T) {
		t.Parallel()
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		io.WriteString(c, "GET /none HTTP/1.1\r\nHost: x\r\n\r\n")
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		if b, err := io.ReadAll(c); err != nil || !strings.HasPrefix(string(b), "HTTP/1.1 404") {
			t.Errorf("it is still open: %q %v", b, err)
		}
	})
	t.Run("one that asks nothing", func(t *testing.T) {
		t.Parallel()
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.ReadAll(c); errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("it is still open")
		}
	})
	for name, x := range map[string]struct {
		method, path, want string
		body               io.Reader
	}{
		"a long poll": {"GET", "/poll", "late", nil},
		"a stream":    {"GET", "/stream", "data: 0\n\ndata: 1\n\ndata: 2\n\n", nil},
		"an upload":   {"PUT", "/upload", "20 <nil>", &slowly{4, long / 3}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			req, _ := http.NewRequest(x.method, base+x.path, x.body)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if b, err := io.ReadAll(bufio.NewReader(resp.Body)); err != nil || string(b) != x.want {
				t.Errorf("cut: %q %v", b, err)
			}
		})
	}
	t.Run("a terminal", func(t *testing.T) {
		t.Parallel()
		c, _, err := websocket.Dial(t.Context(), base+"/terminal", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		time.Sleep(long)
		if err := c.Write(t.Context(), websocket.MessageText, []byte("ls")); err != nil {
			t.Fatal(err)
		}
		if _, b, err := c.Read(t.Context()); err != nil || string(b) != "ls" {
			t.Errorf("cut: %q %v", b, err)
		}
	})
}
