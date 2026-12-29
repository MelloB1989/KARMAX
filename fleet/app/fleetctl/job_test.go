package fleetctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// jobFleetd serves one job whose log grows by a line each time its state is read, then fails with exit 2.
func jobFleetd(t *testing.T, withLog bool) *httptest.Server {
	t.Helper()
	lines := []string{"compiling\n", "testing\n", "FAIL\n"}
	var log string
	reads := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/jobs/j1/log":
			if !withLog {
				http.Error(w, `{"error":"not found"}`, 404)
				return
			}
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			json.NewEncoder(w).Encode(map[string]any{"text": log[after:], "next": len(log)})
		case r.URL.Path == "/v1/jobs/j1":
			j := fleetapi.Job{ID: "j1", State: "running", Host: "build-1"}
			if reads < len(lines) {
				log += lines[reads]
			} else {
				two := 2
				j.State, j.ExitCode, j.Error = "failed", &two, "exit 2\n--- log tail ---\nFAIL"
			}
			reads++
			json.NewEncoder(w).Encode(j)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestJobRunStreamsTheLogAndExitsWithTheJobsCode(t *testing.T) {
	srv := jobFleetd(t, true)
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := followJob(context.Background(), &hosts.Conn{Base: srv.URL}, "j1", &out, &errOut)
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 2 {
		t.Fatalf("err = %v", err)
	}
	if out.String() != "compiling\ntesting\nFAIL\n" {
		t.Errorf("log = %q", out.String())
	}
	if strings.Contains(errOut.String(), "log tail") || !strings.Contains(errOut.String(), "job j1 failed: exit 2") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestJobRunOnAFleetdWithoutLogsPrintsTheTailAtTheEnd(t *testing.T) {
	srv := jobFleetd(t, false)
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := followJob(context.Background(), &hosts.Conn{Base: srv.URL}, "j1", &out, &errOut)
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), "--- log tail ---\nFAIL") {
		t.Fatalf("err = %v, out = %q, stderr = %q", err, out.String(), errOut.String())
	}
}

func TestAJobsCommandIsQuotedOnlyWhenItIsSeveralWords(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"npm ci && npm test"}, "npm ci && npm test"},
		{[]string{"go", "test", "./..."}, "go test ./..."},
		{[]string{"echo", "it's here", "$HOME"}, `echo 'it'\''s here' '$HOME'`},
	} {
		if got := shellJoin(c.argv); got != c.want {
			t.Errorf("shellJoin(%q) = %s, want %s", c.argv, got, c.want)
		}
	}
}

func TestInterruptCancelsTheJobWhileItsLogStreams(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	reads, cancelled := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/jobs/j1/log": // a log that never stops growing
			if reads++; reads == 3 {
				stop()
			}
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			json.NewEncoder(w).Encode(map[string]any{"text": "line\n", "next": after + 5})
		case "/v1/jobs/j1/cancel":
			cancelled = true
			json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		default:
			json.NewEncoder(w).Encode(fleetapi.Job{ID: "j1", State: "running"})
		}
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	err := followJob(ctx, &hosts.Conn{Base: srv.URL}, "j1", &out, &errOut)
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 130 || !cancelled || reads > 4 {
		t.Fatalf("err = %v, cancelled = %v, reads = %d", err, cancelled, reads)
	}
}

func TestJobLogPrintsTheLogAndFollowsItToTheEndWithoutCancelling(t *testing.T) {
	for _, c := range []struct {
		follow bool
		want   string
	}{
		{false, ""}, // the job has written nothing yet
		{true, "compiling\ntesting\nFAIL\n"},
	} {
		srv := jobFleetd(t, true)
		var out bytes.Buffer
		if err := jobLog(context.Background(), &hosts.Conn{Base: srv.URL}, "j1", c.follow, &out, io.Discard); err != nil {
			t.Fatalf("follow=%v: %v", c.follow, err)
		}
		srv.Close()
		if out.String() != c.want {
			t.Errorf("follow=%v: log = %q, want %q", c.follow, out.String(), c.want)
		}
	}
}

// restarting is a fleetd that goes away, its port with it, and is back later.
type restarting struct {
	t       *testing.T
	addr    string
	handler http.HandlerFunc
	srv     *http.Server
}

func (r *restarting) up() {
	ln, err := net.Listen("tcp", r.addr)
	if err != nil {
		r.t.Error(err)
		return
	}
	r.addr = ln.Addr().String()
	r.srv = &http.Server{Handler: r.handler}
	go r.srv.Serve(ln)
}

func TestAJobIsFollowedOverARestart(t *testing.T) {
	for _, c := range []struct {
		name, at string
		answered bool // the request that fleetd goes away at gets its answer first
	}{
		{"between two requests", "/v1/jobs/j1", true},
		{"while the state is asked", "/v1/jobs/j1", false},
		{"while the log is read", "/v1/jobs/j1/log", false},
	} {
		for _, only := range []string{"run", "log"} {
			t.Run(c.name+", job "+only, func(t *testing.T) {
				inner := jobFleetd(t, true)
				defer inner.Close()
				f := &restarting{t: t}
				hits, back, posts := 0, make(chan struct{}), 0
				f.handler = func(w http.ResponseWriter, r *http.Request) {
					if r.Method != "GET" {
						posts++
					}
					away := false
					if r.URL.Path == c.at {
						hits++
						away = hits == 2
					}
					if !away || c.answered {
						inner.Config.Handler.ServeHTTP(w, r)
					}
					if !away {
						return
					}
					if c.answered {
						_ = http.NewResponseController(w).Flush()
					}
					old := f.srv
					go func() {
						defer close(back)
						if c.answered {
							time.Sleep(50 * time.Millisecond)
						}
						old.Close()
						time.Sleep(1500 * time.Millisecond)
						f.up()
					}()
					if !c.answered {
						<-r.Context().Done()
					}
				}
				f.addr = "127.0.0.1:0"
				f.up()
				var out, errOut bytes.Buffer
				var err error
				if only == "run" {
					err = followJob(context.Background(), &hosts.Conn{Base: "http://" + f.addr}, "j1", &out, &errOut)
				} else {
					err = jobLog(context.Background(), &hosts.Conn{Base: "http://" + f.addr}, "j1", true, &out, &errOut)
				}
				<-back
				defer f.srv.Close()
				var ec exitCode
				if only == "run" && (!errors.As(err, &ec) || ec.code != 2) || only == "log" && err != nil {
					t.Errorf("err = %v", err)
				}
				if out.String() != "compiling\ntesting\nFAIL\n" || posts != 0 {
					t.Errorf("log = %q, %d requests that change something", out.String(), posts)
				}
				if strings.Count(errOut.String(), "fleetd is restarting, your job j1 goes on") != 1 {
					t.Errorf("stderr = %q", errOut.String())
				}
			})
		}
	}
}

func TestAJobWhoseFleetdStaysAwayIsNotCalledFailed(t *testing.T) {
	was := jobAwayFor
	jobAwayFor = 1500 * time.Millisecond
	defer func() { jobAwayFor = was }()
	srv := jobFleetd(t, true)
	srv.Close()
	var errOut bytes.Buffer
	var ec exitCode
	if err := followJob(context.Background(), &hosts.Conn{Base: srv.URL}, "j1", io.Discard, &errOut); !errors.As(err, &ec) || ec.code != jobAway {
		t.Errorf("err = %v", err)
	}
	if s := errOut.String(); strings.Count(s, "goes on") != 1 || !strings.Contains(s, "fleetctl job info j1") || !strings.Contains(s, "fleetctl job log j1 --follow") {
		t.Errorf("stderr = %q", s)
	}
}

func TestAJobIsSentOnlyOnce(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		panic(http.ErrAbortHandler) // fleetd is gone before it answers
	}))
	defer srv.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"no such secret"}`, 400)
	}))
	defer refuses.Close()
	for at, want := range map[string]string{srv.URL: "it may have started or not", gone.URL: "none was started"} {
		var errOut bytes.Buffer
		var ec exitCode
		if err := submitJob(&hosts.Conn{Base: at}, fleetapi.JobRequest{Cmd: "make"}, &fleetapi.Job{}, &errOut); !errors.As(err, &ec) || ec.code != jobAway || !strings.Contains(errOut.String(), want) {
			t.Errorf("%s: %v, %q", want, err, errOut.String())
		}
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("sent %d times", n)
	}
	if err := submitJob(&hosts.Conn{Base: refuses.URL}, fleetapi.JobRequest{}, &fleetapi.Job{}, io.Discard); err == nil || err.Error() != "no such secret" {
		t.Errorf("a refusal: %v", err)
	}
}

// A job whose build host went away while it ran: the agent is told that it runs from the start, and gets the new log whole.
func TestAJobThatRunsAgainSaysSo(t *testing.T) {
	jobs := []fleetapi.Job{{State: "starting", Host: "spot-1"}, {State: "running", Host: "spot-1"}, {State: "queued"}, {State: "running", Host: "spot-2"}, {State: "done", Host: "spot-2", ExitCode: new(int)}}
	logs := []string{"", "", "old one\n", "", "new\n", "new\nend\n"}
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/log") {
			log := logs[min(n, len(logs)-1)]
			after, _ := strconv.Atoi(r.URL.Query().Get("after"))
			json.NewEncoder(w).Encode(map[string]any{"text": log[min(after, len(log)):], "next": len(log)})
			return
		}
		j := jobs[min(n, len(jobs)-1)]
		j.ID = "j1"
		n++
		json.NewEncoder(w).Encode(j)
	}))
	defer srv.Close()
	var out, errOut strings.Builder
	if err := followJob(context.Background(), &hosts.Conn{Base: srv.URL}, "j1", &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if out.String() != "old one\nnew\nend\n" || strings.Count(errOut.String(), "its build host spot-1 went away: it had begun and runs again from the start") != 1 {
		t.Errorf("%q\n%s", out.String(), errOut.String())
	}
}
