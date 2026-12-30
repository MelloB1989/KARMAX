package server

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

type dockerCLI interface {
	target.Runner
	target.Streamer
}

// seenDocker records what goes into which container.
type seenDocker struct {
	dockerCLI
	mu   sync.Mutex
	runs []string
}

func (d *seenDocker) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	var b []byte
	if stdin != nil {
		b, _ = io.ReadAll(stdin)
	}
	d.mu.Lock()
	d.runs = append(d.runs, strings.Join(argv, " ")+"\nSTDIN "+string(b))
	d.mu.Unlock()
	return d.dockerCLI.Run(ctx, argv, strings.NewReader(string(b)))
}

func (d *seenDocker) has(what string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.runs {
		if strings.Contains(r, what) {
			return true
		}
	}
	return false
}

// A person's own token is in their devpod: nobody else has anything run there.
func TestOnlyItsOwnerSteersADevpodsChat(t *testing.T) {
	d := &seenDocker{}
	m, _, _, _ := newPodRigWith(t, podGroups, func(p *devpods.Manager) {
		d.dockerCLI, p.Docker = p.Docker, d
		p.Own = func(login string) devpods.Own { return devpods.OwnYes }
		p.Login = func(a string) string { return "MADE-UP-TOKEN-OF-" + devpods.OwnerOf(a) }
	})
	id := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(id, api.Running)
	if !d.has("STDIN MADE-UP-TOKEN-OF-ada@example.com") {
		t.Fatal("her token was not put into her devpod")
	}
	one := chats + "/" + id
	for who, ip := range map[string]string{"bob, sessions: all": bobIP, "op, an admin": opIP} {
		for ask, body := range map[string]string{
			"POST /messages":  `{"text":"PRINT-THE-LOGIN"}`,
			"POST /messages ": `{"text":"PRINT-THE-LOGIN","fresh":true}`,
			"POST /answer":    `{"question":"q","text":"PRINT-THE-LOGIN"}`,
			"POST /settings":  `{"effort":"high"}`,
			"POST /stop":      ``,
			"PATCH ":          `{"title":"PRINT-THE-LOGIN"}`,
		} {
			method, path, _ := strings.Cut(ask, " ")
			if rec := m.do(ip, method, one+strings.TrimSpace(path), body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "only its owner") {
				t.Errorf("%s: %s: %d %s", who, ask, rec.Code, rec.Body)
			}
		}
		got := m.do(ip, "GET", one, "").Body.String()
		if strings.Contains(got, `"send"`) || !strings.Contains(got, `"end"`) {
			t.Errorf("%s may: %s", who, got)
		}
		m.codes(ip, map[string]int{"GET " + one + "/messages": 200})
	}
	if rec := m.do(adaIP, "POST", one+"/messages", `{"text":"her own words"}`); rec.Code != 200 {
		t.Errorf("its owner: %d %s", rec.Code, rec.Body)
	}
	if got := m.do(adaIP, "GET", one, "").Body.String(); !strings.Contains(got, `"send"`) {
		t.Errorf("its owner may: %s", got)
	}
	for end := time.Now().Add(20 * time.Second); !d.has("her own words"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("her own message did not run")
		}
	}
	if d.has("PRINT-THE-LOGIN") {
		t.Error("another's words ran in the devpod that has her token")
	}
	m.codes(opIP, map[string]int{"DELETE " + one: 200})
}

// A chat that has no devpod is as it was, on a fleet that has devpods.
func TestOthersWriteInAChatWithoutADevpod(t *testing.T) {
	m, _, _, _ := newPodRigWith(t, strings.ReplaceAll(podGroups, "[dev]", "[dev, plain]")+"  plain: {agents: [agent-03]}\n", nil)
	id := m.chat(adaIP, `{"profile":"plain","text":"hello"}`).ID
	done := make(chan int, 1)
	go func() { done <- m.do(bobIP, "POST", chats+"/"+id+"/messages", `{"text":"x"}`).Code }()
	select {
	case code := <-done:
		if code != http.StatusOK {
			t.Errorf("bob: %d", code)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the message is never taken")
	}
}
