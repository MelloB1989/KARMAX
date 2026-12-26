package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// slow is a caller who takes a file's first bytes and no more.
type slow struct {
	*httptest.ResponseRecorder
	once    sync.Once
	started chan bool
	hold    chan struct{}
}

func (s *slow) Write(b []byte) (int, error) {
	if s.Code == http.StatusOK {
		s.once.Do(func() { s.started <- true })
		<-s.hold
	}
	return len(b), nil
}

// One login does not hold any number of downloads open: each is a file and a connection of fleetd's.
func TestDownloadsAtOnceHaveAnEnd(t *testing.T) {
	m := newFileRig(t)
	started, hold := make(chan bool, 100), make(chan struct{})
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			r := httptest.NewRequest("GET", "http://100.64.0.1:7878/tool/app.tgz", nil)
			r.RemoteAddr = adaIP + ":1"
			m.h.ServeHTTP(&slow{ResponseRecorder: httptest.NewRecorder(), started: started, hold: hold}, r)
		})
	}
	time.Sleep(2 * time.Second)
	if n := len(started); n > fleetapi.ChatMaxHeld {
		t.Errorf("%d downloads of one login open at once", n)
	}
	close(hold)
	wg.Wait()
}

// The address in the script that is piped into sh is fleetd's, whatever the Host header says.
func TestTheHostHeaderStaysOutOfTheScript(t *testing.T) {
	m := newFileRig(t)
	for _, h := range []string{"100.64.0.1:7878$(id)", "100.64.0.1:7878;id", "100.64.0.1:`id`", "100.64.0.1:7878'", "100.64.0.1:7878\nid", "[100.64.0.1]:7878", "100.64.0.1.:7878", "100.64.0.1:", "[::ffff:100.64.0.1]:7878", "[::ffff:100.64.0.1%25$(id)]:7878", "evil.example.net", "100.64.0.1@evil.example.net", "", "100.64.0.1:7878/x"} {
		r := httptest.NewRequest("GET", "http://100.64.0.1:7878/tool", nil)
		r.RemoteAddr, r.Host = adaIP+":1", h
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, r)
		if b := rec.Body.String(); rec.Code == 200 {
			for _, c := range []string{"$", "`", ";", "'", "\nid", "evil", "@", "%"} {
				if strings.Contains(b, c) {
					t.Errorf("Host %q: %q", h, b)
				}
			}
			t.Logf("%q: %q", h, b)
		}
	}
}
