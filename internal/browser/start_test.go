//go:build !windows

package browser

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// startSession is a Session whose browser is a script that sleeps and never
// answers on DevTools. onLaunch, if not nil, runs just before each launch;
// launches counts them.
func startSession(t *testing.T, onLaunch func()) (s *Session, launches func() int) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "browser.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var n atomic.Int32
	s = New(dir)
	s.bin = func() string {
		n.Add(1)
		if onLaunch != nil {
			onLaunch()
		}
		return bin
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s, func() int { return int(n.Load()) }
}

// lateDevTools answers /json/version only after delay, longer than one
// ordinary liveness probe waits: a browser that is up but gets no processor
// time.
func lateDevTools(t *testing.T, delay time.Duration) int {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"Browser": "fake/1.0"})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]Tab{{ID: "one", Type: "page"}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().(*net.TCPAddr).Port
}

// sleeper starts a process that stands in for a running browser.
func sleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func closedPort(t *testing.T) int {
	t.Helper()
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// A browser an earlier daemon left open, too starved to answer one probe in
// time, is waited for. A second one on its profile would never answer.
func TestStartWaitsForALiveBrowserThatAnswersLate(t *testing.T) {
	s, launches := startSession(t, nil)
	s.saveState(state{Port: lateDevTools(t, 2500*time.Millisecond), PID: sleeper(t).Process.Pid})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := s.Start(ctx); err != nil {
		t.Errorf("Start: %v", err)
	}
	if n := launches(); n != 0 {
		t.Errorf("launched %d more browsers beside the live one", n)
	}
}

// The same for a browser this Session launched itself, which may not even be
// listening yet: later Starts, also at the same time, share the one process,
// and Stop ends it.
func TestStartNeverLaunchesASecondBrowserAndStopEndsTheFirst(t *testing.T) {
	s, launches := startSession(t, nil)
	start := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := s.Start(ctx); err == nil {
			t.Error("Start reported a browser that never answered as running")
		}
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); start() }()
	}
	wg.Wait()
	start()

	if n := launches(); n != 1 {
		t.Errorf("launched %d browsers, want 1", n)
	}
	s.mu.Lock()
	exited := s.exited
	s.mu.Unlock()
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(30 * time.Second):
		t.Fatal("the browser is still there after Stop")
	}
}

// A browser that is gone is started anew, however its state file reads.
func TestStartReplacesADeadBrowser(t *testing.T) {
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(t *testing.T) state{
		"process gone": func(t *testing.T) state {
			return state{Port: closedPort(t), PID: dead.Process.Pid}
		},
		"process gone, port taken by something that does not answer": func(t *testing.T) state {
			return state{Port: lateDevTools(t, time.Minute), PID: dead.Process.Pid}
		},
		"pid now belongs to another program": func(t *testing.T) state {
			return state{Port: closedPort(t), PID: sleeper(t).Process.Pid}
		},
	}
	for name, st := range cases {
		t.Run(name, func(t *testing.T) {
			// The stand-in never answers and only the launch matters, so
			// Start is let go as soon as it launches.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s, launches := startSession(t, cancel)
			s.saveState(st(t))
			_ = s.Start(ctx)
			if n := launches(); n != 1 {
				t.Fatalf("launched %d browsers, want 1", n)
			}
		})
	}

	t.Run("launched here and killed", func(t *testing.T) {
		var cancel context.CancelFunc
		s, launches := startSession(t, func() { cancel() })
		for want := 1; want <= 2; want++ {
			var ctx context.Context
			ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
			_ = s.Start(ctx)
			cancel()
			if n := launches(); n != want {
				t.Fatalf("launched %d browsers, want %d", n, want)
			}
			s.mu.Lock()
			cmd, exited := s.cmd, s.exited
			s.mu.Unlock()
			_ = cmd.Process.Kill()
			<-exited
		}
	})
}

// A live browser that needs longer than one ordinary probe is running, and
// its tabs can be listed.
func TestRunningAndTabsWaitForALiveBrowserThatAnswersLate(t *testing.T) {
	s := New(t.TempDir())
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.saveState(state{Port: lateDevTools(t, 2*time.Second), PID: sleeper(t).Process.Pid})
	if !s.Running(context.Background()) {
		t.Error("Running = false for a live browser that answers late")
	}
	if tabs, err := s.Tabs(context.Background()); err != nil || len(tabs) != 1 {
		t.Errorf("Tabs = %v, %v, want one tab", tabs, err)
	}
}

// A browser that lives but never answers must not hold up a caller that shows
// its status, nor delay the moment Stop takes effect.
func TestRunningGivesUpOnALiveBrowserThatNeverAnswers(t *testing.T) {
	s := New(t.TempDir())
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s.saveState(state{Port: lateDevTools(t, time.Minute), PID: sleeper(t).Process.Pid})
	begun := time.Now()
	if s.Running(context.Background()) {
		t.Error("Running = true for a browser that never answered")
	}
	if _, err := s.Tabs(context.Background()); err != ErrNotRunning {
		t.Errorf("Tabs error = %v, want ErrNotRunning", err)
	}
	if d := time.Since(begun); d > 20*time.Second {
		t.Errorf("Running and Tabs took %v together", d)
	}
}
